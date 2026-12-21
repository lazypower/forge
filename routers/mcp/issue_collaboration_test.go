// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	auth_model "gitea.dev/models/auth"
	issues_model "gitea.dev/models/issues"
	mcpwork_model "gitea.dev/models/mcpwork"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"
	issue_service "gitea.dev/services/issue"
	mcpwork_service "gitea.dev/services/mcpwork"
	"gitea.dev/services/oauth2_provider"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeIssueCollaborationReader struct {
	search   func(context.Context, *user_model.User, issue_service.IssueSearchRequest) (*issue_service.IssueSearchPage, error)
	comments func(context.Context, *user_model.User, issue_service.IssueCommentPageRequest) (*issue_service.IssueCommentPage, error)
	labels   func(context.Context, *user_model.User, string, string) ([]*issues_model.Label, error)
}

func (fake fakeIssueCollaborationReader) SearchIssues(ctx context.Context, doer *user_model.User, request issue_service.IssueSearchRequest) (*issue_service.IssueSearchPage, error) {
	return fake.search(ctx, doer, request)
}

func (fake fakeIssueCollaborationReader) ListComments(ctx context.Context, doer *user_model.User, request issue_service.IssueCommentPageRequest) (*issue_service.IssueCommentPage, error) {
	return fake.comments(ctx, doer, request)
}

func (fake fakeIssueCollaborationReader) ListLabels(ctx context.Context, doer *user_model.User, owner, name string) ([]*issues_model.Label, error) {
	return fake.labels(ctx, doer, owner, name)
}

type fakeIssueMutationService struct {
	label   func(context.Context, *user_model.User, workMutationAuthority, issueLabelInput) (*issueMutationExecution, error)
	comment func(context.Context, *user_model.User, workMutationAuthority, issueCommentInput) (*issueMutationExecution, error)
}

func (fake fakeIssueMutationService) Label(ctx context.Context, doer *user_model.User, authority workMutationAuthority, input issueLabelInput) (*issueMutationExecution, error) {
	return fake.label(ctx, doer, authority, input)
}

func (fake fakeIssueMutationService) Comment(ctx context.Context, doer *user_model.User, authority workMutationAuthority, input issueCommentInput) (*issueMutationExecution, error) {
	return fake.comment(ctx, doer, authority, input)
}

var testCollaborationRepository = &repo_model.Repository{ID: 1, OwnerName: "octo", Name: "forge"}

func testIssue(index int64, isPull bool) *issues_model.Issue {
	return &issues_model.Issue{
		ID: index, RepoID: 1, Repo: testCollaborationRepository, Index: index, IsPull: isPull, Title: "Title",
		Poster: &user_model.User{ID: 2, Name: "author"}, Labels: []*issues_model.Label{{Name: "kind/bug"}},
		UpdatedUnix: timeutil.TimeStamp(1767225600), NumComments: 3,
	}
}

func testComment(id int64, markdown string) *issues_model.Comment {
	return &issues_model.Comment{
		ID: id, Type: issues_model.CommentTypeComment, Content: markdown, Poster: &user_model.User{ID: 2, Name: "author"},
		Issue: testIssue(1, false), CreatedUnix: timeutil.TimeStamp(1767225600), UpdatedUnix: timeutil.TimeStamp(1767225600),
	}
}

func testCapabilityCredential(capabilities ...oauth2_provider.MCPCapability) *verifiedOAuthCredential {
	scopes := []string{"read:repository"}
	for _, capability := range capabilities {
		scopes = append(scopes, string(capability))
	}
	return &verifiedOAuthCredential{
		Principal:   &user_model.User{ID: 1, IsActive: true},
		Application: &auth_model.OAuth2Application{ID: 8, Name: "Registered Client"}, Grant: &auth_model.OAuth2Grant{ID: 9},
		CredentialID:   "22222222-2222-4222-8222-222222222222",
		CanonicalScope: strings.Join(scopes, " "),
		Scopes:         scopes,
	}
}

func connectToolServer(t *testing.T, tools serverTools) *mcpsdk.ClientSession {
	t.Helper()
	executor := newToolExecutor(2, time.Second)
	if tools.pullInspection == nil {
		tools.pullInspection = newPullRequestInspectionTool(executor, nil, testPrincipal)
	}
	server := newToolServer(tools)
	clientTransport, serverTransport := mcpsdk.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, serverSession.Close()) })
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "Example Harness", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, session.Close()) })
	return session
}

func callTool(t *testing.T, session *mcpsdk.ClientSession, name string, arguments map[string]any) (*mcpsdk.CallToolResult, map[string]any) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Meta: testClientAttributionMeta(), Name: name, Arguments: arguments})
	require.NoError(t, err, "the SDK validates structured output against the declared schema")
	return result, structuredWorkOutput(t, result)
}

func problemCode(output map[string]any) string {
	problem, _ := output["problem"].(map[string]any)
	code, _ := problem["code"].(string)
	return code
}

func readTools(reader issueCollaborationReader, maxOutputBytes int64) serverTools {
	return serverTools{issueReads: newIssueCollaborationReadTools(newToolExecutor(2, time.Second), reader, testPrincipal, maxOutputBytes)}
}

func TestIssueSearchToolProjectsAndPages(t *testing.T) {
	var requests []issue_service.IssueSearchRequest
	reader := fakeIssueCollaborationReader{search: func(_ context.Context, _ *user_model.User, request issue_service.IssueSearchRequest) (*issue_service.IssueSearchPage, error) {
		requests = append(requests, request)
		return &issue_service.IssueSearchPage{Issues: issues_model.IssueList{testIssue(7, false), testIssue(8, true)}, HasMore: request.Page == 1}, nil
	}}
	session := connectToolServer(t, readTools(reader, 1<<20))
	repository := map[string]any{"owner": "octo", "name": "forge"}

	result, output := callTool(t, session, issueSearchToolName, map[string]any{"repository": repository, "query": " crash ", "labels": []any{"kind/bug"}, "page": map[string]any{"limit": 2}})
	assert.False(t, result.IsError)
	assert.Equal(t, "available", output["status"])
	issues := output["issues"].([]any)
	require.Len(t, issues, 2)
	first := issues[0].(map[string]any)
	assert.Equal(t, "issue", first["kind"])
	assert.Equal(t, "open", first["state"])
	assert.Equal(t, "author", first["author"])
	assert.Equal(t, []any{"kind/bug"}, first["labels"])
	assert.EqualValues(t, 3, first["commentCount"])
	assert.Equal(t, "pull_request", issues[1].(map[string]any)["kind"])
	cursor, ok := output["nextCursor"].(string)
	require.True(t, ok)

	_, output = callTool(t, session, issueSearchToolName, map[string]any{"repository": repository, "page": map[string]any{"cursor": cursor}})
	assert.NotContains(t, output, "nextCursor")
	require.Len(t, requests, 2)
	assert.Equal(t, issue_service.IssueSearchRequest{
		Owner: "octo", Repository: "forge", Keyword: "crash", State: issue_service.IssueStateOpen, Kind: issue_service.IssueKindAll,
		Labels: []string{"kind/bug"}, Page: 1, PageSize: 2,
	}, requests[0])
	assert.Equal(t, 2, requests[1].Page)
	assert.Equal(t, defaultIssueSearchLimit, requests[1].PageSize)

	result, output = callTool(t, session, issueSearchToolName, map[string]any{"repository": repository, "page": map[string]any{"cursor": encodeCollaborationCursor("after", 3)}})
	assert.True(t, result.IsError)
	assert.Equal(t, "invalid_input", problemCode(output))
	assert.Len(t, requests, 2, "an invalid cursor never reaches the service")
}

func TestIssueCollaborationReadsDoNotDiscloseUnavailableTargets(t *testing.T) {
	reader := fakeIssueCollaborationReader{
		search: func(context.Context, *user_model.User, issue_service.IssueSearchRequest) (*issue_service.IssueSearchPage, error) {
			return nil, issue_service.ErrCollaborationUnavailable
		},
		comments: func(context.Context, *user_model.User, issue_service.IssueCommentPageRequest) (*issue_service.IssueCommentPage, error) {
			return nil, issue_service.ErrCollaborationUnavailable
		},
		labels: func(context.Context, *user_model.User, string, string) ([]*issues_model.Label, error) {
			return nil, issue_service.ErrCollaborationUnavailable
		},
	}
	session := connectToolServer(t, readTools(reader, 1<<20))
	repository := map[string]any{"owner": "octo", "name": "hidden"}
	for name, arguments := range map[string]map[string]any{
		issueSearchToolName:      {"repository": repository},
		issueCommentListToolName: {"repository": repository, "number": 1},
		labelListToolName:        {"repository": repository},
	} {
		result, output := callTool(t, session, name, arguments)
		assert.False(t, result.IsError, name)
		assert.Equal(t, map[string]any{"schemaVersion": "1", "status": "unavailable"}, output, name)
	}
}

func TestIssueCommentListBoundsOutputAndResumesAfterLastComment(t *testing.T) {
	var afterIDs []int64
	reader := fakeIssueCollaborationReader{comments: func(_ context.Context, _ *user_model.User, request issue_service.IssueCommentPageRequest) (*issue_service.IssueCommentPage, error) {
		afterIDs = append(afterIDs, request.AfterID)
		return &issue_service.IssueCommentPage{Comments: issues_model.CommentList{
			testComment(11, strings.Repeat("a", 600)), testComment(12, strings.Repeat("b", 600)), testComment(13, strings.Repeat("c", 600)),
		}}, nil
	}}
	session := connectToolServer(t, readTools(reader, commentPageEnvelopeBytes+1800))
	arguments := map[string]any{"repository": map[string]any{"owner": "octo", "name": "forge"}, "number": 1}

	result, output := callTool(t, session, issueCommentListToolName, arguments)
	assert.False(t, result.IsError)
	comments := output["comments"].([]any)
	require.Len(t, comments, 2)
	assert.EqualValues(t, 11, comments[0].(map[string]any)["id"])
	assert.Equal(t, false, comments[0].(map[string]any)["markdownTruncated"])
	cursor := output["nextCursor"].(string)
	arguments["page"] = map[string]any{"cursor": cursor}
	callTool(t, session, issueCommentListToolName, arguments)
	assert.Equal(t, []int64{0, 12}, afterIDs)

	tiny := connectToolServer(t, readTools(reader, commentPageEnvelopeBytes+100))
	result, output = callTool(t, tiny, issueCommentListToolName, map[string]any{"repository": map[string]any{"owner": "octo", "name": "forge"}, "number": 1})
	assert.True(t, result.IsError)
	assert.Equal(t, "limit_exceeded", problemCode(output))
}

func TestLabelListPagesAvailableLabels(t *testing.T) {
	reader := fakeIssueCollaborationReader{labels: func(context.Context, *user_model.User, string, string) ([]*issues_model.Label, error) {
		return []*issues_model.Label{
			{Name: "kind/bug", Color: "#ee0701", Exclusive: true, Description: "Something is broken"},
			{Name: "legacy", Color: "#cccccc", ArchivedUnix: timeutil.TimeStamp(1)},
			{Name: "org-wide", Color: "#000000", OrgID: 3},
		}, nil
	}}
	session := connectToolServer(t, readTools(reader, 1<<20))
	repository := map[string]any{"owner": "octo", "name": "forge"}
	_, output := callTool(t, session, labelListToolName, map[string]any{"repository": repository, "page": map[string]any{"limit": 2}})
	labels := output["labels"].([]any)
	require.Len(t, labels, 2)
	assert.Equal(t, map[string]any{"name": "kind/bug", "description": "Something is broken", "color": "#ee0701", "exclusive": true, "archived": false}, labels[0])
	assert.Equal(t, true, labels[1].(map[string]any)["archived"])
	_, output = callTool(t, session, labelListToolName, map[string]any{"repository": repository, "page": map[string]any{"cursor": output["nextCursor"]}})
	labels = output["labels"].([]any)
	require.Len(t, labels, 1)
	assert.Equal(t, "org-wide", labels[0].(map[string]any)["name"])
	assert.NotContains(t, output, "nextCursor")
}

func TestCollaborationToolSchemasWithOfficialSDK(t *testing.T) {
	repository := map[string]any{"owner": "octo", "name": "forge"}
	readOut := map[string]any{"schemaVersion": "1", "status": "unavailable"}
	mutationOut := map[string]any{"schemaVersion": "1", "status": "error", "problem": map[string]any{"code": "mutation_failed", "message": "failed", "retryable": false}}
	key := "abcdefghijklmnop"
	for _, test := range []struct {
		name     string
		valid    map[string]any
		invalid  []map[string]any
		validOut map[string]any
	}{
		{
			name: issueSearchToolName, valid: map[string]any{"repository": repository, "state": "all", "kind": "pull_request"}, validOut: readOut,
			invalid: []map[string]any{
				{"repository": repository, "state": "merged"},
				{"repository": repository, "page": map[string]any{"limit": 51}},
				{"repository": repository, "labels": []any{""}},
				{"repository": repository, "labels": []any{"a", "a"}},
				{"repository": repository, "query": strings.Repeat("q", 257)},
				{"repository": repository, "assignee": "someone"},
			},
		},
		{
			name: issueCommentListToolName, valid: map[string]any{"repository": repository, "number": 1}, validOut: readOut,
			invalid: []map[string]any{{"repository": repository}, {"repository": repository, "number": 0}, {"repository": repository, "number": 1, "page": map[string]any{"limit": 0}}},
		},
		{
			name: labelListToolName, valid: map[string]any{"repository": repository}, validOut: readOut,
			invalid: []map[string]any{{"repository": map[string]any{"owner": "octo"}}, {"repository": repository, "page": map[string]any{"limit": 101}}},
		},
		{
			name: issueLabelToolName, valid: map[string]any{"repository": repository, "number": 1, "idempotencyKey": key, "add": []any{"kind/bug"}}, validOut: mutationOut,
			invalid: []map[string]any{
				{"repository": repository, "number": 1, "idempotencyKey": key},
				{"repository": repository, "number": 1, "idempotencyKey": key, "add": []any{}},
				{"repository": repository, "number": 1, "idempotencyKey": "short", "add": []any{"kind/bug"}},
			},
		},
		{
			name: issueCommentToolName, valid: map[string]any{"repository": repository, "number": 1, "idempotencyKey": key, "markdown": "hello"}, validOut: mutationOut,
			invalid: []map[string]any{
				{"repository": repository, "number": 1, "idempotencyKey": key, "markdown": ""},
				{"repository": repository, "number": 1, "idempotencyKey": key, "markdown": " \n"},
				{"repository": repository, "number": 1, "idempotencyKey": key, "markdown": strings.Repeat("m", maxCommentMarkdownBytes+1)},
			},
		},
		{
			name: actionsRunRerunToolName, valid: map[string]any{"repository": repository, "run": 9, "scope": "all"},
			validOut: map[string]any{"schemaVersion": "1", "status": "error", "problem": map[string]any{"code": "unavailable", "message": "x", "retryable": false}},
			invalid:  []map[string]any{{"repository": repository}, {"repository": repository, "run": 9, "scope": "cancelled"}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			contract := declaredCollaborationToolContracts()[test.name]
			assertSDKSchemaCall(t, contract, test.valid, test.validOut, false)
			for _, invalid := range test.invalid {
				assertSDKSchemaCall(t, contract, invalid, test.validOut, true)
			}
		})
	}
	assertSDKOutputRejected(t, declaredCollaborationToolContracts()[issueSearchToolName], map[string]any{"repository": repository},
		map[string]any{"schemaVersion": "1", "status": "unavailable", "issues": []any{}})
}

func testIssueMutationTools(service issueMutationService, credential *verifiedOAuthCredential) *issueMutationTools {
	tools := newIssueMutationTools(newToolExecutor(2, time.Second), service, testPrincipal, 1<<20)
	tools.credential = func(context.Context) (*verifiedOAuthCredential, error) { return credential, nil }
	return tools
}

func committedIssueMutation(outcome mcpwork_model.Outcome, replayed bool) *issueMutationExecution {
	return &issueMutationExecution{Receipt: committedMutation(outcome, replayed).Receipt}
}

func TestIssueMutationToolsRequireCapabilityPrincipalAndAttribution(t *testing.T) {
	called := 0
	service := fakeIssueMutationService{
		label: func(context.Context, *user_model.User, workMutationAuthority, issueLabelInput) (*issueMutationExecution, error) {
			called++
			return nil, errors.New("unexpected label mutation")
		},
		comment: func(context.Context, *user_model.User, workMutationAuthority, issueCommentInput) (*issueMutationExecution, error) {
			called++
			return nil, errors.New("unexpected comment mutation")
		},
	}
	otherPrincipal := testCapabilityCredential(oauth2_provider.MCPCapabilityIssueLabel, oauth2_provider.MCPCapabilityIssueComment)
	otherPrincipal.Principal = &user_model.User{ID: 2, IsActive: true}
	for _, test := range []struct {
		name       string
		credential *verifiedOAuthCredential
		request    *mcpsdk.CallToolRequest
		want       string
	}{
		{"read only grant", testCapabilityCredential(), testAttributedRequest(), "not_permitted"},
		{"other capabilities", testCapabilityCredential(oauth2_provider.MCPCapabilityWorkPlan, oauth2_provider.MCPCapabilityActionsRerun), testAttributedRequest(), "not_permitted"},
		{"principal mismatch", otherPrincipal, testAttributedRequest(), "not_permitted"},
		{"malformed attribution", testCapabilityCredential(oauth2_provider.MCPCapabilityIssueLabel, oauth2_provider.MCPCapabilityIssueComment), &mcpsdk.CallToolRequest{Params: &mcpsdk.CallToolParamsRaw{Meta: mcpsdk.Meta{mcpsdk.MetaKeyClientInfo: "not-an-object"}}}, "client_attribution_required"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tools := testIssueMutationTools(service, test.credential)
			_, labelOutput, err := tools.label(t.Context(), test.request, issueLabelInput{})
			require.NoError(t, err)
			_, commentOutput, err := tools.comment(t.Context(), test.request, issueCommentInput{})
			require.NoError(t, err)
			for _, output := range []issueMutationOutput{labelOutput, commentOutput} {
				assert.Equal(t, "error", output.Status)
				require.NotNil(t, output.Problem)
				assert.Equal(t, test.want, output.Problem.Code)
			}
		})
	}
	assert.Zero(t, called)

	labelOnly := testIssueMutationTools(service, testCapabilityCredential(oauth2_provider.MCPCapabilityIssueLabel))
	_, output, err := labelOnly.comment(t.Context(), testAttributedRequest(), issueCommentInput{})
	require.NoError(t, err)
	assert.Equal(t, "not_permitted", output.Problem.Code, "issue:label does not grant issue:comment")
}

func TestIssueMutationToolsReportReceiptOutcomes(t *testing.T) {
	var authorities []workMutationAuthority
	service := fakeIssueMutationService{
		label: func(_ context.Context, _ *user_model.User, authority workMutationAuthority, input issueLabelInput) (*issueMutationExecution, error) {
			authorities = append(authorities, authority)
			if input.Add[0] == "unknown" {
				result := committedIssueMutation(mcpwork_model.OutcomeRejected, false)
				result.Receipt.ProblemCode = "invalid_input"
				return result, nil
			}
			execution := committedIssueMutation(mcpwork_model.OutcomeApplied, false)
			execution.Labels, execution.CurrentResultStatus = []string{"kind/bug"}, "available"
			return execution, nil
		},
		comment: func(_ context.Context, _ *user_model.User, _ workMutationAuthority, input issueCommentInput) (*issueMutationExecution, error) {
			switch input.Markdown {
			case "conflict":
				return nil, mcpwork_service.ErrIdempotencyConflict
			case "unknown":
				return nil, mcpwork_service.ErrOutcomeUnknown
			}
			execution := committedIssueMutation(mcpwork_model.OutcomeApplied, true)
			execution.Comment = &issueCommentReference{ID: 41, URL: "https://forge.example/octo/forge/issues/1#issuecomment-41"}
			execution.CurrentResultStatus = "available"
			return execution, nil
		},
	}
	tools := testIssueMutationTools(service, testCapabilityCredential(oauth2_provider.MCPCapabilityIssueLabel, oauth2_provider.MCPCapabilityIssueComment))
	session := connectToolServer(t, serverTools{issueLabel: tools, issueComment: tools})
	base := map[string]any{"repository": map[string]any{"owner": "octo", "name": "forge"}, "number": 1, "idempotencyKey": "issue-mutation-key-0001"}
	with := func(field string, value any) map[string]any {
		arguments := map[string]any{field: value}
		for key, value := range base {
			arguments[key] = value
		}
		return arguments
	}

	result, output := callTool(t, session, issueLabelToolName, with("add", []any{"kind/bug"}))
	assert.False(t, result.IsError)
	assert.Equal(t, "applied", output["status"])
	assert.Equal(t, []any{"kind/bug"}, output["labels"])
	assert.Equal(t, true, output["operation"].(map[string]any)["changed"])
	require.Len(t, authorities, 1)
	assert.Equal(t, "read:repository issue:label issue:comment", authorities[0].Scope)
	assert.Equal(t, "Example Harness", authorities[0].ClientAttribution.Harness)

	result, output = callTool(t, session, issueLabelToolName, with("add", []any{"unknown"}))
	assert.True(t, result.IsError)
	assert.Equal(t, "rejected", output["status"])
	assert.Equal(t, "invalid_input", problemCode(output))
	assert.NotContains(t, output, "labels")

	result, output = callTool(t, session, issueCommentToolName, with("markdown", "hello"))
	assert.False(t, result.IsError)
	assert.Equal(t, true, output["operation"].(map[string]any)["replayed"])
	assert.EqualValues(t, 41, output["comment"].(map[string]any)["id"])

	for markdown, code := range map[string]string{"conflict": "idempotency_conflict", "unknown": "outcome_unknown"} {
		result, output = callTool(t, session, issueCommentToolName, with("markdown", markdown))
		assert.True(t, result.IsError)
		assert.Equal(t, code, problemCode(output))
	}
}
