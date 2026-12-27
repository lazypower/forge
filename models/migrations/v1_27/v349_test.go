// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v1_27

import (
	"context"
	"testing"

	mcpwork_model "gitea.dev/models/mcpwork"
	"gitea.dev/models/migrations/migrationtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type freshReceiptWithoutProfile mcpwork_model.Receipt

func (*freshReceiptWithoutProfile) TableName() string { return "fresh_receipt_without_profile" }

func Test_DropMCPWorkReceiptProfile(t *testing.T) {
	x, cleanup := migrationtest.PrepareTestEnv(t, 0)
	defer cleanup()
	if x == nil || t.Failed() {
		return
	}
	require.NoError(t, AddMCPWorkReceiptSchema(x))
	require.NoError(t, AddMCPWorkClientAttribution(x))
	existing := attributedReceiptFixture()
	_, err := x.Insert(existing)
	require.NoError(t, err)

	require.NoError(t, DropMCPWorkReceiptProfile(x))
	require.NoError(t, DropMCPWorkReceiptProfile(x)) // idempotent once the column is gone
	require.NoError(t, x.Sync(new(freshReceiptWithoutProfile)))
	tables := migrationtest.LoadTableSchemasMap(t, x)
	assertMCPWorkTableMatchesFresh(t, tables, "mcp_work_receipt", "fresh_receipt_without_profile")
	assert.Nil(t, tables["mcp_work_receipt"].GetColumn("profile"))
	indexes, err := x.Dialect().GetIndexes(x.DB(), context.Background(), "mcp_work_receipt")
	require.NoError(t, err)
	assert.True(t, hasIndexWithColumns(indexes, []string{"principal_id", "audience_digest", "key_digest"}, true))
	for _, columns := range [][]string{{"operation_uuid"}, {"principal_id"}, {"application_id"}, {"grant_id"}, {"committed_unix"}, {"tombstoned_unix"}} {
		assert.True(t, hasIndexWithColumns(indexes, columns, false))
	}

	stored := new(mcpwork_model.Receipt)
	has, err := x.ID(existing.Receipt.ID).Get(stored)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, existing.Receipt.Scope, stored.Scope)
	assert.Equal(t, existing.RegisteredClientLabel, stored.RegisteredClientLabel)

	duplicate := *stored
	duplicate.ID = 0
	_, err = x.Insert(&duplicate)
	require.Error(t, err)
	duplicate.KeyDigest = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	duplicate.Scope = "read:repository work:plan"
	_, err = x.Insert(&duplicate)
	require.NoError(t, err)
}
