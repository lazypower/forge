// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"crypto/sha256"
	"errors"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	mcpwork_model "gitea.dev/models/mcpwork"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	mcpwork_service "gitea.dev/services/mcpwork"
	"gitea.dev/services/oauth2_provider"
	work_service "gitea.dev/services/work"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	issueLabelContent   = "The structured issue label result is in structuredContent."
	issueCommentContent = "The structured issue comment result is in structuredContent."
)

type issueLabelInput struct {
	Repository     WorkRepository `json:"repository"`
	Number         int64          `json:"number"`
	IdempotencyKey string         `json:"idempotencyKey"`
	Add            []string       `json:"add,omitempty"`
	Remove         []string       `json:"remove,omitempty"`
}

type issueCommentInput struct {
	Repository     WorkRepository `json:"repository"`
	Number         int64          `json:"number"`
	IdempotencyKey string         `json:"idempotencyKey"`
	Markdown       string         `json:"markdown"`
}

type issueCommentReference struct {
	ID  int64  `json:"id"`
	URL string `json:"url"`
}

// issueMutationExecution is a committed receipt plus a current projection
// rechecked against the caller's permission.
type issueMutationExecution struct {
	Receipt             *mcpwork_service.Result
	Labels              []string
	Comment             *issueCommentReference
	CurrentResultStatus string
}

type issueMutationService interface {
	Label(context.Context, *user_model.User, workMutationAuthority, issueLabelInput) (*issueMutationExecution, error)
	Comment(context.Context, *user_model.User, workMutationAuthority, issueCommentInput) (*issueMutationExecution, error)
}

type boundIssueMutationService struct {
	receipts *mcpwork_service.Service
}

// newProductionReceiptService derives the instance receipt secret. Every
// receipt-backed tool must share it so one idempotency key cannot be reused
// across tools.
func newProductionReceiptService() *mcpwork_service.Service {
	secret := sha256.Sum256(append([]byte("mcp-work-receipt\x00"), []byte(setting.SecretKey)...))
	receipts, err := mcpwork_service.NewService(secret[:])
	if err != nil {
		panic(err)
	}
	return receipts
}

func newProductionIssueMutationService() issueMutationService {
	return &boundIssueMutationService{receipts: newProductionReceiptService()}
}

func (service *boundIssueMutationService) Label(ctx context.Context, doer *user_model.User, authority workMutationAuthority, input issueLabelInput) (*issueMutationExecution, error) {
	locator := work_service.RepositoryLocator{Owner: input.Repository.Owner, Name: input.Repository.Name}
	request := work_service.IssueLabelRequest{IssueNumber: input.Number, Add: input.Add, Remove: input.Remove}
	execution, presentation, err := service.execute(ctx, doer, authority, issueLabelToolName, input.IdempotencyKey, input, func(txCtx context.Context, _ mcpwork_service.Operation) (work_service.MutationCommit, error) {
		return work_service.LabelIssueInWorkTx(txCtx, doer, locator, request)
	})
	if err != nil || presentation == nil {
		return execution, err
	}
	labels, err := issues_model.GetLabelsByIssueID(ctx, presentation.Artifacts[0].ArtifactID)
	if err != nil {
		execution.CurrentResultStatus = "projection_unavailable"
		return execution, nil
	}
	execution.Labels = make([]string, 0, len(labels))
	for _, label := range labels {
		execution.Labels = append(execution.Labels, label.Name)
	}
	execution.CurrentResultStatus = "available"
	return execution, nil
}

func (service *boundIssueMutationService) Comment(ctx context.Context, doer *user_model.User, authority workMutationAuthority, input issueCommentInput) (*issueMutationExecution, error) {
	locator := work_service.RepositoryLocator{Owner: input.Repository.Owner, Name: input.Repository.Name}
	request := work_service.IssueCommentRequest{IssueNumber: input.Number, Markdown: input.Markdown}
	execution, presentation, err := service.execute(ctx, doer, authority, issueCommentToolName, input.IdempotencyKey, input, func(txCtx context.Context, _ mcpwork_service.Operation) (work_service.MutationCommit, error) {
		return work_service.CommentIssueInWorkTx(txCtx, doer, locator, request)
	})
	if err != nil || presentation == nil {
		return execution, err
	}
	execution.CurrentResultStatus = "unavailable"
	for _, event := range presentation.Events {
		comment, err := issues_model.GetCommentByID(ctx, event.EventID)
		if issues_model.IsErrCommentNotExist(err) {
			continue // deleted since the receipt committed
		}
		if err != nil {
			execution.CurrentResultStatus = "projection_unavailable"
			return execution, nil
		}
		execution.Comment = &issueCommentReference{ID: comment.ID, URL: comment.HTMLURL(ctx)}
		execution.CurrentResultStatus = "available"
	}
	return execution, nil
}

// execute runs one receipt-backed mutation and returns a permission-rechecked
// presentation only when the issue artifact is currently readable.
func (service *boundIssueMutationService) execute(ctx context.Context, doer *user_model.User, authority workMutationAuthority, tool, key string, input any, mutate work_service.ReceiptMutation) (*issueMutationExecution, *mcpwork_service.Presentation, error) {
	expandedInput, err := json.Marshal(input)
	if err != nil {
		return nil, nil, mcpwork_service.ErrInvalidRequest
	}
	receipt, _, err := work_service.ApplyReceiptMutation(ctx, service.receipts, mcpwork_service.Request{
		Tool: tool, SchemaVersion: "1", IdempotencyKey: key, ExpandedInput: expandedInput,
		ClientAttribution: authority.ClientAttribution,
		Authority: mcpwork_service.Authority{
			PrincipalID: authority.PrincipalID, OAuthApplicationID: authority.OAuthApplicationID,
			OAuthGrantID: authority.OAuthGrantID, CredentialJTI: authority.CredentialJTI,
			Audience: authority.Audience, Scope: authority.Scope,
			RegisteredClientLabel: authority.RegisteredClientLabel, RegisteredInstallationLabel: authority.RegisteredInstallationLabel,
		},
	}, mutate)
	if err != nil {
		return nil, nil, err
	}
	execution := &issueMutationExecution{Receipt: receipt}
	if receipt.Outcome == mcpwork_model.OutcomeRejected {
		return execution, nil, nil
	}
	presentation, err := service.receipts.Present(ctx, receipt.OperationUUID, mcpwork_service.CurrentReferencePermission(doer))
	if err != nil {
		execution.CurrentResultStatus = "projection_unavailable"
		return execution, nil, nil
	}
	if !presentation.Available || len(presentation.Artifacts) == 0 {
		execution.CurrentResultStatus = "unavailable"
		return execution, nil, nil
	}
	return execution, presentation, nil
}

type issueMutationOutput struct {
	SchemaVersion       string                 `json:"schemaVersion"`
	Status              string                 `json:"status"`
	Operation           *workOperationResult   `json:"operation,omitempty"`
	Labels              []string               `json:"labels,omitzero"`
	Comment             *issueCommentReference `json:"comment,omitempty"`
	CurrentResultStatus string                 `json:"currentResultStatus,omitempty"`
	Problem             *workProblem           `json:"problem,omitempty"`
}

type issueMutationTools struct {
	executor       *toolExecutor
	mutations      issueMutationService
	principal      authenticatedUserLookup
	credential     func(context.Context) (*verifiedOAuthCredential, error)
	maxOutputBytes int64
}

func newIssueMutationTools(executor *toolExecutor, mutations issueMutationService, principal authenticatedUserLookup, maxOutputBytes int64) *issueMutationTools {
	return &issueMutationTools{
		executor: executor, mutations: mutations, principal: principal,
		credential: authenticatedOAuthCredential, maxOutputBytes: maxOutputBytes,
	}
}

func registerIssueLabelTool(server *mcpsdk.Server, tools *issueMutationTools) {
	mcpsdk.AddTool(server, declaredCollaborationToolContracts()[issueLabelToolName], tools.label)
}

func registerIssueCommentTool(server *mcpsdk.Server, tools *issueMutationTools) {
	mcpsdk.AddTool(server, declaredCollaborationToolContracts()[issueCommentToolName], tools.comment)
}

func (tools *issueMutationTools) label(ctx context.Context, request *mcpsdk.CallToolRequest, input issueLabelInput) (*mcpsdk.CallToolResult, issueMutationOutput, error) {
	return tools.execute(ctx, request, issueLabelContent, oauth2_provider.MCPCapabilityIssueLabel, func(executionCtx context.Context, doer *user_model.User, authority workMutationAuthority) (*issueMutationExecution, error) {
		return tools.mutations.Label(executionCtx, doer, authority, input)
	})
}

func (tools *issueMutationTools) comment(ctx context.Context, request *mcpsdk.CallToolRequest, input issueCommentInput) (*mcpsdk.CallToolResult, issueMutationOutput, error) {
	return tools.execute(ctx, request, issueCommentContent, oauth2_provider.MCPCapabilityIssueComment, func(executionCtx context.Context, doer *user_model.User, authority workMutationAuthority) (*issueMutationExecution, error) {
		return tools.mutations.Comment(executionCtx, doer, authority, input)
	})
}

// authorizedMutation resolves the caller of an OAuth mutation tool. The
// capability caps the credential; native permission is rechecked by the service.
func authorizedMutation(ctx context.Context, request *mcpsdk.CallToolRequest, principal authenticatedUserLookup, credentialLookup func(context.Context) (*verifiedOAuthCredential, error), capability oauth2_provider.MCPCapability) (*user_model.User, workMutationAuthority, string) {
	doer, err := principal(ctx)
	if err != nil {
		return nil, workMutationAuthority{}, "not_permitted"
	}
	credential, err := credentialLookup(ctx)
	if err != nil || credential.Principal.ID != doer.ID || !credential.Grants(capability) {
		return nil, workMutationAuthority{}, "not_permitted"
	}
	attribution, err := workClientAttribution(request)
	if err != nil {
		return nil, workMutationAuthority{}, "client_attribution_required"
	}
	return doer, workMutationAuthority{
		PrincipalID: doer.ID, OAuthApplicationID: credential.Application.ID, OAuthGrantID: credential.Grant.ID,
		CredentialJTI: credential.CredentialID, Audience: setting.MCPResource(), Scope: credential.CanonicalScope,
		RegisteredClientLabel:       credential.Application.Name,
		RegisteredInstallationLabel: credential.Application.MCPInstallationLabel, ClientAttribution: attribution,
	}, ""
}

type issueMutationCall func(context.Context, *user_model.User, workMutationAuthority) (*issueMutationExecution, error)

func (tools *issueMutationTools) execute(ctx context.Context, request *mcpsdk.CallToolRequest, content string, capability oauth2_provider.MCPCapability, mutate issueMutationCall) (*mcpsdk.CallToolResult, issueMutationOutput, error) {
	executionCtx, release, err := tools.executor.begin(ctx)
	if errors.Is(err, errToolCapacityUnavailable) {
		return issueMutationErrorResult(content, "busy", true)
	}
	if err != nil {
		return issueMutationErrorResult(content, "cancelled", true)
	}
	defer release()

	doer, authority, problem := authorizedMutation(executionCtx, request, tools.principal, tools.credential, capability)
	if problem != "" {
		return issueMutationErrorResult(content, problem, false)
	}
	execution, err := mutate(executionCtx, doer, authority)
	if err != nil {
		code, retryable := mutationErrorCode(ctx, executionCtx, err)
		return issueMutationErrorResult(content, code, retryable)
	}
	if execution == nil || execution.Receipt == nil {
		return issueMutationErrorResult(content, "mutation_failed", false)
	}
	receipt := execution.Receipt
	output := issueMutationOutput{
		SchemaVersion: "1", Status: string(receipt.Outcome),
		Operation: &workOperationResult{
			ID: receipt.OperationUUID, Replayed: receipt.Replayed, Changed: receipt.Outcome == mcpwork_model.OutcomeApplied,
			CommittedAt: receipt.CommittedAt, ClientAttribution: receipt.ClientAttribution,
		},
	}
	if receipt.Outcome == mcpwork_model.OutcomeRejected {
		output.Problem = issueMutationProblem(receipt.ProblemCode, false)
		return workToolResult(content, true), output, nil
	}
	output.Labels, output.Comment, output.CurrentResultStatus = execution.Labels, execution.Comment, execution.CurrentResultStatus
	if output.CurrentResultStatus == "" {
		output.CurrentResultStatus = "projection_unavailable"
	}
	if wire, err := json.Marshal(output); err != nil || int64(len(wire)) > tools.maxOutputBytes {
		output.Labels, output.Comment, output.CurrentResultStatus = nil, nil, "projection_unavailable"
	}
	return workToolResult(content, false), output, nil
}

func mutationErrorCode(parentCtx, executionCtx context.Context, err error) (string, bool) {
	if errors.Is(err, mcpwork_service.ErrOutcomeUnknown) {
		return "outcome_unknown", true
	}
	if code := executionFailureCode(parentCtx, executionCtx); code != "" {
		return code, true
	}
	var conflict *db.WorkTransactionConflict
	switch {
	case errors.As(err, &conflict):
		return "conflict", true
	case errors.Is(err, mcpwork_service.ErrIdempotencyConflict), errors.Is(err, mcpwork_service.ErrReceiptTombstoned):
		return "idempotency_conflict", false
	case errors.Is(err, mcpwork_service.ErrClientAttributionRequired):
		return "client_attribution_required", false
	case errors.Is(err, mcpwork_service.ErrInvalidRequest), errors.Is(err, mcpwork_service.ErrInvalidCompletion):
		return "invalid_input", false
	default:
		return "mutation_failed", false
	}
}

var issueMutationMessages = map[string]string{
	"invalid_input":               "input is invalid",
	"unavailable":                 "target is unavailable",
	"not_permitted":               "mutation is not permitted",
	"conflict":                    "mutation encountered a retryable serialization conflict",
	"busy":                        "MCP endpoint capacity is currently unavailable",
	"cancelled":                   "mutation was cancelled before a known commit",
	"timeout":                     "mutation timed out before a known commit",
	"idempotency_conflict":        "the idempotency key was already used for another request",
	"outcome_unknown":             "retry the identical mutation and idempotency key",
	"client_attribution_required": "valid MCP client attribution is required",
	"limit_exceeded":              "mutation exceeded a semantic limit",
	"mutation_failed":             "mutation failed",
}

func issueMutationProblem(code string, retryable bool) *workProblem {
	message, ok := issueMutationMessages[code]
	if !ok {
		code, message = "mutation_failed", issueMutationMessages["mutation_failed"]
	}
	return &workProblem{Code: code, Message: message, Retryable: retryable}
}

func issueMutationErrorResult(content, code string, retryable bool) (*mcpsdk.CallToolResult, issueMutationOutput, error) { //nolint:unparam // matches the tool handler signature so handlers return it directly
	return workToolResult(content, true), issueMutationOutput{SchemaVersion: "1", Status: "error", Problem: issueMutationProblem(code, retryable)}, nil
}
