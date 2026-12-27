// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2_provider

import (
	"strings"

	"gitea.dev/modules/setting"
)

// MCPCapability is an MCP-audience scope that permits one class of mutation.
// It caps a credential; native repository permissions still decide each call.
type MCPCapability string

const (
	MCPCapabilityWorkPlan     MCPCapability = "work:plan"
	MCPCapabilityIssueLabel   MCPCapability = "issue:label"
	MCPCapabilityIssueComment MCPCapability = "issue:comment"
	MCPCapabilityActionsRerun MCPCapability = "actions:rerun"
)

// MCPCapabilities lists every capability in canonical scope order.
var MCPCapabilities = []MCPCapability{
	MCPCapabilityWorkPlan,
	MCPCapabilityIssueLabel,
	MCPCapabilityIssueComment,
	MCPCapabilityActionsRerun,
}

// Enabled reports whether the operator enabled the tools this capability permits.
func (c MCPCapability) Enabled() bool {
	switch c {
	case MCPCapabilityWorkPlan:
		return setting.MCP.WorkMutationEnabled
	case MCPCapabilityIssueLabel, MCPCapabilityIssueComment:
		return setting.MCP.IssueCollaborationEnabled
	case MCPCapabilityActionsRerun:
		return setting.MCP.ActionsRerunEnabled
	default:
		return false
	}
}

// DescriptionLocaleKey names the consent text describing what this capability allows.
func (c MCPCapability) DescriptionLocaleKey() string {
	return "auth.mcp_capability." + strings.ReplaceAll(string(c), ":", "_") // locale keys cannot contain ':'
}
