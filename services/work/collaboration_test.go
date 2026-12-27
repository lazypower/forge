// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package work

import (
	"context"
	"testing"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	mcpwork_model "gitea.dev/models/mcpwork"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	issue_service "gitea.dev/services/issue"
	mcpwork_service "gitea.dev/services/mcpwork"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

var collaborationRepo = RepositoryLocator{Owner: "user2", Name: "repo1"}

func runCollaborationMutation(t *testing.T, mutate func(context.Context) (MutationCommit, error)) MutationCommit {
	t.Helper()
	var commit MutationCommit
	require.NoError(t, db.WithWorkTx(t.Context(), func(txCtx context.Context) error {
		var err error
		commit, err = mutate(txCtx)
		return err
	}))
	return commit
}

func issueLabelNames(t *testing.T, issueID int64) []string {
	t.Helper()
	labels, err := issues_model.GetLabelsByIssueID(t.Context(), issueID)
	require.NoError(t, err)
	names := make([]string, 0, len(labels))
	for _, label := range labels {
		names = append(names, label.Name)
	}
	return names
}

func TestLabelIssueAddsRemovesAndConverges(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	label := func(request IssueLabelRequest) MutationCommit {
		return runCollaborationMutation(t, func(ctx context.Context) (MutationCommit, error) {
			return LabelIssueInWorkTx(ctx, owner, collaborationRepo, request)
		})
	}

	commit := label(IssueLabelRequest{IssueNumber: 1, Add: []string{"label2"}, Remove: []string{"label1"}})
	assert.Equal(t, mcpwork_model.OutcomeApplied, commit.Completion.Outcome)
	require.Len(t, commit.Completion.Artifacts, 1)
	assert.Equal(t, mcpwork_model.ArtifactKindIssue, commit.Completion.Artifacts[0].Kind)
	assert.EqualValues(t, 1, commit.Completion.Artifacts[0].ArtifactNumber)
	assert.Len(t, commit.Effects, 1)
	assert.Equal(t, []string{"label2"}, issueLabelNames(t, 1))

	again := label(IssueLabelRequest{IssueNumber: 1, Add: []string{"label2"}, Remove: []string{"label1"}})
	assert.Equal(t, mcpwork_model.OutcomeUnchanged, again.Completion.Outcome)
	assert.Empty(t, again.Effects)

	pull := label(IssueLabelRequest{IssueNumber: 2, Add: []string{"label2"}})
	assert.Equal(t, mcpwork_model.OutcomeApplied, pull.Completion.Outcome)
	assert.Contains(t, issueLabelNames(t, 2), "label2")
}

func TestLabelIssueReplacesExclusiveScope(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	for _, name := range []string{"priority/high", "priority/low"} {
		require.NoError(t, issues_model.NewLabel(t.Context(), &issues_model.Label{RepoID: 1, Name: name, Exclusive: true, Color: "#ff0000"}))
	}
	for _, name := range []string{"priority/high", "priority/low"} {
		commit := runCollaborationMutation(t, func(ctx context.Context) (MutationCommit, error) {
			return LabelIssueInWorkTx(ctx, owner, collaborationRepo, IssueLabelRequest{IssueNumber: 1, Add: []string{name}})
		})
		assert.Equal(t, mcpwork_model.OutcomeApplied, commit.Completion.Outcome)
	}
	assert.ElementsMatch(t, []string{"label1", "priority/low"}, issueLabelNames(t, 1))
}

func TestLabelIssueRejectsInvalidAndUnauthorizedRequests(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	for _, test := range []struct {
		name    string
		doer    *user_model.User
		locator RepositoryLocator
		request IssueLabelRequest
		problem string
	}{
		{"unknown label", owner, collaborationRepo, IssueLabelRequest{IssueNumber: 1, Add: []string{"label2", "unknown"}}, "invalid_input"},
		{"add and remove overlap", owner, collaborationRepo, IssueLabelRequest{IssueNumber: 1, Add: []string{"label2"}, Remove: []string{"label2"}}, "invalid_input"},
		{"empty change", owner, collaborationRepo, IssueLabelRequest{IssueNumber: 1}, "invalid_input"},
		{"read-only principal", reader, collaborationRepo, IssueLabelRequest{IssueNumber: 1, Add: []string{"label2"}}, "not_permitted"},
		{"private repository", reader, RepositoryLocator{Owner: "user2", Name: "repo2"}, IssueLabelRequest{IssueNumber: 1, Add: []string{"label2"}}, "unavailable"},
		{"missing repository", owner, RepositoryLocator{Owner: "user2", Name: "missing"}, IssueLabelRequest{IssueNumber: 1, Add: []string{"label2"}}, "unavailable"},
		{"missing issue", owner, collaborationRepo, IssueLabelRequest{IssueNumber: 999, Add: []string{"label2"}}, "unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			commit := runCollaborationMutation(t, func(ctx context.Context) (MutationCommit, error) {
				return LabelIssueInWorkTx(ctx, test.doer, test.locator, test.request)
			})
			assert.Equal(t, mcpwork_model.OutcomeRejected, commit.Completion.Outcome)
			assert.Equal(t, test.problem, commit.Completion.ProblemCode)
			assert.Empty(t, commit.Effects)
			assert.Equal(t, []string{"label1"}, issueLabelNames(t, 1))
		})
	}
}

func TestCommentIssueRespectsLockAndVisibility(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	comment := func(doer *user_model.User, locator RepositoryLocator, request IssueCommentRequest) MutationCommit {
		return runCollaborationMutation(t, func(ctx context.Context) (MutationCommit, error) {
			return CommentIssueInWorkTx(ctx, doer, locator, request)
		})
	}

	posted := comment(reader, collaborationRepo, IssueCommentRequest{IssueNumber: 1, Markdown: "Looks good to me"})
	assert.Equal(t, mcpwork_model.OutcomeApplied, posted.Completion.Outcome)
	require.Len(t, posted.Completion.Events, 1)
	assert.Equal(t, mcpwork_model.EventKindIssueComment, posted.Completion.Events[0].Kind)
	assert.Len(t, posted.Effects, 1)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: posted.Completion.Events[0].EventID, IssueID: 1, PosterID: reader.ID, Content: "Looks good to me"})

	assert.Equal(t, "invalid_input", comment(reader, collaborationRepo, IssueCommentRequest{IssueNumber: 1, Markdown: " \n"}).Completion.ProblemCode)
	assert.Equal(t, "unavailable", comment(reader, RepositoryLocator{Owner: "user2", Name: "repo2"}, IssueCommentRequest{IssueNumber: 1, Markdown: "hidden"}).Completion.ProblemCode)

	_, err := db.GetEngine(t.Context()).ID(1).Cols("is_locked").Update(&issues_model.Issue{IsLocked: true})
	require.NoError(t, err)
	assert.Equal(t, "not_permitted", comment(reader, collaborationRepo, IssueCommentRequest{IssueNumber: 1, Markdown: "locked"}).Completion.ProblemCode)
	assert.Equal(t, mcpwork_model.OutcomeApplied, comment(owner, collaborationRepo, IssueCommentRequest{IssueNumber: 1, Markdown: "maintainer note"}).Completion.Outcome)
}

func TestCommentIssueReplayPostsOnceAndNotifiesOnce(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	receipts, err := mcpwork_service.NewService([]byte(mutationReceiptSecret))
	require.NoError(t, err)
	request := receiptRequest("issue.comment", "issue-comment-replay-000000000001")
	before := unittest.GetCount(t, &issues_model.Comment{IssueID: 1}, builder.Eq{"type": issues_model.CommentTypeComment})

	dispatches := 0
	mutate := func(ctx context.Context, _ mcpwork_service.Operation) (MutationCommit, error) {
		commit, err := CommentIssueInWorkTx(ctx, owner, collaborationRepo, IssueCommentRequest{IssueNumber: 1, Markdown: "posted once"})
		commit.dispatchEffect = func(context.Context, issue_service.PostCommitEffect) { dispatches++ }
		return commit, err
	}
	first, _, err := ApplyReceiptMutation(t.Context(), receipts, request, mutate)
	require.NoError(t, err)
	assert.False(t, first.Replayed)
	assert.Equal(t, mcpwork_model.OutcomeApplied, first.Outcome)

	replayed, _, err := ApplyReceiptMutation(t.Context(), receipts, request, mutate)
	require.NoError(t, err)
	assert.True(t, replayed.Replayed)
	assert.Equal(t, first.OperationUUID, replayed.OperationUUID)
	assert.Equal(t, 1, dispatches)
	assert.Equal(t, before+1, unittest.GetCount(t, &issues_model.Comment{IssueID: 1}, builder.Eq{"type": issues_model.CommentTypeComment}))

	presentation, err := receipts.Present(t.Context(), first.OperationUUID, mcpwork_service.CurrentReferencePermission(owner))
	require.NoError(t, err)
	require.True(t, presentation.Available)
	require.Len(t, presentation.Events, 1)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: presentation.Events[0].EventID, Content: "posted once"})
}
