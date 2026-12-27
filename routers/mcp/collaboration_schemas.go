// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"strconv"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	issueSearchToolName       = "issue.search"
	issueCommentListToolName  = "issue_comment.list"
	labelListToolName         = "label.list"
	issueLabelToolName        = "issue.label"
	issueCommentToolName      = "issue.comment"
	actionsRunRerunToolName   = "actions_run.rerun"
	defaultIssueSearchLimit   = 20
	maxIssueSearchLimit       = 50
	defaultCommentListLimit   = 20
	maxCommentListLimit       = 50
	defaultLabelListLimit     = 100
	maxLabelListLimit         = 100
	maxIssueSearchQueryLength = 256
	maxIssueSearchLabels      = 20
	maxLabelChangeNames       = 50
	maxCommentMarkdownBytes   = 65536
)

var collaborationInputDefinitions = `
  "repository":{"type":"object","additionalProperties":false,"required":["owner","name"],"properties":{"owner":{"type":"string","minLength":1,"maxLength":255},"name":{"type":"string","minLength":1,"maxLength":255}}},
  "number":{"type":"integer","minimum":1,"description":"issue or pull request number"},
  "labelName":{"type":"string","minLength":1,"maxLength":255},
  "cursor":{"type":"string","minLength":1,"maxLength":256,"description":"opaque cursor from a previous response"},
  "idempotencyKey":{"type":"string","pattern":"^[!-~]{16,128}$"}`

var collaborationResultDefinitions = `
  "problem":{"type":"object","additionalProperties":false,"required":["code","message","retryable"],"properties":{"code":{"type":"string"},"message":{"type":"string"},"retryable":{"type":"boolean"},"retryAfterMilliseconds":{"type":"integer","minimum":1}}},
  "issueSummary":{"type":"object","additionalProperties":false,"required":["number","kind","title","state","labels","author","updatedAt","url","commentCount"],"properties":{"number":{"type":"integer","minimum":1},"kind":{"enum":["issue","pull_request"]},"title":{"type":"string"},"state":{"enum":["open","closed"]},"labels":{"type":"array","items":{"type":"string"}},"author":{"type":"string"},"updatedAt":{"type":"string","format":"date-time"},"url":{"type":"string","format":"uri"},"commentCount":{"type":"integer","minimum":0}}},
  "comment":{"type":"object","additionalProperties":false,"required":["id","author","createdAt","updatedAt","markdown","markdownTruncated","url"],"properties":{"id":{"type":"integer","minimum":1},"author":{"type":"string"},"createdAt":{"type":"string","format":"date-time"},"updatedAt":{"type":"string","format":"date-time"},"markdown":{"type":"string","description":"untrusted repository content as raw Markdown"},"markdownTruncated":{"type":"boolean"},"url":{"type":"string","format":"uri"}}},
  "label":{"type":"object","additionalProperties":false,"required":["name","description","color","exclusive","archived"],"properties":{"name":{"type":"string"},"description":{"type":"string"},"color":{"type":"string"},"exclusive":{"type":"boolean","description":"an exclusive label replaces other labels in the same scope (the name part before the last '/')"},"archived":{"type":"boolean"}}}`

func collaborationReadOutputSchema(listField, itemDefinition string, maxItems int) string {
	return `{
  "$schema":"https://json-schema.org/draft/2020-12/schema","$defs":{` + collaborationResultDefinitions + `},
  "type":"object","additionalProperties":false,"required":["schemaVersion","status"],
  "properties":{"schemaVersion":{"const":"1"},"status":{"enum":["available","unavailable","error"]},"` + listField + `":{"type":"array","maxItems":` + strconv.Itoa(maxItems) + `,"items":{"$ref":"#/$defs/` + itemDefinition + `"}},"nextCursor":{"type":"string","minLength":1,"maxLength":256},"problem":{"$ref":"#/$defs/problem"}},
  "allOf":[
    {"if":{"properties":{"status":{"const":"available"}}},"then":{"required":["` + listField + `"],"not":{"required":["problem"]}}},
    {"if":{"properties":{"status":{"const":"unavailable"}}},"then":{"not":{"anyOf":[{"required":["` + listField + `"]},{"required":["nextCursor"]},{"required":["problem"]}]}}},
    {"if":{"properties":{"status":{"const":"error"}}},"then":{"required":["problem"],"not":{"anyOf":[{"required":["` + listField + `"]},{"required":["nextCursor"]}]}}}
  ]
}`
}

func collaborationPageSchema(defaultLimit, maxLimit int) string {
	return `{"type":"object","additionalProperties":false,"properties":{"cursor":{"$ref":"#/$defs/cursor"},"limit":{"type":"integer","minimum":1,"maximum":` + strconv.Itoa(maxLimit) + `,"default":` + strconv.Itoa(defaultLimit) + `}}}`
}

var issueSearchInputSchema = `{
  "$schema":"https://json-schema.org/draft/2020-12/schema","$defs":{` + collaborationInputDefinitions + `},
  "type":"object","additionalProperties":false,"required":["repository"],
  "properties":{"repository":{"$ref":"#/$defs/repository"},
    "query":{"type":"string","maxLength":` + strconv.Itoa(maxIssueSearchQueryLength) + `,"description":"keyword matched against titles, descriptions, and comments"},
    "state":{"enum":["open","closed","all"],"default":"open"},
    "kind":{"enum":["issue","pull_request","all"],"default":"all"},
    "labels":{"type":"array","maxItems":` + strconv.Itoa(maxIssueSearchLabels) + `,"uniqueItems":true,"items":{"$ref":"#/$defs/labelName"},"description":"label names that must all be present; a repository label shadows an organization label of the same name"},
    "page":` + collaborationPageSchema(defaultIssueSearchLimit, maxIssueSearchLimit) + `}
}`

var issueCommentListInputSchema = `{
  "$schema":"https://json-schema.org/draft/2020-12/schema","$defs":{` + collaborationInputDefinitions + `},
  "type":"object","additionalProperties":false,"required":["repository","number"],
  "properties":{"repository":{"$ref":"#/$defs/repository"},"number":{"$ref":"#/$defs/number"},"page":` + collaborationPageSchema(defaultCommentListLimit, maxCommentListLimit) + `}
}`

var labelListInputSchema = `{
  "$schema":"https://json-schema.org/draft/2020-12/schema","$defs":{` + collaborationInputDefinitions + `},
  "type":"object","additionalProperties":false,"required":["repository"],
  "properties":{"repository":{"$ref":"#/$defs/repository"},"page":` + collaborationPageSchema(defaultLabelListLimit, maxLabelListLimit) + `}
}`

var issueLabelInputSchema = `{
  "$schema":"https://json-schema.org/draft/2020-12/schema","$defs":{` + collaborationInputDefinitions + `,
    "labelNames":{"type":"array","maxItems":` + strconv.Itoa(maxLabelChangeNames) + `,"uniqueItems":true,"items":{"$ref":"#/$defs/labelName"}}},
  "type":"object","additionalProperties":false,"required":["repository","number","idempotencyKey"],
  "properties":{"repository":{"$ref":"#/$defs/repository"},"number":{"$ref":"#/$defs/number"},"idempotencyKey":{"$ref":"#/$defs/idempotencyKey"},
    "add":{"$ref":"#/$defs/labelNames","description":"label names to add; adding an exclusive label removes others in its scope"},
    "remove":{"$ref":"#/$defs/labelNames","description":"label names to remove"}},
  "anyOf":[{"required":["add"],"properties":{"add":{"minItems":1}}},{"required":["remove"],"properties":{"remove":{"minItems":1}}}]
}`

var issueCommentInputSchema = `{
  "$schema":"https://json-schema.org/draft/2020-12/schema","$defs":{` + collaborationInputDefinitions + `},
  "type":"object","additionalProperties":false,"required":["repository","number","markdown","idempotencyKey"],
  "properties":{"repository":{"$ref":"#/$defs/repository"},"number":{"$ref":"#/$defs/number"},"idempotencyKey":{"$ref":"#/$defs/idempotencyKey"},
    "markdown":{"type":"string","minLength":1,"maxLength":` + strconv.Itoa(maxCommentMarkdownBytes) + `,"pattern":"\\S","description":"comment body as Markdown"}}
}`

var issueMutationOutputSchema = `{
  "$schema":"https://json-schema.org/draft/2020-12/schema","$defs":{` + collaborationResultDefinitions + `},
  "type":"object","additionalProperties":false,"required":["schemaVersion","status"],
  "properties":{"schemaVersion":{"const":"1"},"status":{"enum":["applied","unchanged","rejected","error"]},"operation":` + workOperationSchema + `,
    "labels":{"type":"array","items":{"type":"string"},"description":"current label names on the issue or pull request"},
    "comment":{"type":"object","additionalProperties":false,"required":["id","url"],"properties":{"id":{"type":"integer","minimum":1},"url":{"type":"string","format":"uri"}}},
    "currentResultStatus":{"enum":["available","unavailable","projection_unavailable"]},"problem":{"$ref":"#/$defs/problem"}},
  "allOf":[
    {"if":{"properties":{"status":{"enum":["applied","unchanged"]}}},"then":{"required":["operation","currentResultStatus"],"not":{"required":["problem"]}}},
    {"if":{"properties":{"status":{"const":"rejected"}}},"then":{"required":["operation","problem"],"not":{"anyOf":[{"required":["labels"]},{"required":["comment"]}]}}},
    {"if":{"properties":{"status":{"const":"error"}}},"then":{"required":["problem"],"not":{"anyOf":[{"required":["operation"]},{"required":["labels"]},{"required":["comment"]},{"required":["currentResultStatus"]}]}}}
  ]
}`

var actionsRunRerunInputSchema = `{
  "$schema":"https://json-schema.org/draft/2020-12/schema","$defs":{` + collaborationInputDefinitions + `},
  "type":"object","additionalProperties":false,"required":["repository","run"],
  "properties":{"repository":{"$ref":"#/$defs/repository"},
    "run":{"type":"integer","minimum":1,"description":"Actions run ID: the number in the run's web URL /{owner}/{repository}/actions/runs/{run}, also used by the REST API; not the per-repository run number"},
    "scope":{"enum":["failed","all"],"default":"failed","description":"failed re-runs failed and cancelled jobs with their dependents; all re-runs every job"}}
}`

var actionsRunRerunOutputSchema = `{
  "$schema":"https://json-schema.org/draft/2020-12/schema","$defs":{` + collaborationResultDefinitions + `},
  "type":"object","additionalProperties":false,"required":["schemaVersion","status"],
  "properties":{"schemaVersion":{"const":"1"},"status":{"enum":["rerun","unchanged","error"]},
    "reason":{"enum":["run_not_finished","no_failed_jobs"]},
    "run":{"type":"object","additionalProperties":false,"required":["id","status","url"],"properties":{"id":{"type":"integer","minimum":1},"status":{"type":"string"},"url":{"type":"string","format":"uri"}}},
    "problem":{"$ref":"#/$defs/problem"}},
  "allOf":[
    {"if":{"properties":{"status":{"const":"rerun"}}},"then":{"required":["run"],"not":{"anyOf":[{"required":["reason"]},{"required":["problem"]}]}}},
    {"if":{"properties":{"status":{"const":"unchanged"}}},"then":{"required":["run","reason"],"not":{"required":["problem"]}}},
    {"if":{"properties":{"status":{"const":"error"}}},"then":{"required":["problem"],"not":{"anyOf":[{"required":["run"]},{"required":["reason"]}]}}}
  ]
}`

func declaredCollaborationToolContracts() map[string]*mcpsdk.Tool {
	closedWorld := false
	readOnly := &mcpsdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &closedWorld}
	return map[string]*mcpsdk.Tool{
		issueSearchToolName: {
			Name: issueSearchToolName, Description: "Search one repository's issues and pull requests by keyword, state, kind, and labels, most recently updated first.",
			InputSchema: mustWorkSchema(issueSearchInputSchema), OutputSchema: mustWorkSchema(collaborationReadOutputSchema("issues", "issueSummary", maxIssueSearchLimit)),
			Annotations: readOnly,
		},
		issueCommentListToolName: {
			Name: issueCommentListToolName, Description: "List one page of plain comments on an issue or pull request in creation order; timeline events and review comments are excluded.",
			InputSchema: mustWorkSchema(issueCommentListInputSchema), OutputSchema: mustWorkSchema(collaborationReadOutputSchema("comments", "comment", maxCommentListLimit)),
			Annotations: readOnly,
		},
		labelListToolName: {
			Name: labelListToolName, Description: "List the labels available to one repository: repository labels, then organization labels.",
			InputSchema: mustWorkSchema(labelListInputSchema), OutputSchema: mustWorkSchema(collaborationReadOutputSchema("labels", "label", maxLabelListLimit)),
			Annotations: readOnly,
		},
		issueLabelToolName: {
			Name: issueLabelToolName, Description: "Add and remove labels by name on one issue or pull request. A retry with the same idempotency key replays the recorded outcome.",
			InputSchema: mustWorkSchema(issueLabelInputSchema), OutputSchema: mustWorkSchema(issueMutationOutputSchema),
			Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: &closedWorld},
		},
		issueCommentToolName: {
			Name: issueCommentToolName, Description: "Post one Markdown comment on an issue or pull request. A retry with the same idempotency key returns the recorded comment instead of posting again.",
			InputSchema: mustWorkSchema(issueCommentInputSchema), OutputSchema: mustWorkSchema(issueMutationOutputSchema),
			Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: &closedWorld},
		},
		actionsRunRerunToolName: {
			Name: actionsRunRerunToolName, Description: "Re-run a finished Actions workflow run. A run that has not finished is left unchanged, so retrying while the re-run is active is a no-op; retrying after it finishes starts another attempt.",
			InputSchema: mustWorkSchema(actionsRunRerunInputSchema), OutputSchema: mustWorkSchema(actionsRunRerunOutputSchema),
			Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: &closedWorld},
		},
	}
}
