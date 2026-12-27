// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v1_27

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/models/migrations/base"
)

type mcpWorkReceiptWithoutProfile struct {
	Receipt                     mcpWorkReceipt `xorm:"extends"`
	RegisteredClientLabel       string         `xorm:"VARCHAR(128) NOT NULL"`
	RegisteredInstallationLabel string         `xorm:"VARCHAR(128) NOT NULL"`
	Harness                     string         `xorm:"VARCHAR(128) NOT NULL"`
	HarnessVersion              string         `xorm:"VARCHAR(64) NOT NULL"`
	Model                       string         `xorm:"VARCHAR(128) NOT NULL"`
	AttributionSource           string         `xorm:"VARCHAR(32) NOT NULL"`
}

func (*mcpWorkReceiptWithoutProfile) TableName() string { return "mcp_work_receipt" }

// DropMCPWorkReceiptProfile removes the consent-profile name; the receipt scope is the authority record.
func DropMCPWorkReceiptProfile(x db.EngineMigration) error {
	exist, err := x.Dialect().IsColumnExist(x.DB(), context.Background(), "mcp_work_receipt", "profile")
	if err != nil || !exist {
		return err
	}
	sess := x.NewSession()
	defer sess.Close()
	if err := sess.Begin(); err != nil {
		return err
	}
	// One transaction, so an interrupted SQLite table rebuild rolls back instead of leaving its temporary table.
	if err := base.DropTableColumns(sess, "mcp_work_receipt", "profile"); err != nil {
		return err
	}
	if err := sess.Commit(); err != nil {
		return err
	}
	// DropTableColumns rebuilds the table on SQLite, which drops all existing indexes.
	return x.Sync(new(mcpWorkReceiptWithoutProfile))
}
