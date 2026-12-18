// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
)

// SEC-02 review: "Apply to Guardium (SNMP)" and wizard step 6 must not write the v2c community in the clear to the step text or the control-plane log (analyst/dba
// read it via GET /api/v1/system/logs?service=control-plane); and if Guardium's error message reflects the value, it must be masked. While the configuration
// database is absent the policy steps fail on their own (no other call goes to Guardium); what is tested is the alerter step.
func TestGuardiumAlerterSNMPApplyNeverLogsCommunity(t *testing.T) {
	const secret = "Gizli-C0mmunity-77"
	var logBuf bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logBuf)
	log.SetFlags(0)
	oldCall := guardiumAlerterSNMPCall
	t.Cleanup(func() { log.SetOutput(oldOut); log.SetFlags(oldFlags); guardiumAlerterSNMPCall = oldCall })

	gm := NewGuardiumManager(nil)
	cases := []struct {
		name   string
		resp   []byte
		err    error
		status string
	}{
		{"başarılı", []byte(`{"ID":0,"Message":"ok"}`), nil, "success"},
		{"Guardium hata iletisi değeri yansıtır", []byte(`{"ErrorCode":"5","ErrorMessage":"invalid trapCommunity ` + secret + `"}`), nil, "error"},
		{"REST hatası değeri yansıtır", nil, errors.New("HTTP 400: trapCommunity=" + secret), "error"},
	}
	for _, c := range cases {
		logBuf.Reset()
		var sentPayload string
		guardiumAlerterSNMPCall = func(_ context.Context, _, _, endpoint, _ string, body []byte) ([]byte, int, error) {
			sentPayload = string(body)
			return c.resp, 200, c.err
		}
		results, err := gm.applySNMPToGuardium(context.Background(), "192.0.2.10", "tok", GuardiumSMTPSettings{
			PublicHost: "192.0.2.20", SnmpVersion: "v2c", SnmpCommunity: secret, SnmpPort: 162,
		})
		if !strings.Contains(sentPayload, secret) {
			t.Fatalf("%s: community Guardium'a gönderilmeli: %s", c.name, sentPayload)
		}
		if len(results) == 0 || results[0].Step != "alerter_snmp" || results[0].Status != c.status {
			t.Fatalf("%s: alerter_snmp adımı %s olmalı: %+v (err=%v)", c.name, c.status, results, err)
		}
		if c.status == "success" && !strings.Contains(results[0].Detail, "community ayarlı") {
			t.Fatalf("%s: adım community durumunu söylemeli: %q", c.name, results[0].Detail)
		}
		for where, text := range map[string]string{"günlük": logBuf.String(), "adım": results[0].Detail} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s: community %s metninde açık: %q", c.name, where, text)
			}
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: community hata metninde açık: %v", c.name, err)
		}
	}
}
