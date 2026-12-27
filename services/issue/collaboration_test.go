// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package issue

import (
	"testing"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func issueIndexes(page *SearchPage) []int64 {
	indexes := make([]int64, 0, len(page.Issues))
	for _, issue := range page.Issues {
		indexes = append(indexes, issue.Index)
	}
	return indexes
}

func TestSearchRepositoryIssuesRespectsKindStateAndLabels(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	search := func(request SearchRequest) *SearchPage {
		t.Helper()
		request.Owner, request.Repository, request.Page = "user2", "repo1", 1
		if request.PageSize == 0 {
			request.PageSize = 20
		}
		page, err := SearchRepositoryIssues(t.Context(), reader, request)
		require.NoError(t, err)
		return page
	}

	assert.ElementsMatch(t, []int64{1}, issueIndexes(search(SearchRequest{State: StateOpen, Kind: KindIssue})))
	assert.ElementsMatch(t, []int64{2, 3, 5}, issueIndexes(search(SearchRequest{State: StateOpen, Kind: KindPullRequest})))
	assert.ElementsMatch(t, []int64{4}, issueIndexes(search(SearchRequest{State: StateClosed, Kind: KindAll})))
	assert.ElementsMatch(t, []int64{1, 2}, issueIndexes(search(SearchRequest{State: StateAll, Kind: KindAll, Labels: []string{"label1"}})))
	assert.Empty(t, search(SearchRequest{State: StateAll, Kind: KindAll, Labels: []string{"label1", "label2"}}).Issues)
	assert.Empty(t, search(SearchRequest{State: StateAll, Kind: KindAll, Labels: []string{"missing"}}).Issues)

	paged := search(SearchRequest{State: StateAll, Kind: KindAll, PageSize: 2})
	assert.Len(t, paged.Issues, 2)
	assert.True(t, paged.HasMore)
	labeled := search(SearchRequest{State: StateOpen, Kind: KindIssue})
	require.Len(t, labeled.Issues, 1)
	require.NotNil(t, labeled.Issues[0].Poster)
	require.Len(t, labeled.Issues[0].Labels, 1)
	assert.Equal(t, "label1", labeled.Issues[0].Labels[0].Name)
}

func TestSearchRepositoryIssuesDoesNotDiscloseUnreadableTargets(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	outsider := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	for _, target := range []SearchRequest{
		{Owner: "user2", Repository: "repo2"},   // private, no access
		{Owner: "user2", Repository: "missing"}, // nonexistent
	} {
		target.State, target.Kind, target.Page, target.PageSize = StateAll, KindAll, 1, 20
		_, err := SearchRepositoryIssues(t.Context(), outsider, target)
		assert.ErrorIs(t, err, ErrCollaborationUnavailable)
	}

	_, err := db.DeleteByBean(t.Context(), &repo_model.RepoUnit{RepoID: 1, Type: unit.TypeIssues})
	require.NoError(t, err)
	_, err = SearchRepositoryIssues(t.Context(), outsider, SearchRequest{Owner: "user2", Repository: "repo1", State: StateAll, Kind: KindIssue, Page: 1, PageSize: 20})
	assert.ErrorIs(t, err, ErrCollaborationUnavailable)
	page, err := SearchRepositoryIssues(t.Context(), outsider, SearchRequest{Owner: "user2", Repository: "repo1", State: StateAll, Kind: KindAll, Page: 1, PageSize: 20})
	require.NoError(t, err)
	for _, issue := range page.Issues {
		assert.True(t, issue.IsPull, "issues must not be listed when only pull requests are readable")
	}
	assert.NotEmpty(t, page.Issues)
}

func TestListPlainIssueCommentsPagesPlainCommentsOnly(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	first, err := ListPlainIssueComments(t.Context(), reader, CommentPageRequest{Owner: "user2", Repository: "repo1", Number: 1, Limit: 1})
	require.NoError(t, err)
	require.Len(t, first.Comments, 1)
	assert.True(t, first.HasMore)
	assert.EqualValues(t, 2, first.Comments[0].ID)
	require.NotNil(t, first.Comments[0].Poster)
	require.NotNil(t, first.Comments[0].Issue)

	rest, err := ListPlainIssueComments(t.Context(), reader, CommentPageRequest{Owner: "user2", Repository: "repo1", Number: 1, AfterID: first.Comments[0].ID, Limit: 10})
	require.NoError(t, err)
	assert.False(t, rest.HasMore)
	for _, comment := range rest.Comments {
		assert.Equal(t, issues_model.CommentTypeComment, comment.Type)
		assert.Greater(t, comment.ID, first.Comments[0].ID)
	}

	pull, err := ListPlainIssueComments(t.Context(), reader, CommentPageRequest{Owner: "user2", Repository: "repo1", Number: 2, Limit: 50})
	require.NoError(t, err)
	assert.Empty(t, pull.Comments, "code and review comments are not plain comments")

	for _, request := range []CommentPageRequest{
		{Owner: "user2", Repository: "repo2", Number: 1, Limit: 10}, // private
		{Owner: "user2", Repository: "repo1", Number: 999, Limit: 10},
	} {
		_, err := ListPlainIssueComments(t.Context(), reader, request)
		assert.ErrorIs(t, err, ErrCollaborationUnavailable)
	}
}

func TestListRepositoryLabelsIncludesOrganizationLabels(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	labels, err := ListRepositoryLabels(t.Context(), owner, "org3", "repo3")
	require.NoError(t, err)
	names := make([]string, 0, len(labels))
	for _, label := range labels {
		names = append(names, label.Name)
	}
	assert.Contains(t, names, "orglabel3")
	assert.Contains(t, names, "orglabel4")

	outsider := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	_, err = ListRepositoryLabels(t.Context(), outsider, "org3", "repo3")
	assert.ErrorIs(t, err, ErrCollaborationUnavailable)
}

func TestResolveLabelNamesPrefersRepositoryLabels(t *testing.T) {
	repoLabel := &issues_model.Label{ID: 1, RepoID: 7, Name: "triage"}
	orgLabel := &issues_model.Label{ID: 2, OrgID: 3, Name: "triage"}
	other := &issues_model.Label{ID: 3, OrgID: 3, Name: "kind/bug"}
	resolved, ok := ResolveLabelNames([]*issues_model.Label{repoLabel, orgLabel, other}, []string{"kind/bug", "triage"})
	require.True(t, ok)
	assert.Equal(t, []*issues_model.Label{other, repoLabel}, resolved)
	_, ok = ResolveLabelNames([]*issues_model.Label{repoLabel}, []string{"triage", "unknown"})
	assert.False(t, ok)
}
