// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"errors"

	actions_model "gitea.dev/models/actions"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/oauth2_provider"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const actionsRunRerunContent = "The structured Actions run re-run result is in structuredContent."

var errActionsRunUnavailable = errors.New("actions run is unavailable")

type actionsRunRerunInput struct {
	Repository WorkRepository `json:"repository"`
	Run        int64          `json:"run"`
	Scope      string         `json:"scope,omitempty"`
}

type actionsRunResult struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	URL    string `json:"url"`
}

type actionsRunRerunOutput struct {
	SchemaVersion string            `json:"schemaVersion"`
	Status        string            `json:"status"`
	Reason        string            `json:"reason,omitempty"`
	Run           *actionsRunResult `json:"run,omitempty"`
	Problem       *workProblem      `json:"problem,omitempty"`
}

// actionsRunTarget is a run the caller can read, with its latest-attempt jobs.
type actionsRunTarget struct {
	Repo     *repo_model.Repository
	Run      *actions_model.ActionRun
	Jobs     actions_model.ActionJobList
	CanWrite bool
}

type actionsRunService interface {
	Load(ctx context.Context, doer *user_model.User, owner, name string, runID int64) (*actionsRunTarget, error)
	Rerun(ctx context.Context, doer *user_model.User, target *actionsRunTarget, jobs []*actions_model.ActionRunJob) error
}

type nativeActionsRunService struct{}

func (nativeActionsRunService) Load(ctx context.Context, doer *user_model.User, owner, name string, runID int64) (*actionsRunTarget, error) {
	if !setting.Actions.Enabled {
		return nil, errActionsRunUnavailable
	}
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, errActionsRunUnavailable
	}
	if err != nil {
		return nil, err
	}
	permission, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	if !permission.CanRead(unit.TypeActions) {
		return nil, errActionsRunUnavailable
	}
	run, err := actions_model.GetRunByRepoAndID(ctx, repo.ID, runID)
	if errors.Is(err, util.ErrNotExist) {
		return nil, errActionsRunUnavailable
	}
	if err != nil {
		return nil, err
	}
	run.Repo = repo
	jobs, err := actions_model.GetLatestAttemptJobsByRepoAndRunID(ctx, repo.ID, run.ID)
	if err != nil {
		return nil, err
	}
	return &actionsRunTarget{Repo: repo, Run: run, Jobs: jobs, CanWrite: permission.CanWrite(unit.TypeActions) && !repo.IsArchived}, nil
}

func (nativeActionsRunService) Rerun(ctx context.Context, doer *user_model.User, target *actionsRunTarget, jobs []*actions_model.ActionRunJob) error {
	_, err := actions_service.RerunWorkflowRunJobs(ctx, target.Repo, target.Run, doer, jobs)
	return err
}

type actionsRunRerunTool struct {
	executor   *toolExecutor
	runs       actionsRunService
	principal  authenticatedUserLookup
	credential func(context.Context) (*verifiedOAuthCredential, error)
}

func newActionsRunRerunTool(executor *toolExecutor, runs actionsRunService, principal authenticatedUserLookup) *actionsRunRerunTool {
	return &actionsRunRerunTool{executor: executor, runs: runs, principal: principal, credential: authenticatedOAuthCredential}
}

func registerActionsRunRerunTool(server *mcpsdk.Server, tool *actionsRunRerunTool) {
	mcpsdk.AddTool(server, declaredCollaborationToolContracts()[actionsRunRerunToolName], tool.call)
}

// call re-runs only finished runs, so a retry while the re-run is active returns
// unchanged; a retry after it finishes starts another bounded attempt (ADR 0005).
func (tool *actionsRunRerunTool) call(ctx context.Context, request *mcpsdk.CallToolRequest, input actionsRunRerunInput) (*mcpsdk.CallToolResult, actionsRunRerunOutput, error) {
	scope := defaultString(input.Scope, "failed")
	if input.Run <= 0 || !validWorkRepository(input.Repository) || (scope != "failed" && scope != "all") {
		return actionsRunRerunError("invalid_input", false)
	}
	executionCtx, release, err := tool.executor.begin(ctx)
	if errors.Is(err, errToolCapacityUnavailable) {
		return actionsRunRerunError("busy", true)
	}
	if err != nil {
		return actionsRunRerunError("cancelled", true)
	}
	defer release()

	doer, _, problem := authorizedMutation(executionCtx, request, tool.principal, tool.credential, oauth2_provider.MCPCapabilityActionsRerun)
	if problem != "" {
		return actionsRunRerunError(problem, false)
	}
	target, err := tool.runs.Load(executionCtx, doer, input.Repository.Owner, input.Repository.Name, input.Run)
	if err != nil {
		return tool.mapError(ctx, executionCtx, err)
	}
	if !target.CanWrite {
		return actionsRunRerunError("not_permitted", false)
	}
	if !target.Run.Status.IsDone() {
		return actionsRunRerunUnchanged(executionCtx, target, "run_not_finished")
	}
	jobs := []*actions_model.ActionRunJob(target.Jobs)
	if scope == "failed" {
		if jobs = actions_service.GetFailedJobsForRerun(target.Jobs); len(jobs) == 0 {
			return actionsRunRerunUnchanged(executionCtx, target, "no_failed_jobs")
		}
	}
	if err := tool.runs.Rerun(executionCtx, doer, target, jobs); err != nil {
		if errors.Is(err, util.ErrInvalidArgument) || errors.Is(err, util.ErrAlreadyExist) {
			// A concurrent re-run makes the run unfinished or claims the attempt first; report it like any other.
			if current, loadErr := tool.runs.Load(executionCtx, doer, input.Repository.Owner, input.Repository.Name, input.Run); loadErr == nil && !current.Run.Status.IsDone() {
				return actionsRunRerunUnchanged(executionCtx, current, "run_not_finished")
			}
		}
		return tool.mapError(ctx, executionCtx, err)
	}
	current, err := tool.runs.Load(executionCtx, doer, input.Repository.Owner, input.Repository.Name, input.Run)
	if err != nil {
		current = target // the re-run committed; report what is known
	}
	return workToolResult(actionsRunRerunContent, false), actionsRunRerunOutput{
		SchemaVersion: "1", Status: "rerun", Run: projectActionsRun(executionCtx, current.Run),
	}, nil
}

func (tool *actionsRunRerunTool) mapError(parentCtx, executionCtx context.Context, err error) (*mcpsdk.CallToolResult, actionsRunRerunOutput, error) {
	if code := executionFailureCode(parentCtx, executionCtx); code != "" {
		return actionsRunRerunError(code, true)
	}
	switch {
	case errors.Is(err, errActionsRunUnavailable), errors.Is(err, util.ErrNotExist):
		return actionsRunRerunError("unavailable", false)
	case errors.Is(err, util.ErrInvalidArgument), errors.Is(err, util.ErrAlreadyExist):
		return actionsRunRerunError("conflict", false)
	default:
		return actionsRunRerunError("mutation_failed", false)
	}
}

func actionsRunRerunUnchanged(ctx context.Context, target *actionsRunTarget, reason string) (*mcpsdk.CallToolResult, actionsRunRerunOutput, error) { //nolint:unparam // matches the tool handler signature so handlers return it directly
	return workToolResult(actionsRunRerunContent, false), actionsRunRerunOutput{
		SchemaVersion: "1", Status: "unchanged", Reason: reason, Run: projectActionsRun(ctx, target.Run),
	}, nil
}

func projectActionsRun(ctx context.Context, run *actions_model.ActionRun) *actionsRunResult {
	return &actionsRunResult{ID: run.ID, Status: run.Status.String(), URL: run.HTMLURL(ctx)}
}

var actionsRunRerunMessages = map[string]string{
	"conflict": "run cannot be re-run in its current state",
}

func actionsRunRerunError(code string, retryable bool) (*mcpsdk.CallToolResult, actionsRunRerunOutput, error) {
	problem := issueMutationProblem(code, retryable)
	if message, ok := actionsRunRerunMessages[code]; ok {
		problem.Message = message
	}
	return workToolResult(actionsRunRerunContent, true), actionsRunRerunOutput{SchemaVersion: "1", Status: "error", Problem: problem}, nil
}
