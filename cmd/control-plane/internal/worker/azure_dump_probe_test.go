// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bufio"
	"encoding/json"
	"fmt"
	"github.com/qubesight/control-plane/internal/capabilities"
	"os"
	"sort"
	"strings"
	"testing"
)

// TestAzureDumpProbe passes a real Azure Event Hub dump (deploy/azure/scripts/db-ingest-test.sh dump) through the Event Hub path's parser and
// prints a summary by source type. It runs only when QS_AZURE_DUMP is given (a local inspection tool; skipped in CI).
func TestAzureDumpProbe(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	path := os.Getenv("QS_AZURE_DUMP")
	if path == "" {
		t.Skip("QS_AZURE_DUMP not set")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	type agg struct{ parsed, ignored, unparsed int }
	by := map[string]*agg{}
	show := os.Getenv("QS_AZURE_SHOW")
	for sc.Scan() {
		var line struct {
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		logs, ok := decodeEventHubPayload(line.Value)
		if !ok {
			by["(çözülemedi)"] = &agg{unparsed: 1}
			continue
		}
		for _, l := range logs {
			k := l.LogSource
			if k == "" {
				k = l.Product
			}
			if !l.IsParsed {
				var m map[string]any
				_ = json.Unmarshal([]byte(l.RawPayload), &m)
				k = fmt.Sprintf("UNPARSED %v/%v", m["category"], azureResourceKind(m))
			}
			a := by[k]
			if a == nil {
				a = &agg{}
				by[k] = a
			}
			switch {
			case !l.IsParsed:
				a.unparsed++
				if show == "unparsed" {
					fmt.Println("  U:", trimTo(l.RawPayload, 600), "|", l.Error)
				}
			case l.Ignored:
				a.ignored++
			default:
				a.parsed++
				if show == "parsed" || (show != "" && strings.Contains(l.SqlQuery+l.Product+l.LogSource, show)) {
					fmt.Printf("  P: %s | prod=%s srv=%s user=%s db=%s ip=%s sess=%s type=%s verb=%s ok=%s err=%s | %s\n", l.SqlTimestamp, l.Product, l.ServerHostname,
						l.DbUser, l.DbName, l.ClientIp, l.SessionId, l.RequestType, l.Verb, l.Succeeded, trimTo(l.Error, 60), trimTo(l.SqlQuery, 120))
				}
			}
		}
	}
	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("%-60s parsed=%d ignored=%d unparsed=%d\n", k, by[k].parsed, by[k].ignored, by[k].unparsed)
	}
}

func trimTo(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
