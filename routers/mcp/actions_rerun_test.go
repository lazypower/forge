// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
	"gitea.dev/services/oauth2_provider"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeActionsRunService struct {
	loads  []*actionsRunTarget
	err    error
	rerun  func([]*actions_model.ActionRunJob) error
	reruns [][]*actions_model.ActionRunJob
}

func (fake *fakeActionsRunService) Load(context.Context, *user_model.User, string, string, int64) (*actionsRunTarget, error) {
	if fake.err != nil {
		return nil, fake.err
	}
	target := fake.loads[0]
	if len(fake.loads) > 1 {
		fake.loads = fake.loads[1:]
	}
	return target, nil
}

func (fake *fakeActionsRunService) Rerun(_ context.Context, _ *user_model.User, _ *actionsRunTarget, jobs []*actions_model.ActionRunJob) error {
	fake.reruns = append(fake.reruns, jobs)
	if fake.rerun != nil {
		return fake.rerun(jobs)
	}
	return nil
}

func testRunTarget(status actions_model.Status, canWrite bool, jobs ...actions_model.Status) *actionsRunTarget {
	target := &actionsRunTarget{
		Repo: testCollaborationRepository, CanWrite: canWrite,
		Run: &actions_model.ActionRun{ID: 9, RepoID: 1, Repo: testCollaborationRepository, Status: status},
	}
	for index, jobStatus := range jobs {
		target.Jobs = append(target.Jobs, &actions_model.ActionRunJob{ID: int64(index + 1), RunID: 9, Status: jobStatus})
	}
	return target
}

func callRerun(t *testing.T, runs actionsRunService, scope string, capabilities ...oauth2_provider.MCPCapability) actionsRunRerunOutput {
	t.Helper()
	if capabilities == nil {
		capabilities = []oauth2_provider.MCPCapability{oauth2_provider.MCPCapabilityActionsRerun}
	}
	tool := newActionsRunRerunTool(newToolExecutor(1, time.Second), runs, testPrincipal)
	tool.credential = func(context.Context) (*verifiedOAuthCredential, error) {
		return testCapabilityCredential(capabilities...), nil
	}
	_, output, err := tool.call(t.Context(), testAttributedRequest(), actionsRunRerunInput{
		Repository: WorkRepository{Owner: "octo", Name: "forge"}, Run: 9, Scope: scope,
	})
	require.NoError(t, err)
	return output
}

func TestActionsRunRerunLeavesUnfinishedRunsUnchanged(t *testing.T) {
	for _, status := range []actions_model.Status{actions_model.StatusWaiting, actions_model.StatusRunning, actions_model.StatusBlocked} {
		runs := &fakeActionsRunService{loads: []*actionsRunTarget{testRunTarget(status, true, actions_model.StatusFailure)}}
		output := callRerun(t, runs, "")
		assert.Equal(t, "unchanged", output.Status, status.String())
		assert.Equal(t, "run_not_finished", output.Reason)
		require.NotNil(t, output.Run)
		assert.EqualValues(t, 9, output.Run.ID)
		assert.Empty(t, runs.reruns)
	}
}

func TestActionsRunRerunSelectsJobsByScope(t *testing.T) {
	succeeded := &fakeActionsRunService{loads: []*actionsRunTarget{testRunTarget(actions_model.StatusSuccess, true, actions_model.StatusSuccess)}}
	output := callRerun(t, succeeded, "failed")
	assert.Equal(t, "unchanged", output.Status)
	assert.Equal(t, "no_failed_jobs", output.Reason)
	assert.Empty(t, succeeded.reruns)

	failed := &fakeActionsRunService{loads: []*actionsRunTarget{
		testRunTarget(actions_model.StatusFailure, true, actions_model.StatusSuccess, actions_model.StatusFailure, actions_model.StatusCancelled),
		testRunTarget(actions_model.StatusWaiting, true),
	}}
	output = callRerun(t, failed, "")
	assert.Equal(t, "rerun", output.Status)
	assert.Empty(t, output.Reason)
	assert.Equal(t, actions_model.StatusWaiting.String(), output.Run.Status, "the result reflects the run after re-run")
	require.Len(t, failed.reruns, 1)
	require.Len(t, failed.reruns[0], 2)
	assert.EqualValues(t, 2, failed.reruns[0][0].ID)
	assert.EqualValues(t, 3, failed.reruns[0][1].ID)

	all := &fakeActionsRunService{loads: []*actionsRunTarget{testRunTarget(actions_model.StatusSuccess, true, actions_model.StatusSuccess, actions_model.StatusSuccess)}}
	assert.Equal(t, "rerun", callRerun(t, all, "all").Status)
	require.Len(t, all.reruns, 1)
	assert.Len(t, all.reruns[0], 2)
}

func TestActionsRunRerunConcurrentRerunIsUnchanged(t *testing.T) {
	for name, nativeErr := range map[string]error{
		"run no longer done": util.NewInvalidArgumentErrorf("this workflow run is not done"),
		"attempt claimed":    util.NewAlreadyExistErrorf("attempt already exists"),
	} {
		t.Run(name, func(t *testing.T) {
			runs := &fakeActionsRunService{
				loads: []*actionsRunTarget{testRunTarget(actions_model.StatusFailure, true, actions_model.StatusFailure), testRunTarget(actions_model.StatusRunning, true)},
				rerun: func([]*actions_model.ActionRunJob) error { return nativeErr },
			}
			output := callRerun(t, runs, "")
			assert.Equal(t, "unchanged", output.Status)
			assert.Equal(t, "run_not_finished", output.Reason)
		})
	}
}

func TestActionsRunRerunPermissionAndDisclosure(t *testing.T) {
	unavailable := &fakeActionsRunService{err: errActionsRunUnavailable}
	output := callRerun(t, unavailable, "")
	assert.Equal(t, "error", output.Status)
	assert.Equal(t, "unavailable", output.Problem.Code)
	assert.Nil(t, output.Run)

	readOnly := &fakeActionsRunService{loads: []*actionsRunTarget{testRunTarget(actions_model.StatusFailure, false, actions_model.StatusFailure)}}
	output = callRerun(t, readOnly, "")
	assert.Equal(t, "not_permitted", output.Problem.Code)
	assert.Empty(t, readOnly.reruns)

	ungranted := &fakeActionsRunService{loads: []*actionsRunTarget{testRunTarget(actions_model.StatusFailure, true, actions_model.StatusFailure)}}
	output = callRerun(t, ungranted, "", oauth2_provider.MCPCapabilityIssueLabel, oauth2_provider.MCPCapabilityIssueComment)
	assert.Equal(t, "not_permitted", output.Problem.Code)
	assert.Empty(t, ungranted.reruns)

	invalid := &fakeActionsRunService{}
	tool := newActionsRunRerunTool(newToolExecutor(1, time.Second), invalid, testPrincipal)
	_, output, err := tool.call(t.Context(), testAttributedRequest(), actionsRunRerunInput{Repository: WorkRepository{Owner: "octo", Name: "forge"}, Run: 9, Scope: "cancelled"})
	require.NoError(t, err)
	assert.Equal(t, "invalid_input", output.Problem.Code)
}

func TestActionsRunRerunOutputMatchesSchema(t *testing.T) {
	runs := &fakeActionsRunService{loads: []*actionsRunTarget{testRunTarget(actions_model.StatusRunning, true)}}
	tool := newActionsRunRerunTool(newToolExecutor(1, time.Second), runs, testPrincipal)
	tool.credential = func(context.Context) (*verifiedOAuthCredential, error) {
		return testCapabilityCredential(oauth2_provider.MCPCapabilityActionsRerun), nil
	}
	session := connectToolServer(t, serverTools{actionsRunRerun: tool})
	result, output := callTool(t, session, actionsRunRerunToolName, map[string]any{"repository": map[string]any{"owner": "octo", "name": "forge"}, "run": 9})
	assert.False(t, result.IsError)
	assert.Equal(t, "unchanged", output["status"])
	assert.Contains(t, output["run"].(map[string]any)["url"], "/octo/forge/actions/runs/9")
}
