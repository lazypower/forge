// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package oauth2_provider

import (
	"strings"
	"testing"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/modules/setting"
	test_module "gitea.dev/modules/test"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testMCPApplication() *auth_model.OAuth2Application {
	return &auth_model.OAuth2Application{
		ID:                   9,
		ClientID:             "mcp_test_public_client",
		RedirectURIs:         []string{"http://127.0.0.1", "http://127.0.0.1/callback", "http://127.0.0.1/callback/kiPXe-El69xe"},
		MCPRegistrationState: auth_model.MCPRegistrationStateFinalized,
		MCPRedirectClass:     auth_model.MCPRedirectClassLoopback,
		MCPBoundUserID:       42,
	}
}

func TestValidateMCPAuthorizationRequest(t *testing.T) {
	defer test_module.MockVariableValue(&setting.AppURL, "https://forge.example/")()
	defer test_module.MockVariableValue(&setting.MCP.Enabled, true)()
	defer test_module.MockVariableValue(&setting.MCP.Authentication, setting.MCPAuthenticationProfileOAuth)()
	defer test_module.MockVariableValue(&setting.MCP.WorkMutationEnabled, false)()
	app := testMCPApplication()
	resource := setting.MCPResource()

	require.NoError(t, ValidateMCPAuthorizationRequest(app, resource, "read:repository", "S256", "challenge", "http://127.0.0.1:49152"))
	require.NoError(t, ValidateMCPAuthorizationRequest(app, resource, "read:repository", "S256", "challenge", "http://127.0.0.1:49152/callback"))
	require.NoError(t, ValidateMCPAuthorizationRequest(app, resource, "read:repository", "S256", "challenge", "http://127.0.0.1:49152/callback/kiPXe-El69xe"))

	tests := []struct {
		name, resource, scope, method, challenge, redirect string
		mutate                                             func(*auth_model.OAuth2Application)
	}{
		{name: "missing resource", scope: "read:repository", method: "S256", challenge: "challenge", redirect: "http://127.0.0.1:49152"},
		{name: "wrong resource", resource: "https://forge.example/other", scope: "read:repository", method: "S256", challenge: "challenge", redirect: "http://127.0.0.1:49152"},
		{name: "empty scope", resource: resource, method: "S256", challenge: "challenge", redirect: "http://127.0.0.1:49152"},
		{name: "unknown scope", resource: resource, scope: "read:mcp", method: "S256", challenge: "challenge", redirect: "http://127.0.0.1:49152"},
		{name: "extra scope", resource: resource, scope: "read:repository read:user", method: "S256", challenge: "challenge", redirect: "http://127.0.0.1:49152"},
		{name: "duplicate scope", resource: resource, scope: "read:repository read:repository", method: "S256", challenge: "challenge", redirect: "http://127.0.0.1:49152"},
		{name: "plain PKCE", resource: resource, scope: "read:repository", method: "plain", challenge: "challenge", redirect: "http://127.0.0.1:49152"},
		{name: "missing challenge", resource: resource, scope: "read:repository", method: "S256", redirect: "http://127.0.0.1:49152"},
		{name: "unregistered callback path", resource: resource, scope: "read:repository", method: "S256", challenge: "challenge", redirect: "http://127.0.0.1:49152/other"},
		{name: "wrong callback ID", resource: resource, scope: "read:repository", method: "S256", challenge: "challenge", redirect: "http://127.0.0.1:49152/callback/not-this-forge"},
		{name: "non-loopback HTTP", resource: resource, scope: "read:repository", method: "S256", challenge: "challenge", redirect: "http://192.0.2.1"},
		{name: "confidential client", resource: resource, scope: "read:repository", method: "S256", challenge: "challenge", redirect: "http://127.0.0.1:49152", mutate: func(app *auth_model.OAuth2Application) { app.ConfidentialClient = true }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := *app
			if test.mutate != nil {
				test.mutate(&candidate)
			}
			assert.ErrorIs(t, ValidateMCPAuthorizationRequest(&candidate, test.resource, test.scope, test.method, test.challenge, test.redirect), ErrInvalidMCPGrantRequest)
		})
	}

	setting.MCP.Authentication = setting.MCPAuthenticationProfilePAT
	assert.ErrorIs(t, ValidateMCPAuthorizationRequest(app, resource, "read:repository", "S256", "challenge", "http://127.0.0.1:49152"), ErrInvalidMCPGrantRequest)
}

func mockMCPOAuth(t *testing.T) {
	t.Helper()
	t.Cleanup(test_module.MockVariableValue(&setting.AppURL, "https://forge.example/"))
	t.Cleanup(test_module.MockVariableValue(&setting.OAuth2.JWTClaimIssuer, "https://forge.example"))
	t.Cleanup(test_module.MockVariableValue(&setting.MCP.Enabled, true))
	t.Cleanup(test_module.MockVariableValue(&setting.MCP.Authentication, setting.MCPAuthenticationProfileOAuth))
	t.Cleanup(test_module.MockVariableValue(&setting.MCP.WorkMutationEnabled, true))
	t.Cleanup(test_module.MockVariableValue(&setting.MCP.IssueCollaborationEnabled, true))
	t.Cleanup(test_module.MockVariableValue(&setting.MCP.ActionsRerunEnabled, true))
}

func TestParseMCPGrantScopeCanonicalizesSubsets(t *testing.T) {
	for scope, want := range map[string]MCPGrantScope{
		"read:repository": {Canonical: "read:repository"},
		"work:plan read:repository": {
			Canonical: "read:repository work:plan", Capabilities: []MCPCapability{MCPCapabilityWorkPlan},
		},
		"issue:comment read:repository issue:label": {
			Canonical:    "read:repository issue:label issue:comment",
			Capabilities: []MCPCapability{MCPCapabilityIssueLabel, MCPCapabilityIssueComment},
		},
		"actions:rerun issue:comment issue:label work:plan read:repository": {
			Canonical:    "read:repository work:plan issue:label issue:comment actions:rerun",
			Capabilities: MCPCapabilities,
		},
	} {
		t.Run(scope, func(t *testing.T) {
			got, err := ParseMCPGrantScope(scope)
			require.NoError(t, err)
			assert.Equal(t, want, got)
			assert.Equal(t, strings.Split(want.Canonical, " "), got.Members())
		})
	}

	for _, scope := range []string{
		"",
		"work:plan",
		"read:repository write:issue write:repository",
		"read:repository write:issue",
		"read:repository read:repository",
		"read:repository work:plan work:plan",
		"read:repository work:write",
		"read:repository read:user",
		"read:repository,work:plan",
		" read:repository work:plan",
		"read:repository work:plan ",
		"read:repository  work:plan",
		"read:repository\twork:plan",
	} {
		t.Run("reject "+scope, func(t *testing.T) {
			_, err := ParseMCPGrantScope(scope)
			assert.ErrorIs(t, err, ErrInvalidMCPGrantRequest)
		})
	}
}

func TestCanonicalMCPAuthorizationScope(t *testing.T) {
	mockMCPOAuth(t)
	app := testMCPApplication()

	canonical, err := CanonicalMCPAuthorizationScope(app, "issue:label actions:rerun read:repository")
	require.NoError(t, err)
	assert.Equal(t, "read:repository issue:label actions:rerun", canonical)
	require.NoError(t, ValidateMCPAuthorizationRequest(app, setting.MCPResource(), canonical, "S256", "challenge", "http://127.0.0.1:49152"))

	for _, scope := range []string{"", "issue:label", "read:repository write:issue write:repository", "read:repository issue:label issue:label"} {
		_, err := CanonicalMCPAuthorizationScope(app, scope)
		assert.ErrorIs(t, err, ErrInvalidMCPGrantRequest, scope)
	}
}

func TestValidateMCPCapabilityExchangeAndRefresh(t *testing.T) {
	mockMCPOAuth(t)
	app := testMCPApplication()
	grant := &auth_model.OAuth2Grant{ApplicationID: app.ID, UserID: 42, Scope: "read:repository work:plan issue:comment"}
	resource := setting.MCPResource()
	token := &Token{Kind: KindRefreshToken, Counter: 2, RegisteredClaims: jwt.RegisteredClaims{
		Issuer: TokenIssuer(), Subject: "42", Audience: jwt.ClaimStrings{resource},
	}}

	require.NoError(t, ValidateMCPAuthorizationCodeExchange(app, grant, resource, resource))
	got, err := ValidateMCPRefresh(app, grant, token, resource)
	require.NoError(t, err)
	assert.Equal(t, resource, got)
	grantScope, err := MCPGrantScopeForAccessToken(app, grant)
	require.NoError(t, err)
	assert.Equal(t, []MCPCapability{MCPCapabilityWorkPlan, MCPCapabilityIssueComment}, grantScope.Capabilities)

	readApp := testMCPApplication()
	readApp.ID = app.ID + 1
	assert.ErrorIs(t, ValidateMCPAuthorizationCodeExchange(readApp, grant, resource, resource), ErrInvalidMCPGrantRequest)
	_, err = ValidateMCPRefresh(readApp, grant, token, resource)
	assert.ErrorIs(t, err, ErrInvalidMCPGrantRequest)

	for _, scope := range []string{
		"read:repository write:issue write:repository", // the retired Work Planning profile has no alias
		"work:plan issue:comment",
		"read:repository work:plan work:plan",
		"read:repository work:plan read:user",
	} {
		grant.Scope = scope
		assert.ErrorIs(t, ValidateMCPAuthorizationCodeExchange(app, grant, resource, resource), ErrInvalidMCPGrantRequest, scope)
		_, err = ValidateMCPRefresh(app, grant, token, resource)
		assert.ErrorIs(t, err, ErrInvalidMCPGrantRequest, scope)
		_, err = MCPGrantScopeForAccessToken(app, grant)
		assert.ErrorIs(t, err, ErrInvalidMCPGrantRequest, scope)
	}
}

func TestMCPCapabilityRequiresEnablement(t *testing.T) {
	mockMCPOAuth(t)
	app := testMCPApplication()
	resource := setting.MCPResource()
	token := &Token{Kind: KindRefreshToken, Counter: 1, RegisteredClaims: jwt.RegisteredClaims{
		Issuer: TokenIssuer(), Subject: "42", Audience: jwt.ClaimStrings{resource},
	}}

	for _, test := range []struct {
		flag  *bool
		scope string
	}{
		{flag: &setting.MCP.WorkMutationEnabled, scope: "read:repository work:plan"},
		{flag: &setting.MCP.IssueCollaborationEnabled, scope: "read:repository issue:label"},
		{flag: &setting.MCP.IssueCollaborationEnabled, scope: "read:repository issue:comment"},
		{flag: &setting.MCP.ActionsRerunEnabled, scope: "read:repository actions:rerun"},
	} {
		t.Run(test.scope, func(t *testing.T) {
			defer test_module.MockVariableValue(test.flag, false)()
			grant := &auth_model.OAuth2Grant{ApplicationID: app.ID, UserID: 42, Scope: test.scope}
			_, err := CanonicalMCPAuthorizationScope(app, test.scope)
			assert.ErrorIs(t, err, ErrInvalidMCPGrantRequest)
			assert.ErrorIs(t, ValidateMCPAuthorizationRequest(app, resource, test.scope, "S256", "challenge", "http://127.0.0.1:49152"), ErrInvalidMCPGrantRequest)
			// An established grant narrows to its enabled members instead of losing read access.
			assert.NoError(t, ValidateMCPAuthorizationCodeExchange(app, grant, resource, resource))
			_, err = ValidateMCPRefresh(app, grant, token, resource)
			assert.NoError(t, err)
			established, err := MCPGrantScopeForAccessToken(app, grant)
			require.NoError(t, err)
			assert.Equal(t, test.scope, established.Canonical)
			assert.Equal(t, []string{"read:repository"}, established.EnabledMembers())
			assert.NotContains(t, MCPScopesSupported(), strings.Fields(test.scope)[1])

			grantScope, err := ParseMCPGrantScope(test.scope) // consent facts survive disablement
			require.NoError(t, err)
			assert.False(t, grantScope.Enabled())
		})
	}
}

func TestMCPScopesSupported(t *testing.T) {
	mockMCPOAuth(t)
	assert.Equal(t, []string{"read:repository", "work:plan", "issue:label", "issue:comment", "actions:rerun"}, MCPScopesSupported())
	setting.MCP.WorkMutationEnabled = false
	setting.MCP.ActionsRerunEnabled = false
	assert.Equal(t, []string{"read:repository", "issue:label", "issue:comment"}, MCPScopesSupported())
	setting.MCP.IssueCollaborationEnabled = false
	assert.Equal(t, []string{"read:repository"}, MCPScopesSupported())
}

func TestMCPGrantRejectsResourceForOtherClients(t *testing.T) {
	defer test_module.MockVariableValue(&setting.AppURL, "https://forge.example/")()
	defer test_module.MockVariableValue(&setting.MCP.Enabled, true)()
	defer test_module.MockVariableValue(&setting.MCP.Authentication, setting.MCPAuthenticationProfileOAuth)()
	defer test_module.MockVariableValue(&setting.MCP.WorkMutationEnabled, false)()
	app := &auth_model.OAuth2Application{ClientID: "other"}
	require.NoError(t, ValidateMCPAuthorizationRequest(app, "", "", "", "", "https://client.example/callback"))
	assert.ErrorIs(t, ValidateMCPAuthorizationRequest(app, setting.MCPResource(), "read:repository", "S256", "challenge", "https://client.example/callback"), ErrInvalidMCPGrantRequest)
}

func TestValidateMCPAuthorizationCodeExchange(t *testing.T) {
	defer test_module.MockVariableValue(&setting.AppURL, "https://forge.example/")()
	defer test_module.MockVariableValue(&setting.MCP.Enabled, true)()
	defer test_module.MockVariableValue(&setting.MCP.Authentication, setting.MCPAuthenticationProfileOAuth)()
	app := testMCPApplication()
	grant := &auth_model.OAuth2Grant{ApplicationID: app.ID, UserID: 42, Scope: "read:repository"}
	resource := setting.MCPResource()
	require.NoError(t, ValidateMCPAuthorizationCodeExchange(app, grant, resource, resource))
	assert.ErrorIs(t, ValidateMCPAuthorizationCodeExchange(app, grant, "", resource), ErrInvalidMCPGrantRequest)
	assert.ErrorIs(t, ValidateMCPAuthorizationCodeExchange(app, grant, resource, ""), ErrInvalidMCPGrantRequest)
	grant.Scope = ""
	assert.ErrorIs(t, ValidateMCPAuthorizationCodeExchange(app, grant, resource, resource), ErrInvalidMCPGrantRequest)
}

func TestValidateMCPRefresh(t *testing.T) {
	defer test_module.MockVariableValue(&setting.AppURL, "https://forge.example/")()
	defer test_module.MockVariableValue(&setting.MCP.Enabled, true)()
	defer test_module.MockVariableValue(&setting.OAuth2.JWTClaimIssuer, "https://forge.example")()
	defer test_module.MockVariableValue(&setting.MCP.Authentication, setting.MCPAuthenticationProfileOAuth)()
	app := testMCPApplication()
	grant := &auth_model.OAuth2Grant{ApplicationID: app.ID, UserID: 42, Scope: "read:repository"}
	resource := setting.MCPResource()
	token := &Token{
		Kind:    KindRefreshToken,
		Counter: 2,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:   TokenIssuer(),
			Subject:  "42",
			Audience: jwt.ClaimStrings{resource},
		},
	}

	got, err := ValidateMCPRefresh(app, grant, token, "")
	require.NoError(t, err)
	assert.Equal(t, resource, got)
	got, err = ValidateMCPRefresh(app, grant, token, resource)
	require.NoError(t, err)
	assert.Equal(t, resource, got)
	_, err = ValidateMCPRefresh(app, grant, token, "https://forge.example/other")
	assert.ErrorIs(t, err, ErrInvalidMCPGrantRequest)

	token.Audience = nil
	_, err = ValidateMCPRefresh(app, grant, token, "")
	assert.ErrorIs(t, err, ErrInvalidMCPGrantRequest)
}
