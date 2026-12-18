// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// SEC-02 #7: the stored Guardium archive server password is not used if the host/port/user is changed in a discovery request or an environment update
// (it must be re-entered); otherwise the daily automatic restore and discovery would send it to the SSH server chosen by the administrator.
func TestArchivePasswordNotReplayedToNewHost(t *testing.T) {
	gm, _ := testGM(t)
	gm.SetDB(testutil.Postgres(t))
	ctx := context.Background()
	base := map[string]any{"name": "Arşiv", "source_type": "ssh", "archive_host": "127.0.0.1", "archive_port": 1, "ssh_user": "qsarchive",
		"ssh_password": "ARCHIVE-PW", "archive_paths": []string{"/arsiv"}}
	code, out := postJSON(gm.RestoreEnvsHandler, base)
	id, _ := out["env_id"].(string)
	if code != 200 || id == "" {
		t.Fatalf("ortam kaydı: %d %v", code, out)
	}
	update := func(patch map[string]any) map[string]any {
		b := map[string]any{"env_id": id}
		for k, v := range base {
			b[k] = v
		}
		b["ssh_password"] = ""
		for k, v := range patch {
			b[k] = v
		}
		return b
	}
	for _, patch := range []map[string]any{{"archive_host": "10.66.6.6"}, {"archive_port": 2222}, {"ssh_user": "root"}, {"source_type": "smb", "smb_share": "x"}} {
		if code, out := postJSON(gm.RestoreEnvsHandler, update(patch)); code != 400 || !strings.Contains(out["error"].(string), "yeniden girin") {
			t.Fatalf("%v: parola yeniden istenmeli: %d %v", patch, code, out)
		}
		if code, out := postJSON(gm.RestorePathsDiscoverHandler, map[string]any{"env_id": id, "archive_host": patch["archive_host"], "archive_port": patch["archive_port"], "ssh_user": patch["ssh_user"]}); patch["source_type"] == nil && (code != 400 || !strings.Contains(out["error"].(string), "yeniden girin")) {
			t.Fatalf("%v: keşif kayıtlı parolayı yeni uca göndermemeli: %d %v", patch, code, out)
		}
	}
	env, _ := gm.getRestoreEnvByID(ctx, id)
	if env.ArchiveHost != "127.0.0.1" || env.ArchivePort != 1 || env.SSHUser != "qsarchive" {
		t.Fatalf("reddedilen güncelleme ortamı değiştirdi: %+v", env.GuardiumRestoreEnv)
	}
	// Same endpoint: a name change keeps the password; discovery tries to connect with the stored password (not a rejection, a connection error).
	if code, out := postJSON(gm.RestoreEnvsHandler, update(map[string]any{"name": "Arşiv-2", "archive_host": "127.0.0.1 "})); code != 200 {
		t.Fatalf("aynı uçta güncelleme: %d %v", code, out)
	}
	env, _ = gm.getRestoreEnvByID(ctx, id)
	if p, _ := decryptPassword(env.SSHPasswordEnc); p != "ARCHIVE-PW" || env.Name != "Arşiv-2" {
		t.Fatalf("aynı uçta parola korunmalı: %q %+v", p, env.GuardiumRestoreEnv)
	}
	if code, out := postJSON(gm.RestorePathsDiscoverHandler, map[string]any{"env_id": id}); code != 502 {
		t.Fatalf("aynı uçta keşif kayıtlı parolayla denemeli: %d %v", code, out)
	}
	// The new server is saved together with the password.
	if code, out := postJSON(gm.RestoreEnvsHandler, update(map[string]any{"archive_host": "10.66.6.6", "ssh_password": "NEW-PW"})); code != 200 {
		t.Fatalf("yeni sunucu parolayla kaydedilmeli: %d %v", code, out)
	}
}
