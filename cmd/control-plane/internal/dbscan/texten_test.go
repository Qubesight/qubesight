// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestTextENNoServerTLS(t *testing.T) {
	en := TextEN(errNoServerTLS.Msg)
	if en == errNoServerTLS.Msg || !strings.Contains(en, "does not support TLS") || strings.Contains(en, "sunucu") {
		t.Fatalf("TLS desteklemiyor iletisi çevrilmedi: %q", en)
	}
	if got := TextEN("connection refused"); got != "connection refused" {
		t.Fatalf("sürücü iletisi değişmemeli: %q", got)
	}
}

// Every constant Msg: "..." phrase in the source (dynamic suffixes excepted) must have a translation.
func TestTextENCoversPackageMessages(t *testing.T) {
	re := regexp.MustCompile(`Msg: *"((?:[^"\\]|\\.)*)"`)
	files, _ := os.ReadDir(".")
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") || f.Name() == "texten.go" {
			continue
		}
		b, _ := os.ReadFile(f.Name())
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			msg := strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(m[1])
			if msg == "" || !strings.ContainsAny(msg, "ıüöçşğİ") && !strings.Contains(msg, " için ") && !strings.Contains(msg, "yok") && !strings.Contains(msg, "gerekli") {
				continue
			}
			if TextEN(msg) == msg {
				t.Errorf("%s: çevirisi yok: %q", f.Name(), msg)
			}
		}
	}
}
