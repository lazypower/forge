// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"context"
	"errors"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	issue_indexer "gitea.dev/modules/indexer/issues"
	"gitea.dev/modules/optional"

	"xorm.io/builder"
)

// ErrCollaborationUnavailable covers both missing and unreadable targets so
// callers cannot distinguish existence from permission.
var ErrCollaborationUnavailable = errors.New("collaboration target is unavailable")

// Kind selects issues, pull requests, or both.
type Kind string

const (
	KindIssue       Kind = "issue"
	KindPullRequest Kind = "pull_request"
	KindAll         Kind = "all"
)

// State selects open, closed, or all issues.
type State string

const (
	StateOpen   State = "open"
	StateClosed State = "closed"
	StateAll    State = "all"
)

// SearchRequest is one bounded page of a single-repository search.
type SearchRequest struct {
	Owner      string
	Repository string
	Keyword    string
	State      State
	Kind       Kind
	Labels     []string
	Page       int
	PageSize   int
}

// SearchPage holds issues with poster, labels, and repository loaded.
type SearchPage struct {
	Issues  issues_model.IssueList
	HasMore bool
}

// CommentPageRequest selects plain comments after one comment ID.
type CommentPageRequest struct {
	Owner      string
	Repository string
	Number     int64
	AfterID    int64
	Limit      int
}

// CommentPage holds plain comments in ID order with posters and issue loaded.
type CommentPage struct {
	Comments issues_model.CommentList
	HasMore  bool
}

// readableCollaborationRepository resolves a repository whose issues or pull
// requests the doer can read.
func readableCollaborationRepository(ctx context.Context, doer *user_model.User, owner, name string) (*repo_model.Repository, access_model.Permission, error) {
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, access_model.Permission{}, ErrCollaborationUnavailable
	}
	if err != nil {
		return nil, access_model.Permission{}, err
	}
	permission, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return nil, access_model.Permission{}, err
	}
	if !permission.CanRead(unit.TypeIssues) && !permission.CanRead(unit.TypePullRequests) {
		return nil, access_model.Permission{}, ErrCollaborationUnavailable
	}
	return repo, permission, nil
}

// SearchRepositoryIssues searches one repository through the issue indexer and
// never returns a kind the doer cannot read.
func SearchRepositoryIssues(ctx context.Context, doer *user_model.User, request SearchRequest) (*SearchPage, error) {
	repo, permission, err := readableCollaborationRepository(ctx, doer, request.Owner, request.Repository)
	if err != nil {
		return nil, err
	}
	isPull, ok := readableIssueKind(permission, request.Kind)
	if !ok {
		return nil, ErrCollaborationUnavailable
	}
	var labelIDs []int64
	if len(request.Labels) > 0 {
		available, err := AvailableLabels(ctx, repo)
		if err != nil {
			return nil, err
		}
		labels, known := ResolveLabelNames(available, request.Labels)
		if !known {
			return &SearchPage{Issues: issues_model.IssueList{}}, nil
		}
		for _, label := range labels {
			labelIDs = append(labelIDs, label.ID)
		}
	}
	var isClosed optional.Option[bool]
	switch request.State {
	case StateOpen:
		isClosed = optional.Some(false)
	case StateClosed:
		isClosed = optional.Some(true)
	}
	ids, total, err := issue_indexer.SearchIssues(ctx, &issue_indexer.SearchOptions{
		Paginator:        &db.ListOptions{Page: request.Page, PageSize: request.PageSize},
		Keyword:          request.Keyword,
		RepoIDs:          []int64{repo.ID},
		IsPull:           isPull,
		IsClosed:         isClosed,
		IncludedLabelIDs: labelIDs,
		SortBy:           issue_indexer.SortByUpdatedDesc,
	})
	if err != nil {
		return nil, err
	}
	issues, err := issues_model.GetIssuesByIDs(ctx, ids, true)
	if err != nil {
		return nil, err
	}
	// The indexer may lag native state; recheck kind against the loaded rows.
	visible := make(issues_model.IssueList, 0, len(issues))
	for _, issue := range issues {
		if issue.RepoID == repo.ID && permission.CanReadIssuesOrPulls(issue.IsPull) {
			issue.Repo = repo
			visible = append(visible, issue)
		}
	}
	if err := visible.LoadPosters(ctx); err != nil {
		return nil, err
	}
	if err := visible.LoadLabels(ctx); err != nil {
		return nil, err
	}
	return &SearchPage{Issues: visible, HasMore: int64(request.Page*request.PageSize) < total}, nil
}

func readableIssueKind(permission access_model.Permission, kind Kind) (optional.Option[bool], bool) {
	canReadIssues, canReadPulls := permission.CanRead(unit.TypeIssues), permission.CanRead(unit.TypePullRequests)
	switch kind {
	case KindIssue:
		return optional.Some(false), canReadIssues
	case KindPullRequest:
		return optional.Some(true), canReadPulls
	case KindAll:
		switch {
		case canReadIssues && canReadPulls:
			return optional.None[bool](), true
		case canReadIssues:
			return optional.Some(false), true
		case canReadPulls:
			return optional.Some(true), true
		}
	}
	return optional.None[bool](), false
}

// ListPlainIssueComments returns plain comments only; timeline events and
// review comments are excluded.
func ListPlainIssueComments(ctx context.Context, doer *user_model.User, request CommentPageRequest) (*CommentPage, error) {
	repo, permission, err := readableCollaborationRepository(ctx, doer, request.Owner, request.Repository)
	if err != nil {
		return nil, err
	}
	issue, err := issues_model.GetIssueByIndex(ctx, repo.ID, request.Number)
	if issues_model.IsErrIssueNotExist(err) {
		return nil, ErrCollaborationUnavailable
	}
	if err != nil {
		return nil, err
	}
	if !permission.CanReadIssuesOrPulls(issue.IsPull) {
		return nil, ErrCollaborationUnavailable
	}
	issue.Repo = repo
	comments := make(issues_model.CommentList, 0, request.Limit+1)
	if err := db.GetEngine(ctx).Where(builder.Eq{"issue_id": issue.ID, "type": issues_model.CommentTypeComment}.And(builder.Gt{"id": request.AfterID})).
		OrderBy("id").Limit(request.Limit + 1).Find(&comments); err != nil {
		return nil, err
	}
	hasMore := len(comments) > request.Limit
	if hasMore {
		comments = comments[:request.Limit]
	}
	if err := comments.LoadPosters(ctx); err != nil {
		return nil, err
	}
	for _, comment := range comments {
		comment.Issue = issue
	}
	return &CommentPage{Comments: comments, HasMore: hasMore}, nil
}

// ListRepositoryLabels returns the labels an issue in the repository may carry.
func ListRepositoryLabels(ctx context.Context, doer *user_model.User, owner, name string) ([]*issues_model.Label, error) {
	repo, _, err := readableCollaborationRepository(ctx, doer, owner, name)
	if err != nil {
		return nil, err
	}
	return AvailableLabels(ctx, repo)
}

// AvailableLabels lists repository labels, then organization labels when the
// repository belongs to an organization, each ordered by name.
func AvailableLabels(ctx context.Context, repo *repo_model.Repository) ([]*issues_model.Label, error) {
	labels, err := issues_model.GetLabelsByRepoID(ctx, repo.ID, "", db.ListOptions{})
	if err != nil {
		return nil, err
	}
	if err := repo.LoadOwner(ctx); err != nil {
		return nil, err
	}
	if repo.Owner.IsOrganization() {
		orgLabels, err := issues_model.GetLabelsByOrgID(ctx, repo.OwnerID, "", db.ListOptions{})
		if err != nil {
			return nil, err
		}
		labels = append(labels, orgLabels...)
	}
	return labels, nil
}

// ResolveLabelNames maps names to available labels in request order. A
// repository label shadows an organization label of the same name.
func ResolveLabelNames(available []*issues_model.Label, names []string) ([]*issues_model.Label, bool) {
	byName := make(map[string]*issues_model.Label, len(available))
	for _, label := range available {
		if existing, ok := byName[label.Name]; ok && existing.BelongsToRepo() {
			continue
		}
		byName[label.Name] = label
	}
	resolved := make([]*issues_model.Label, 0, len(names))
	for _, name := range names {
		label, ok := byName[name]
		if !ok {
			return nil, false
		}
		resolved = append(resolved, label)
	}
	return resolved, true
}
