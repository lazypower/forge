// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	issue_service "gitea.dev/services/issue"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	issueSearchContent      = "The structured issue search result is in structuredContent."
	issueCommentListContent = "The structured issue comment page is in structuredContent."
	labelListContent        = "The structured label list is in structuredContent."
	// Reserve room for the envelope around a packed comment page.
	commentPageEnvelopeBytes = 1024
)

var errInvalidCollaborationInput = errors.New("invalid collaboration input")

// issueCollaborationReader is the seam between the MCP read tools and native
// issue services; it owns every permission decision.
type issueCollaborationReader interface {
	SearchIssues(context.Context, *user_model.User, issue_service.IssueSearchRequest) (*issue_service.IssueSearchPage, error)
	ListComments(context.Context, *user_model.User, issue_service.IssueCommentPageRequest) (*issue_service.IssueCommentPage, error)
	ListLabels(ctx context.Context, doer *user_model.User, owner, name string) ([]*issues_model.Label, error)
}

type nativeIssueCollaborationReader struct{}

func (nativeIssueCollaborationReader) SearchIssues(ctx context.Context, doer *user_model.User, request issue_service.IssueSearchRequest) (*issue_service.IssueSearchPage, error) {
	return issue_service.SearchRepositoryIssues(ctx, doer, request)
}

func (nativeIssueCollaborationReader) ListComments(ctx context.Context, doer *user_model.User, request issue_service.IssueCommentPageRequest) (*issue_service.IssueCommentPage, error) {
	return issue_service.ListPlainIssueComments(ctx, doer, request)
}

func (nativeIssueCollaborationReader) ListLabels(ctx context.Context, doer *user_model.User, owner, name string) ([]*issues_model.Label, error) {
	return issue_service.ListRepositoryLabels(ctx, doer, owner, name)
}

type collaborationPageInput struct {
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type issueSearchInput struct {
	Repository WorkRepository          `json:"repository"`
	Query      string                  `json:"query,omitempty"`
	State      string                  `json:"state,omitempty"`
	Kind       string                  `json:"kind,omitempty"`
	Labels     []string                `json:"labels,omitempty"`
	Page       *collaborationPageInput `json:"page,omitempty"`
}

type issueCommentListInput struct {
	Repository WorkRepository          `json:"repository"`
	Number     int64                   `json:"number"`
	Page       *collaborationPageInput `json:"page,omitempty"`
}

type labelListInput struct {
	Repository WorkRepository          `json:"repository"`
	Page       *collaborationPageInput `json:"page,omitempty"`
}

type issueSummaryResult struct {
	Number       int64     `json:"number"`
	Kind         string    `json:"kind"`
	Title        string    `json:"title"`
	State        string    `json:"state"`
	Labels       []string  `json:"labels"`
	Author       string    `json:"author"`
	UpdatedAt    time.Time `json:"updatedAt"`
	URL          string    `json:"url"`
	CommentCount int       `json:"commentCount"`
}

type issueCommentResult struct {
	ID                int64     `json:"id"`
	Author            string    `json:"author"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
	Markdown          string    `json:"markdown"`
	MarkdownTruncated bool      `json:"markdownTruncated"`
	URL               string    `json:"url"`
}

type labelResult struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Color       string `json:"color"`
	Exclusive   bool   `json:"exclusive"`
	Archived    bool   `json:"archived"`
}

type issueSearchOutput struct {
	SchemaVersion string               `json:"schemaVersion"`
	Status        string               `json:"status"`
	Issues        []issueSummaryResult `json:"issues,omitzero"`
	NextCursor    string               `json:"nextCursor,omitempty"`
	Problem       *workProblem         `json:"problem,omitempty"`
}

type issueCommentListOutput struct {
	SchemaVersion string               `json:"schemaVersion"`
	Status        string               `json:"status"`
	Comments      []issueCommentResult `json:"comments,omitzero"`
	NextCursor    string               `json:"nextCursor,omitempty"`
	Problem       *workProblem         `json:"problem,omitempty"`
}

type labelListOutput struct {
	SchemaVersion string        `json:"schemaVersion"`
	Status        string        `json:"status"`
	Labels        []labelResult `json:"labels,omitzero"`
	NextCursor    string        `json:"nextCursor,omitempty"`
	Problem       *workProblem  `json:"problem,omitempty"`
}

// collaborationOutput is implemented by every read envelope so failures share one mapping.
type collaborationOutput interface {
	issueSearchOutput | issueCommentListOutput | labelListOutput
}

type issueCollaborationReadTools struct {
	executor       *toolExecutor
	reader         issueCollaborationReader
	principal      authenticatedUserLookup
	maxOutputBytes int64
}

func newIssueCollaborationReadTools(executor *toolExecutor, reader issueCollaborationReader, principal authenticatedUserLookup, maxOutputBytes int64) *issueCollaborationReadTools {
	return &issueCollaborationReadTools{executor: executor, reader: reader, principal: principal, maxOutputBytes: maxOutputBytes}
}

func registerIssueCollaborationReadTools(server *mcpsdk.Server, tools *issueCollaborationReadTools) {
	contracts := declaredCollaborationToolContracts()
	mcpsdk.AddTool(server, contracts[issueSearchToolName], tools.searchIssues)
	mcpsdk.AddTool(server, contracts[issueCommentListToolName], tools.listComments)
	mcpsdk.AddTool(server, contracts[labelListToolName], tools.listLabels)
}

func (tools *issueCollaborationReadTools) searchIssues(ctx context.Context, _ *mcpsdk.CallToolRequest, input issueSearchInput) (*mcpsdk.CallToolResult, issueSearchOutput, error) {
	request, err := input.serviceRequest()
	if err != nil {
		return collaborationReadError[issueSearchOutput](issueSearchContent, err)
	}
	executionCtx, release, doer, failure := tools.begin(ctx)
	if failure != nil {
		return collaborationReadError[issueSearchOutput](issueSearchContent, failure)
	}
	defer release()
	page, err := tools.reader.SearchIssues(executionCtx, doer, request)
	if err != nil {
		return collaborationReadError[issueSearchOutput](issueSearchContent, readFailure(ctx, executionCtx, err))
	}
	output := issueSearchOutput{SchemaVersion: "1", Status: "available", Issues: make([]issueSummaryResult, 0, len(page.Issues))}
	for _, issue := range page.Issues {
		output.Issues = append(output.Issues, projectIssueSummary(executionCtx, issue))
	}
	if page.HasMore {
		output.NextCursor = encodeCollaborationCursor("page", int64(request.Page+1))
	}
	return boundedCollaborationRead(issueSearchContent, output, tools.maxOutputBytes)
}

func (tools *issueCollaborationReadTools) listComments(ctx context.Context, _ *mcpsdk.CallToolRequest, input issueCommentListInput) (*mcpsdk.CallToolResult, issueCommentListOutput, error) {
	limit, cursor, err := input.Page.bounds(defaultCommentListLimit, maxCommentListLimit)
	afterID, ok := int64(0), true
	if err == nil && cursor != "" {
		afterID, ok = decodeCollaborationCursor("after", cursor)
	}
	if err != nil || !ok || input.Number <= 0 || !validWorkRepository(input.Repository) {
		return collaborationReadError[issueCommentListOutput](issueCommentListContent, errInvalidCollaborationInput)
	}
	executionCtx, release, doer, failure := tools.begin(ctx)
	if failure != nil {
		return collaborationReadError[issueCommentListOutput](issueCommentListContent, failure)
	}
	defer release()
	page, err := tools.reader.ListComments(executionCtx, doer, issue_service.IssueCommentPageRequest{
		Owner: input.Repository.Owner, Repository: input.Repository.Name, Number: input.Number, AfterID: afterID, Limit: limit,
	})
	if err != nil {
		return collaborationReadError[issueCommentListOutput](issueCommentListContent, readFailure(ctx, executionCtx, err))
	}
	output := issueCommentListOutput{SchemaVersion: "1", Status: "available", Comments: make([]issueCommentResult, 0, len(page.Comments))}
	budget := tools.maxOutputBytes - commentPageEnvelopeBytes
	for index, comment := range page.Comments {
		projected := projectIssueComment(executionCtx, comment)
		wire, err := json.Marshal(projected)
		if err != nil {
			return collaborationReadError[issueCommentListOutput](issueCommentListContent, err)
		}
		if int64(len(wire)) > budget {
			if index == 0 {
				return collaborationReadError[issueCommentListOutput](issueCommentListContent, errCollaborationLimit)
			}
			// Resume after the last comment that fit instead of dropping the rest.
			output.NextCursor = encodeCollaborationCursor("after", output.Comments[index-1].ID)
			break
		}
		budget -= int64(len(wire)) + 1
		output.Comments = append(output.Comments, projected)
	}
	if output.NextCursor == "" && page.HasMore && len(output.Comments) > 0 {
		output.NextCursor = encodeCollaborationCursor("after", output.Comments[len(output.Comments)-1].ID)
	}
	return boundedCollaborationRead(issueCommentListContent, output, tools.maxOutputBytes)
}

func (tools *issueCollaborationReadTools) listLabels(ctx context.Context, _ *mcpsdk.CallToolRequest, input labelListInput) (*mcpsdk.CallToolResult, labelListOutput, error) {
	limit, cursor, err := input.Page.bounds(defaultLabelListLimit, maxLabelListLimit)
	offset, ok := int64(0), true
	if err == nil && cursor != "" {
		offset, ok = decodeCollaborationCursor("offset", cursor)
	}
	if err != nil || !ok || !validWorkRepository(input.Repository) {
		return collaborationReadError[labelListOutput](labelListContent, errInvalidCollaborationInput)
	}
	executionCtx, release, doer, failure := tools.begin(ctx)
	if failure != nil {
		return collaborationReadError[labelListOutput](labelListContent, failure)
	}
	defer release()
	labels, err := tools.reader.ListLabels(executionCtx, doer, input.Repository.Owner, input.Repository.Name)
	if err != nil {
		return collaborationReadError[labelListOutput](labelListContent, readFailure(ctx, executionCtx, err))
	}
	output := labelListOutput{SchemaVersion: "1", Status: "available", Labels: make([]labelResult, 0, limit)}
	for index := offset; index < int64(len(labels)) && len(output.Labels) < limit; index++ {
		label := labels[index]
		output.Labels = append(output.Labels, labelResult{
			Name: label.Name, Description: label.Description, Color: label.Color, Exclusive: label.Exclusive, Archived: label.IsArchived(),
		})
	}
	if next := offset + int64(len(output.Labels)); next < int64(len(labels)) {
		output.NextCursor = encodeCollaborationCursor("offset", next)
	}
	return boundedCollaborationRead(labelListContent, output, tools.maxOutputBytes)
}

var errCollaborationLimit = errors.New("collaboration output limit exceeded")

// collaborationFailure is a classified read failure carrying only a safe code.
type collaborationFailure struct {
	code      string
	message   string
	retryable bool
}

func (failure *collaborationFailure) Error() string { return failure.message }

func (tools *issueCollaborationReadTools) begin(ctx context.Context) (context.Context, func(), *user_model.User, error) {
	executionCtx, release, err := tools.executor.begin(ctx)
	if errors.Is(err, errToolCapacityUnavailable) {
		return nil, nil, nil, &collaborationFailure{code: "busy", message: "MCP endpoint capacity is currently unavailable", retryable: true}
	}
	if err != nil {
		return nil, nil, nil, &collaborationFailure{code: "cancelled", message: "request was cancelled", retryable: true}
	}
	doer, err := tools.principal(executionCtx)
	if err != nil {
		release()
		return nil, nil, nil, &collaborationFailure{code: "not_permitted", message: "authenticated principal unavailable"}
	}
	return executionCtx, release, doer, nil
}

func readFailure(parentCtx, executionCtx context.Context, err error) error {
	switch executionFailureCode(parentCtx, executionCtx) {
	case "cancelled":
		return &collaborationFailure{code: "cancelled", message: "request was cancelled", retryable: true}
	case "timeout":
		return &collaborationFailure{code: "timeout", message: "request timed out", retryable: true}
	}
	return err
}

func collaborationReadError[T collaborationOutput](content string, err error) (*mcpsdk.CallToolResult, T, error) {
	var output T
	status, problem := "error", (*workProblem)(nil)
	var failure *collaborationFailure
	switch {
	case errors.Is(err, issue_service.ErrCollaborationUnavailable):
		status = "unavailable"
	case errors.As(err, &failure):
		problem = &workProblem{Code: failure.code, Message: failure.message, Retryable: failure.retryable}
	case errors.Is(err, errInvalidCollaborationInput):
		problem = &workProblem{Code: "invalid_input", Message: "input is invalid"}
	case errors.Is(err, errCollaborationLimit):
		problem = &workProblem{Code: "limit_exceeded", Message: "result exceeded the output limit; request a smaller page"}
	default:
		problem = &workProblem{Code: workReadInternalFailureCode, Message: "request failed"}
	}
	switch value := any(&output).(type) {
	case *issueSearchOutput:
		*value = issueSearchOutput{SchemaVersion: "1", Status: status, Problem: problem}
	case *issueCommentListOutput:
		*value = issueCommentListOutput{SchemaVersion: "1", Status: status, Problem: problem}
	case *labelListOutput:
		*value = labelListOutput{SchemaVersion: "1", Status: status, Problem: problem}
	}
	return workToolResult(content, status == "error"), output, nil
}

func boundedCollaborationRead[T collaborationOutput](content string, output T, maxOutputBytes int64) (*mcpsdk.CallToolResult, T, error) {
	wire, err := json.Marshal(output)
	if err != nil {
		return collaborationReadError[T](content, err)
	}
	if int64(len(wire)) > maxOutputBytes {
		return collaborationReadError[T](content, errCollaborationLimit)
	}
	return workToolResult(content, false), output, nil
}

func (input issueSearchInput) serviceRequest() (issue_service.IssueSearchRequest, error) {
	limit, cursor, err := input.Page.bounds(defaultIssueSearchLimit, maxIssueSearchLimit)
	if err != nil || !validWorkRepository(input.Repository) || utf8.RuneCountInString(input.Query) > maxIssueSearchQueryLength ||
		strings.IndexByte(input.Query, 0) >= 0 || len(input.Labels) > maxIssueSearchLabels {
		return issue_service.IssueSearchRequest{}, errInvalidCollaborationInput
	}
	page := int64(1)
	if cursor != "" {
		var ok bool
		if page, ok = decodeCollaborationCursor("page", cursor); !ok || page < 2 || page > 10000 {
			return issue_service.IssueSearchRequest{}, errInvalidCollaborationInput
		}
	}
	state := issue_service.IssueState(defaultString(input.State, string(issue_service.IssueStateOpen)))
	kind := issue_service.IssueKind(defaultString(input.Kind, string(issue_service.IssueKindAll)))
	if (state != issue_service.IssueStateOpen && state != issue_service.IssueStateClosed && state != issue_service.IssueStateAll) ||
		(kind != issue_service.IssueKindIssue && kind != issue_service.IssueKindPullRequest && kind != issue_service.IssueKindAll) {
		return issue_service.IssueSearchRequest{}, errInvalidCollaborationInput
	}
	for _, name := range input.Labels {
		if name == "" {
			return issue_service.IssueSearchRequest{}, errInvalidCollaborationInput
		}
	}
	return issue_service.IssueSearchRequest{
		Owner: input.Repository.Owner, Repository: input.Repository.Name, Keyword: strings.TrimSpace(input.Query),
		State: state, Kind: kind, Labels: input.Labels, Page: int(page), PageSize: limit,
	}, nil
}

func (page *collaborationPageInput) bounds(defaultLimit, maxLimit int) (int, string, error) {
	if page == nil {
		return defaultLimit, "", nil
	}
	limit := page.Limit
	if limit == 0 {
		limit = defaultLimit
	}
	if limit < 1 || limit > maxLimit {
		return 0, "", errInvalidCollaborationInput
	}
	return limit, page.Cursor, nil
}

func validWorkRepository(repository WorkRepository) bool {
	return repository.Owner != "" && repository.Name != "" && len(repository.Owner) <= 255 && len(repository.Name) <= 255
}

func defaultString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// Cursors carry only a position within data the caller can already read, so
// they are opaque but unsigned.
func encodeCollaborationCursor(kind string, position int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(kind + ":" + strconv.FormatInt(position, 10)))
}

func decodeCollaborationCursor(kind, cursor string) (int64, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, false
	}
	value, found := strings.CutPrefix(string(raw), kind+":")
	if !found {
		return 0, false
	}
	position, err := strconv.ParseInt(value, 10, 64)
	if err != nil || position < 0 {
		return 0, false
	}
	return position, true
}

func projectIssueSummary(ctx context.Context, issue *issues_model.Issue) issueSummaryResult {
	kind, state := "issue", "open"
	if issue.IsPull {
		kind = "pull_request"
	}
	if issue.IsClosed {
		state = "closed"
	}
	labels := make([]string, 0, len(issue.Labels))
	for _, label := range issue.Labels {
		labels = append(labels, label.Name)
	}
	author := ""
	if issue.Poster != nil {
		author = issue.Poster.Name
	}
	return issueSummaryResult{
		Number: issue.Index, Kind: kind, Title: issue.Title, State: state, Labels: labels, Author: author,
		UpdatedAt: issue.UpdatedUnix.AsTime().UTC(), URL: issue.HTMLURL(ctx), CommentCount: issue.NumComments,
	}
}

func projectIssueComment(ctx context.Context, comment *issues_model.Comment) issueCommentResult {
	author := ""
	if comment.Poster != nil {
		author = comment.Poster.Name
	}
	if comment.HasOriginalAuthor() {
		author = comment.OriginalAuthor
	}
	markdown, truncated := truncateUTF8(comment.Content, maxCommentMarkdownBytes)
	return issueCommentResult{
		ID: comment.ID, Author: author, CreatedAt: comment.CreatedUnix.AsTime().UTC(), UpdatedAt: comment.UpdatedUnix.AsTime().UTC(),
		Markdown: markdown, MarkdownTruncated: truncated, URL: comment.HTMLURL(ctx),
	}
}

func truncateUTF8(value string, maxBytes int) (string, bool) {
	if len(value) <= maxBytes {
		return value, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut], true
}
