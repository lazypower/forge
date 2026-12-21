// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mcp

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"gitea.dev/modules/setting"
	"gitea.dev/services/oauth2_provider"
	pull_service "gitea.dev/services/pull"
	work_service "gitea.dev/services/work"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// NewEndpoint returns Forge's stateless MCP endpoint.
func NewEndpoint() http.Handler {
	executor := newToolExecutor(setting.MCP.MaxInFlightRequests, setting.MCP.ExecutionTimeout)
	server := newToolServer(newEndpointTools(executor))
	if setting.MCP.Authentication == setting.MCPAuthenticationProfileOAuth {
		return newOAuthAuthenticatedEndpoint(server, setting.MCP.MaxRequestBodyBytes, newOAuthVerifier())
	}
	return newAuthenticatedEndpoint(server, setting.MCP.MaxRequestBodyBytes, newPATVerifier())
}

// serverTools is the instance's tool set; a nil entry is not registered.
type serverTools struct {
	pullInspection  *pullRequestInspectionTool
	workInspection  *workInspectionTools
	workMutation    *workMutationTools
	issueReads      *issueCollaborationReadTools
	issueLabel      *issueMutationTools
	issueComment    *issueMutationTools
	actionsRunRerun *actionsRunRerunTool
}

// newEndpointTools selects tools by operator settings only. Discovery stays
// permission-neutral (ADR 0004): a caller's grant never changes the list, and
// mutation tools require OAuth because PAT credentials cannot carry a capability.
func newEndpointTools(executor *toolExecutor) serverTools {
	oauth := setting.MCP.Authentication == setting.MCPAuthenticationProfileOAuth
	workReader := newBoundWorkReadService(work_service.NewReadService())
	tools := serverTools{pullInspection: newPullRequestInspectionTool(executor, pull_service.InspectPullRequest, authenticatedUser)}
	if setting.MCP.WorkInspectionEnabled {
		tools.workInspection = newWorkInspectionTools(executor, workReader, authenticatedUser, setting.Work.MaxOutputBytes)
	}
	if oauth && oauth2_provider.MCPCapabilityWorkPlan.Enabled() {
		tools.workMutation = newWorkMutationTools(executor, newProductionWorkMutationService(), workReader, authenticatedUser, setting.Work.MaxOutputBytes)
	}
	if setting.MCP.IssueCollaborationEnabled {
		tools.issueReads = newIssueCollaborationReadTools(executor, nativeIssueCollaborationReader{}, authenticatedUser, setting.Work.MaxOutputBytes)
	}
	labelEnabled, commentEnabled := oauth2_provider.MCPCapabilityIssueLabel.Enabled(), oauth2_provider.MCPCapabilityIssueComment.Enabled()
	if oauth && (labelEnabled || commentEnabled) {
		issueMutations := newIssueMutationTools(executor, newProductionIssueMutationService(), authenticatedUser, setting.Work.MaxOutputBytes)
		if labelEnabled {
			tools.issueLabel = issueMutations
		}
		if commentEnabled {
			tools.issueComment = issueMutations
		}
	}
	if oauth && oauth2_provider.MCPCapabilityActionsRerun.Enabled() {
		tools.actionsRunRerun = newActionsRunRerunTool(executor, nativeActionsRunService{}, authenticatedUser)
	}
	return tools
}

func newToolServer(tools serverTools) *mcpsdk.Server {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{
		Name:    "forge",
		Version: setting.AppVer,
	}, &mcpsdk.ServerOptions{
		Capabilities: &mcpsdk.ServerCapabilities{},
	})
	registerPullRequestInspectionTool(server, tools.pullInspection)
	if tools.workInspection != nil {
		registerWorkInspectionTools(server, tools.workInspection)
	}
	if tools.workMutation != nil {
		registerWorkMutationTools(server, tools.workMutation)
	}
	if tools.issueReads != nil {
		registerIssueCollaborationReadTools(server, tools.issueReads)
	}
	if tools.issueLabel != nil {
		registerIssueLabelTool(server, tools.issueLabel)
	}
	if tools.issueComment != nil {
		registerIssueCommentTool(server, tools.issueComment)
	}
	if tools.actionsRunRerun != nil {
		registerActionsRunRerunTool(server, tools.actionsRunRerun)
	}
	return server
}

func newAuthenticatedEndpoint(server *mcpsdk.Server, maxRequestBodyBytes int64, verifier mcpauth.TokenVerifier) http.Handler {
	streamable := newStreamableEndpoint(server, maxRequestBodyBytes)
	authenticated := mcpauth.RequireBearerToken(verifier, &mcpauth.RequireBearerTokenOptions{
		Scopes:                 []string{string(readRepositoryScope)},
		AllowMissingExpiration: true,
	})(streamable)
	return http.NewCrossOriginProtection().Handler(requireBearerHeader(authenticated))
}

func newOAuthAuthenticatedEndpoint(server *mcpsdk.Server, maxRequestBodyBytes int64, verifier mcpauth.TokenVerifier) http.Handler {
	streamable := newStreamableEndpoint(server, maxRequestBodyBytes)
	authenticated := mcpauth.RequireBearerToken(verifier, &mcpauth.RequireBearerTokenOptions{
		Scopes:              []string{string(readRepositoryScope)},
		ResourceMetadataURL: setting.MCPProtectedResourceMetadataURL(),
	})(streamable)
	return http.NewCrossOriginProtection().Handler(requireOAuthBearerHeader(augmentOAuthChallenges(authenticated)))
}

// ProtectedResourceMetadata returns the SDK-owned RFC 9728 metadata handler.
func ProtectedResourceMetadata() http.Handler {
	return mcpauth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               setting.MCPResource(),
		AuthorizationServers:   []string{oauth2_provider.TokenIssuer()},
		ScopesSupported:        oauth2_provider.MCPScopesSupported(),
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "Forge MCP",
	})
}

func newStreamableEndpoint(server *mcpsdk.Server, maxRequestBodyBytes int64) http.Handler {
	streamable := mcpsdk.NewStreamableHTTPHandler(
		func(*http.Request) *mcpsdk.Server { return server },
		&mcpsdk.StreamableHTTPOptions{
			Stateless:                    true,
			MaxRequestBodyBytes:          maxRequestBodyBytes,
			PropagateRequestCancellation: true,
		},
	)
	return streamable
}

type queryCredentialContextKey struct{}

// QueryCredentialBoundary removes MCP query credentials before request metadata is captured.
func QueryCredentialBoundary(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if isMCPRoutePath(req.URL.Path) && removeMCPQueryCredentials(req) {
			req = req.WithContext(context.WithValue(req.Context(), queryCredentialContextKey{}, true))
		}
		next.ServeHTTP(w, req)
	})
}

func isMCPRoutePath(path string) bool {
	return path == setting.MCPRoutePath || setting.AppSubURL != "" && path == setting.AppSubURL+setting.MCPRoutePath
}

func queryCredentialWasRemoved(ctx context.Context) bool {
	removed, _ := ctx.Value(queryCredentialContextKey{}).(bool)
	return removed
}

func removeMCPQueryCredentials(req *http.Request) bool {
	if req.URL.RawQuery == "" {
		return false
	}
	parts := strings.Split(req.URL.RawQuery, "&")
	retained := make([]string, 0, len(parts))
	removed := false
	for _, part := range parts {
		key, _, _ := strings.Cut(part, "=")
		decoded, err := url.QueryUnescape(key)
		if err == nil && (decoded == "token" || decoded == "access_token") {
			removed = true
			continue
		}
		retained = append(retained, part)
	}
	if !removed {
		return false
	}
	req.URL.RawQuery = strings.Join(retained, "&")
	req.URL.ForceQuery = false
	requestPath, _, hasQuery := strings.Cut(req.RequestURI, "?")
	if !hasQuery {
		requestPath = req.URL.EscapedPath()
	}
	req.RequestURI = requestPath
	if req.URL.RawQuery != "" {
		req.RequestURI += "?" + req.URL.RawQuery
	}
	return true
}
