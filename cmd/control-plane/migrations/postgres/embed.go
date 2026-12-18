// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package postgresmigrations

import "embed"

// MigrationFS embeds all PostgreSQL migration SQL files.
//
//go:embed *.sql
var MigrationFS embed.FS
