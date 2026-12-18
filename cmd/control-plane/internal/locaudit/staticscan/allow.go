// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package staticscan

import "regexp"

// AllowEntry: texts the static gate (static_test.go) explicitly allows. Every line has a reason; only log / CLI / internal endpoint / raw technical
// internal error text goes in; never a product message shown to the user (those are bilingual: api/loc_pkgs_en.go, loc_pkgs_tr.go, auth.LocErr, errL).
type AllowEntry struct {
	FilePrefix  string         // file path prefix (empty = every file)
	Text        *regexp.Regexp // the text matches this pattern (nil = every text in the file)
	EnglishOnly bool           // applies only to English-only findings (a Turkish-only finding is never allowed)
	Reason      string
	Except      []string // files with these prefixes are out of scope
}

func re(s string) *regexp.Regexp { return regexp.MustCompile(s) }

var StaticAllow = []AllowEntry{
	{FilePrefix: "internal/metadata/", Reason: "internal metadata service API behind the internal token (worker/control-plane to metadata); never rendered by the UI, operator logs only"},
	{FilePrefix: "internal/jobs/", Reason: "internal restore-job API behind the internal token (worker to control-plane) and job store errors; the UI shows job status through the api package's bilingual job fields"},
	{FilePrefix: "internal/setup/", Reason: "installer engine and web installer: an English-only operator console (setup/web is lang=en with no Turkish dictionary); product-GUI-facing validation (backup location, cold tier, capacity, virtual IP) is paired in api/loc_pkgs_*.go", EnglishOnly: true},
	{FilePrefix: "internal/updater/", Reason: "update service texts are translated by the UI (ui/src/lib/updaterText.ts); coverage of every message is proven by ui/scripts/fixtures/updater-messages.json"},
	{FilePrefix: "internal/brokerreport/", EnglishOnly: true, Reason: "short redacted reason of the Redpanda broker-report property watch (rpk command failures); written to the operator log by the tracker and carried in the status view, which no UI screen renders (ui/src has no reference)"},
	{FilePrefix: "internal/patch/", Reason: "patch format and trust errors reach the UI only through the update service and are translated by ui/src/lib/updaterText.ts (fixture-proven)"},
	{FilePrefix: "ee/ssotest/", Reason: "test identity provider stand-in used by the SSO self-test; answers are OAuth protocol errors for the relying party, not UI text"},
	{FilePrefix: "internal/updateauth/http.go", Reason: "patch edge server (signed URL gateway) answers HTTP clients of the updater, not the UI"},
	{FilePrefix: "internal/auth/oidc", Reason: "technical ID-token validation detail wrapped behind sentinel errors; the SSO flow shows the bilingual sentinel text and the raw detail stays as is"},
	{FilePrefix: "internal/auth/", Text: re(`^(failed to |%w|ldap: |auth: |sso: |mfa: |id token |bootstrap admin |token generation failed)`), Reason: "wrapped internal failure with a raw cause or a sentinel prefix; the raw inner text stays in both languages by project rule (api/loc_response.go)"},
	{FilePrefix: "internal/license/", Text: re(`^(failed to |%w|licence validation failed|licence signing key|trial record|unsupported public key|invalid license token)`), Reason: "wrapped internal failure / cryptographic detail with a raw cause; the licence screen shows the bilingual message_code text"},
	{FilePrefix: "internal/license/manager.go", Text: re(`^Enterprise trial`), Reason: "trial status text; the UI renders it from message_code (MessageTrial) in the UI language"},
	{FilePrefix: "internal/tlsmgr/", Text: re(`^(could not generate a certificate|no state directory|the state directory|it did not validate|the generated certificate)`), Reason: "internal certificate manager detail with a raw cause"},
	{FilePrefix: "internal/gateway/", Reason: "gateway start-up/configuration errors (no upstream, invalid forward flag) are operator log/CLI output; the gateway serves no UI text of its own"},
	{FilePrefix: "internal/guardiumsync/", Text: re(`^remote apply failed`), Reason: "wrapped raw remote (Guardium) error; sync status text keeps the raw cause"},
}

// StaticAPIPaired: files whose texts reach the user through api and are paired with the api tables (including setup's files that concern the product UI).
var StaticAPIPaired = []string{
	"internal/auth/", "internal/license/", "internal/tlsmgr/", "internal/backup/", "internal/recovery/", "internal/lifecycle/", "internal/updateauth/",
	"internal/apidocs/", "internal/capabilities/", "internal/worker/", "worker/main.go", "internal/setup/vip.go", "internal/setup/backup_location.go", "internal/setup/cold_tier.go", "internal/setup/capacity.go",
}
