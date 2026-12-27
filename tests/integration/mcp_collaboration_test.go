// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/http/httptest"
	"testing"

	auth_model "gitea.dev/models/auth"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/routers"
	"gitea.dev/tests"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

func TestMCPIssueCollaborationReplaysWithoutDuplicateEffects(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	var productionRoutes http.Handler
	forgeServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		productionRoutes.ServeHTTP(w, req)
	}))
	forgeServer.StartTLS()
	defer forgeServer.Close()

	defer test.MockVariableValue(&setting.AppURL, forgeServer.URL+"/")()
	defer test.MockVariableValue(&setting.MCP.Enabled, true)()
	defer test.MockVariableValue(&setting.MCP.Authentication, setting.MCPAuthenticationProfileOAuth)()
	defer test.MockVariableValue(&setting.MCP.IssueCollaborationEnabled, true)()
	defer test.MockVariableValue(&setting.OAuth2.Enabled, true)()
	defer test.MockVariableValue(&setting.OAuth2.JWTClaimIssuer, forgeServer.URL)()
	require.NoError(t, auth_model.Init(t.Context()))
	defer test.MockVariableValue(&testWebRoutes, routers.NormalRoutes())()
	productionRoutes = testWebRoutes

	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4})
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: repo.OwnerID})
	issue := &issues_model.Issue{RepoID: repo.ID, Repo: repo, PosterID: owner.ID, Poster: owner, Title: "Collaboration target"}
	require.NoError(t, issues_model.NewIssue(t.Context(), repo, issue, nil, nil))
	require.NoError(t, issues_model.NewLabel(t.Context(), &issues_model.Label{RepoID: repo.ID, Name: "triage", Color: "#00aabb"}))
	repository := map[string]any{"owner": repo.OwnerName, "name": repo.Name}
	attribution := mcpsdk.Meta{"io.gitea.forge/clientAttribution": map[string]any{"model": "Example Model"}}

	readSession, _ := connectMCPWorkProfile(t, forgeServer, "read:repository")
	denied := callMCPWorkToolWithMeta(t, readSession, "issue.comment", map[string]any{
		"repository": repository, "number": issue.Index, "idempotencyKey": "collab-denied-comment-0001", "markdown": "denied",
	}, attribution)
	assert.Equal(t, "not_permitted", denied["problem"].(map[string]any)["code"])

	session, _ := connectMCPWorkProfile(t, forgeServer, "read:repository issue:label issue:comment")
	labelInput := map[string]any{"repository": repository, "number": issue.Index, "idempotencyKey": "collab-label-key-00000001", "add": []any{"triage"}}
	labeled := callMCPWorkToolWithMeta(t, session, "issue.label", labelInput, attribution)
	assert.Equal(t, "applied", labeled["status"])
	assert.Equal(t, []any{"triage"}, labeled["labels"])
	relabeled := callMCPWorkToolWithMeta(t, session, "issue.label", labelInput, attribution)
	assert.Equal(t, true, relabeled["operation"].(map[string]any)["replayed"])

	commentInput := map[string]any{"repository": repository, "number": issue.Index, "idempotencyKey": "collab-comment-key-0000001", "markdown": "Posted through MCP"}
	commented := callMCPWorkToolWithMeta(t, session, "issue.comment", commentInput, attribution)
	assert.Equal(t, "applied", commented["status"])
	comment := commented["comment"].(map[string]any)
	replayed := callMCPWorkToolWithMeta(t, session, "issue.comment", commentInput, attribution)
	assert.Equal(t, true, replayed["operation"].(map[string]any)["replayed"])
	assert.Equal(t, comment["id"], replayed["comment"].(map[string]any)["id"])
	assert.Equal(t, 1, unittest.GetCount(t, &issues_model.Comment{IssueID: issue.ID}, builder.Eq{"type": issues_model.CommentTypeComment}))

	found := callMCPWorkTool(t, readSession, "issue.search", map[string]any{"repository": repository, "labels": []any{"triage"}})
	require.Len(t, found["issues"], 1)
	assert.EqualValues(t, issue.Index, found["issues"].([]any)[0].(map[string]any)["number"])
	listed := callMCPWorkTool(t, readSession, "issue_comment.list", map[string]any{"repository": repository, "number": issue.Index})
	require.Len(t, listed["comments"], 1)
	assert.Equal(t, "Posted through MCP", listed["comments"].([]any)[0].(map[string]any)["markdown"])
}
