// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package recovery

import (
	"fmt"

	"github.com/qubesight/control-plane/internal/backup"
)

// The backup's schema and this binary. The settings backup's manifest carries the PostgreSQL schema (applied migrations) at backup time. If the backup was taken with a schema newer than
// this binary knows (the backup is on 2.0.5, the installation package is 2.0.4) the old binary does not recognize the new tables/columns:
// unknown tables are silently skipped, the values of the new columns are lost, the source version on the first cluster node stays behind and automatic
// update stops. So the restore is rejected up front and it says which installation package is needed.

// SchemaGuard is the restore's schema check. If Known is 0 no check is made.
type SchemaGuard struct {
	Known         int    // the newest migration this binary knows (metadata.LatestMigration)
	SourceVersion string // if there is no version in the manifest, the source version in the backup's key definition
}

// SchemaTooNewError: the backup's schema is newer than this binary knows.
type SchemaTooNewError struct {
	Backup  int    // the backup's newest migration
	Known   int    // the newest migration this binary knows
	Version string // the version that took the backup (empty if unknown)
}

func (e *SchemaTooNewError) Error() string {
	need := "yedeği alan sürümün (ya da daha yeni bir sürümün)"
	if e.Version != "" {
		need = "en az " + e.Version + " sürümünün"
	}
	return fmt.Sprintf("yedek bu kurulum paketinden daha yeni bir sürümle alınmış (yedeğin şema sürümü %d, bu paketin bildiği en yeni şema %d): %s kurulum paketi gerekir",
		e.Backup, e.Known, need)
}

// RequiredVersion is the version of the installation package that is needed (empty if unknown).
func (e *SchemaTooNewError) RequiredVersion() string { return e.Version }

// MaxMigration is the newest migration in the manifest (0 if none).
func MaxMigration(man *backup.Manifest) int {
	max := 0
	if man == nil {
		return 0
	}
	for _, v := range man.Migrations {
		if v > max {
			max = v
		}
	}
	return max
}

// SourceVersionOf is the version that took the backup: the version in the manifest, or (an old backup) the source version in the key definition.
func SourceVersionOf(man *backup.Manifest, fallback string) string {
	if man != nil && man.SoftwareVersion != "" {
		return man.SoftwareVersion
	}
	return fallback
}

// CheckSchema returns *SchemaTooNewError if the backup's schema is newer than this binary knows.
func CheckSchema(man *backup.Manifest, g SchemaGuard) error {
	if g.Known <= 0 || man == nil {
		return nil
	}
	if have := MaxMigration(man); have > g.Known {
		return &SchemaTooNewError{Backup: have, Known: g.Known, Version: SourceVersionOf(man, g.SourceVersion)}
	}
	return nil
}
