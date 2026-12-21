// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package work

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	issue_service "gitea.dev/services/issue"
	mcpwork_service "gitea.dev/services/mcpwork"
)

const (
	maxIssueLabelNames      = 50
	maxIssueLabelNameLength = 255
	maxIssueCommentBytes    = 65536
)

// IssueLabelRequest adds and removes labels by name on one issue or pull request.
type IssueLabelRequest struct {
	IssueNumber int64
	Add         []string
	Remove      []string
}

// IssueCommentRequest posts one plain Markdown comment on an issue or pull request.
type IssueCommentRequest struct {
	IssueNumber int64
	Markdown    string
}

// LabelIssueInWorkTx applies one label change inside a receipt callback.
// Unknown names reject the whole change so no partial label set is applied.
func LabelIssueInWorkTx(ctx context.Context, doer *user_model.User, locator RepositoryLocator, request IssueLabelRequest) (MutationCommit, error) {
	if !validIssueLabelRequest(request) {
		return rejected("invalid_input"), nil
	}
	repo, issue, permission, rejection, err := collaborationIssue(ctx, doer, locator, request.IssueNumber)
	if err != nil || rejection != "" {
		return rejected(rejection), err
	}
	if !permission.CanWriteIssuesOrPulls(issue.IsPull) {
		return rejected("not_permitted"), nil
	}
	available, err := issue_service.AvailableLabels(ctx, repo)
	if err != nil {
		return MutationCommit{}, err
	}
	added, addKnown := issue_service.ResolveLabelNames(available, request.Add)
	removed, removeKnown := issue_service.ResolveLabelNames(available, request.Remove)
	if !addKnown || !removeKnown {
		return rejected("invalid_input"), nil
	}
	current, err := issues_model.GetLabelsByIssueID(ctx, issue.ID)
	if err != nil {
		return MutationCommit{}, err
	}
	removedIDs := make(map[int64]struct{}, len(removed))
	for _, label := range removed {
		removedIDs[label.ID] = struct{}{}
	}
	desired := make([]*issues_model.Label, 0, len(current)+len(added))
	for _, label := range current {
		if _, ok := removedIDs[label.ID]; !ok {
			desired = append(desired, label)
		}
	}
	desired = append(desired, added...) // later entries win an exclusive scope
	changed, effect, err := issue_service.ChangeWorkIssueLabelsInTx(ctx, issue, doer, desired)
	if err != nil {
		return MutationCommit{}, err
	}
	var effects []issue_service.PostCommitEffect
	if effect != nil {
		effects = append(effects, *effect)
	}
	return applied(changed, []mcpwork_service.ArtifactReference{issueArtifact(issue, "")}, nil, effects, nil), nil
}

// CommentIssueInWorkTx posts one comment inside a receipt callback so a replay
// returns the recorded comment instead of posting again.
func CommentIssueInWorkTx(ctx context.Context, doer *user_model.User, locator RepositoryLocator, request IssueCommentRequest) (MutationCommit, error) {
	if request.IssueNumber <= 0 || strings.TrimSpace(request.Markdown) == "" ||
		len(request.Markdown) > maxIssueCommentBytes || !utf8.ValidString(request.Markdown) {
		return rejected("invalid_input"), nil
	}
	repo, issue, permission, rejection, err := collaborationIssue(ctx, doer, locator, request.IssueNumber)
	if err != nil || rejection != "" {
		return rejected(rejection), err
	}
	if issue.IsLocked && !permission.CanWriteIssuesOrPulls(issue.IsPull) && !doer.IsAdmin {
		return rejected("not_permitted"), nil
	}
	comment, effect, err := issue_service.CreateWorkIssueCommentInTx(ctx, doer, repo, issue, request.Markdown)
	if errors.Is(err, user_model.ErrBlockedUser) {
		return rejected("not_permitted"), nil
	}
	if err != nil {
		return MutationCommit{}, err
	}
	return applied(true, []mcpwork_service.ArtifactReference{issueArtifact(issue, "")},
		[]mcpwork_service.EventReference{issueEvent(issue, comment)}, []issue_service.PostCommitEffect{effect}, nil), nil
}

// collaborationIssue resolves a readable issue or pull request; missing and
// unreadable targets share one rejection.
func collaborationIssue(ctx context.Context, doer *user_model.User, locator RepositoryLocator, number int64) (*repo_model.Repository, *issues_model.Issue, access_model.Permission, string, error) {
	repositoryID, commit, err := resolveMutationRepository(ctx, locator)
	if err != nil || commit != nil {
		return nil, nil, access_model.Permission{}, dereferenceMutationCommit(commit).Completion.ProblemCode, err
	}
	repo, permission, rejection, err := mutationRepository(ctx, doer, repositoryID, false, false)
	if err != nil || rejection != "" {
		return nil, nil, permission, rejection, err
	}
	issue, err := issues_model.GetIssueByIndex(ctx, repo.ID, number)
	if issues_model.IsErrIssueNotExist(err) {
		return nil, nil, permission, "unavailable", nil
	}
	if err != nil {
		return nil, nil, permission, "", err
	}
	if !permission.CanReadIssuesOrPulls(issue.IsPull) {
		return nil, nil, permission, "unavailable", nil
	}
	issue.Repo = repo
	return repo, issue, permission, "", nil
}

func validIssueLabelRequest(request IssueLabelRequest) bool {
	if request.IssueNumber <= 0 || len(request.Add)+len(request.Remove) == 0 ||
		len(request.Add) > maxIssueLabelNames || len(request.Remove) > maxIssueLabelNames {
		return false
	}
	seen := make(map[string]struct{}, len(request.Add)+len(request.Remove))
	for _, name := range append(append([]string(nil), request.Add...), request.Remove...) {
		if name == "" || len(name) > maxIssueLabelNameLength || !utf8.ValidString(name) {
			return false
		}
		if _, duplicate := seen[name]; duplicate {
			return false
		}
		seen[name] = struct{}{}
	}
	return true
}
