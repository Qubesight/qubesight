// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"regexp"
	"strings"

	"github.com/qubesight/control-plane/internal/chddl"
)

var replicatedEngineRE = regexp.MustCompile(`ENGINE = Replicated(\w*MergeTree)\('[^']*', '[^']*'(?:, )?`)

var tableIdentRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,190}$`)

// restorableTableDDL makes the table definition in the backup executable in this installation: replication is removed, the table is created in this installation's
// database with its name in the backup. The definition is split into words and checked as a whole (see chddl); a definition that is not accepted returns an error,
// the table is not created.
func restorableTableDDL(t chStreamTable) (string, error) {
	if !tableIdentRE.MatchString(t.Table) {
		return "", errors.New("geçersiz tablo adı")
	}
	ddl := replicatedEngineRE.ReplaceAllString(strings.TrimSpace(t.DDL), "ENGINE = $1(")
	open, err := chddl.Check(ddl, chddl.Options{})
	if err != nil {
		return "", err
	}
	// The definition in the backup carries the source database's name: the table is created in this installation's database with its name in the backup. Every word of the rest of the text
	// was checked above.
	return "CREATE TABLE IF NOT EXISTS " + chIdent(t.Table) + " " + ddl[open:], nil
}
