// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2_provider

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/modules/setting"
)

// mcpReadBaselineScope is required in every MCP grant; capabilities only add to it.
const mcpReadBaselineScope = string(auth_model.AccessTokenScopeReadRepository)

var ErrInvalidMCPGrantRequest = errors.New("invalid MCP OAuth grant request")

// MCPGrantScope is a parsed MCP grant scope: the read baseline plus zero or more capabilities.
// Canonical is the authority record; Capabilities is derived from it.
type MCPGrantScope struct {
	Canonical    string
	Capabilities []MCPCapability
}

// Members returns the individual scope members in canonical order.
func (s MCPGrantScope) Members() []string {
	members := make([]string, 0, len(s.Capabilities)+1)
	members = append(members, mcpReadBaselineScope)
	for _, capability := range s.Capabilities {
		members = append(members, string(capability))
	}
	return members
}

// Enabled reports whether every requested capability is currently enabled.
func (s MCPGrantScope) Enabled() bool {
	for _, capability := range s.Capabilities {
		if !capability.Enabled() {
			return false
		}
	}
	return true
}

// EnabledMembers returns the members an existing grant may exercise now.
// Disabling a capability narrows established grants instead of revoking their read access.
func (s MCPGrantScope) EnabledMembers() []string {
	members := []string{mcpReadBaselineScope}
	for _, capability := range s.Capabilities {
		if capability.Enabled() {
			members = append(members, string(capability))
		}
	}
	return members
}

// ParseMCPGrantScope canonicalizes an MCP grant scope even when MCP or a capability is disabled.
// It derives consent facts only; callers that authorize use must also check Enabled.
func ParseMCPGrantScope(scope string) (MCPGrantScope, error) {
	members := strings.Split(scope, " ")
	if scope == "" || slices.Contains(members, "") {
		return MCPGrantScope{}, ErrInvalidMCPGrantRequest
	}
	seen := make(map[string]struct{}, len(members))
	for _, member := range members {
		if _, duplicate := seen[member]; duplicate {
			return MCPGrantScope{}, ErrInvalidMCPGrantRequest
		}
		if member != mcpReadBaselineScope && !slices.Contains(MCPCapabilities, MCPCapability(member)) {
			return MCPGrantScope{}, ErrInvalidMCPGrantRequest
		}
		seen[member] = struct{}{}
	}
	if _, ok := seen[mcpReadBaselineScope]; !ok {
		return MCPGrantScope{}, ErrInvalidMCPGrantRequest
	}
	var grantScope MCPGrantScope
	for _, capability := range MCPCapabilities {
		if _, ok := seen[string(capability)]; ok {
			grantScope.Capabilities = append(grantScope.Capabilities, capability)
		}
	}
	grantScope.Canonical = strings.Join(grantScope.Members(), " ")
	return grantScope, nil
}

// MCPGrantScopeForAccessToken validates a finalized registration and its grant-owned scope.
func MCPGrantScopeForAccessToken(app *auth_model.OAuth2Application, grant *auth_model.OAuth2Grant) (MCPGrantScope, error) {
	if app == nil || grant == nil || grant.ApplicationID != app.ID ||
		app.MCPRegistrationState != auth_model.MCPRegistrationStateFinalized ||
		app.MCPBoundUserID != grant.UserID {
		return MCPGrantScope{}, ErrInvalidMCPGrantRequest
	}
	if !mcpRegistrationUsable(app) {
		return MCPGrantScope{}, ErrInvalidMCPGrantRequest
	}
	return ParseMCPGrantScope(grant.Scope) // an established grant survives a later-disabled capability; see EnabledMembers
}

// CanonicalMCPAuthorizationScope canonicalizes one MCP grant scope.
// Non-MCP applications retain their existing scope behavior.
func CanonicalMCPAuthorizationScope(app *auth_model.OAuth2Application, scope string) (string, error) {
	if app == nil || !app.IsMCPClientRegistration() {
		return scope, nil
	}
	grantScope, err := mcpGrantScopeForRegistration(app, scope)
	if err != nil {
		return "", err
	}
	return grantScope.Canonical, nil
}

// ValidateMCPAuthorizationRequest protects the constrained client and resource boundary.
func ValidateMCPAuthorizationRequest(app *auth_model.OAuth2Application, resource, scope, codeChallengeMethod, codeChallenge, redirectURI string) error {
	if app == nil || !app.IsMCPClientRegistration() {
		if resource != "" {
			return ErrInvalidMCPGrantRequest
		}
		return nil
	}
	_, err := mcpGrantScopeForRegistration(app, scope)
	if err != nil || resource != setting.MCPResource() || codeChallengeMethod != "S256" || codeChallenge == "" {
		return ErrInvalidMCPGrantRequest
	}
	if !app.ContainsMCPRedirectURI(redirectURI) {
		return ErrInvalidMCPGrantRequest
	}
	return nil
}

// ValidateMCPAuthorizationCodeExchange validates the immutable code resource at token exchange.
func ValidateMCPAuthorizationCodeExchange(app *auth_model.OAuth2Application, grant *auth_model.OAuth2Grant, requestedResource, codeResource string) error {
	if app == nil || !app.IsMCPClientRegistration() {
		if requestedResource != "" || codeResource != "" {
			return ErrInvalidMCPGrantRequest
		}
		return nil
	}
	if _, err := MCPGrantScopeForAccessToken(app, grant); err != nil {
		return err
	}
	if requestedResource != setting.MCPResource() || codeResource != setting.MCPResource() {
		return ErrInvalidMCPGrantRequest
	}
	return nil
}

// ValidateMCPRefresh validates the signed refresh audience and an optional resource assertion.
func ValidateMCPRefresh(app *auth_model.OAuth2Application, grant *auth_model.OAuth2Grant, token *Token, requestedResource string) (string, error) {
	if app == nil || !app.IsMCPClientRegistration() {
		if requestedResource != "" || len(token.Audience) != 0 {
			return "", ErrInvalidMCPGrantRequest
		}
		return "", nil
	}
	if _, err := MCPGrantScopeForAccessToken(app, grant); err != nil {
		return "", err
	}
	resource := setting.MCPResource()
	if token.Kind != KindRefreshToken || token.Issuer != TokenIssuer() || token.Subject != strconv.FormatInt(grant.UserID, 10) || len(token.Audience) != 1 || token.Audience[0] != resource || token.Counter == 0 {
		return "", ErrInvalidMCPGrantRequest
	}
	if requestedResource != "" && requestedResource != resource {
		return "", ErrInvalidMCPGrantRequest
	}
	return resource, nil
}

// MCPScopesSupported returns the exact individual scopes enabled for the MCP resource.
func MCPScopesSupported() []string {
	scopes := []string{mcpReadBaselineScope}
	for _, capability := range MCPCapabilities {
		if capability.Enabled() {
			scopes = append(scopes, string(capability))
		}
	}
	return scopes
}

func mcpRegistrationUsable(app *auth_model.OAuth2Application) bool {
	return app != nil && app.IsMCPClientRegistration() && setting.MCP.Enabled &&
		setting.MCP.Authentication == setting.MCPAuthenticationProfileOAuth && !app.ConfidentialClient &&
		len(app.RedirectURIs) > 0 &&
		(app.MCPRedirectClass == auth_model.MCPRedirectClassHTTPS || app.MCPRedirectClass == auth_model.MCPRedirectClassLoopback)
}

// mcpGrantScopeForRegistration validates a new authorization, which may only request enabled capabilities.
func mcpGrantScopeForRegistration(app *auth_model.OAuth2Application, scope string) (MCPGrantScope, error) {
	if !mcpRegistrationUsable(app) {
		return MCPGrantScope{}, ErrInvalidMCPGrantRequest
	}
	grantScope, err := ParseMCPGrantScope(scope)
	if err != nil || !grantScope.Enabled() {
		return MCPGrantScope{}, ErrInvalidMCPGrantRequest
	}
	return grantScope, nil
}
