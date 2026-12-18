// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// syncVersionFile keeps <stack dir>/VERSION (the file image installs and source trees carry, read by operators and the image hygiene check) equal to
// the installed release after a successful apply or rollback (2.0.115: it kept the image's version after patches while the UI showed the real one).
// Best effort by design: the file is rewritten only when it already exists (an install that never had one does not get one), and any failure is
// returned to the caller, who only logs it: a patch must never fail because of this file.
func syncVersionFile(stackDir, version string) error {
	version = strings.TrimSpace(version)
	if stackDir == "" || version == "" {
		return nil
	}
	p := filepath.Join(stackDir, "VERSION")
	cur, err := os.ReadFile(p)
	if err != nil {
		return nil // no VERSION file here: nothing to keep in step
	}
	if strings.TrimSpace(string(cur)) == version {
		return nil
	}
	return atomicWritePreserving(p, []byte(version+"\n"), 0o644)
}

var versionTextRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+.][0-9A-Za-z.-]+)?$`)

// validVersionText: a release record version that is safe to write into the VERSION file (plain semantic version, no other text).
func validVersionText(v string) bool { return versionTextRe.MatchString(strings.TrimSpace(v)) }
