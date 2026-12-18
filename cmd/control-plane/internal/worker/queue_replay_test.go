// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/segmentio/kafka-go"
)

// TestReplayExportedQueue: offline replay of an exported Unrecognised queue (one JSON object per queue group: gid, source, count, samples[]) through the
// current built-in recognisers. UNREC_EXPORT = input file, UNREC_OUT = result file (one object per group: the verdict of every sample). Skipped without the variables.
func TestReplayExportedQueue(t *testing.T) {
	path := os.Getenv("UNREC_EXPORT")
	if path == "" {
		t.Skip()
	}
	oracleReset(t)
	w := &IngestionWorker{filebeatEnabled: true}
	f, _ := os.Open(path)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	out, _ := os.OpenFile(os.Getenv("UNREC_OUT"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	for sc.Scan() {
		var g struct {
			Gid     int
			Source  string
			Count   int
			Samples []string
		}
		json.Unmarshal(sc.Bytes(), &g)
		res := []string{}
		for _, s := range g.Samples {
			var claim string
			var r RawLog
			if strings.HasPrefix(g.Source, "filebeat:") {
				env := dxEnvelope(t, s)
				var m map[string]any
				json.Unmarshal(env, &m)
				m["host"] = map[string]any{"name": strings.TrimPrefix(g.Source, "filebeat:"), "ip": []string{"192.0.2.10"}}
				env, _ = json.Marshal(m)
				r, claim = dxFilebeat(t, env)
			} else if strings.HasPrefix(s, "{") {
				// a record Vector wrapped itself (queue row = the whole Kafka value, e.g. an empty connection): feed it as the message value
				takeDrops()
				batch := w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(s), Offset: 5})
				r = batch[0]
				claim = dxClaim(r, takeDrops())
			} else {
				r, claim = dxSyslog(t, w, s)
			}
			v := "UNREC"
			if r.IsParsed && !r.Ignored {
				v = "PARSED:" + claim + ":" + r.QueryType
			} else if r.Ignored {
				v = "DROP:" + claim
			}
			res = append(res, v)
		}
		b, _ := json.Marshal(map[string]any{"gid": g.Gid, "source": g.Source, "count": g.Count, "res": res})
		fmt.Fprintln(out, string(b))
	}
}
