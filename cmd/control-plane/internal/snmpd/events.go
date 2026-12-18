// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"regexp"
	"strings"
)

// The Guardium alert message template belongs to the user: LEEF (LEEF:1.0|IBM|Guardium|...|key=value|...), JSON ({"time":"%%receiptTime",...}) or the default labeled text of correlation
// alerts ("Alert Name: %%alertName"). Events are extracted from the trap's varbind text in whatever format, and forwarded to Vector as a SINGLE
// LINE, in a format Vector recognizes (LEEF or JSON).

// flattenLine reduces the event to a single line: line breaks and other control characters become spaces (Vector's TCP input splits the event at a line break; the SQL's own
// line breaks would fragment the event). Leading/trailing whitespace is dropped; inner whitespace is preserved.
func flattenLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 && r != '\t' || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// leefHeaderRE is the real LEEF header at the START of the varbind text (leading whitespace dropped) ("LEEF:1.0|"). Only the start of the text is looked at: a "LEEF:" appearing inside the text, even
// at the start of a line (SQL, alarm description, the SQL of a truncated JSON), does not start an event. Previously every line start was searched (SEC-02 R2): the "\nLEEF:1.0|...|dbUser=..." line in the SQL of a truncated JSON trap or
// of a free-text template would become the WHOLE event and Guardium's real fields would be discarded.
var leefHeaderRE = regexp.MustCompile(`^LEEF:[0-9]+(?:\.[0-9]+)?\|`)

// listenerAlertMark is the internal marker in front of the alert line the listener produces ITSELF from the labeled correlation text; normalizeEventLines removes it and writes qsEventKind=alert.
// Since it contains a control character no line coming from the network can carry it (flattenLine turns all control characters into spaces): neither the client text nor the
// trap itself can determine the alert marker.
const listenerAlertMark = "\x1fqs-listener-alert\x1f"

// extractAlertEvents extracts the event from an OCTET STRING value of a varbind. ONE VARBIND = ONE EVENT: Guardium sends every alert as its own message; a line break or "LEEF:" / "{" inside client
// text such as SQL cannot split the event and cannot produce another event (otherwise an SQL containing "\nLEEF:1.0|...|dbUser=admin|src=..." would produce a FORGED second event
// carrying the listener's real sender/timestamp). The format is chosen according to the marker at the START of the text:
//
//   - JSON: if the text starts with "{". If the object closes ({ ... }) the whole object is a single event. If it does not close (truncated at the UDP limit) the event cannot be extracted and the text IS NOT RESCANNED:
//     the client text (SQL) inside it cannot be read as LEEF or as a labeled alert.
//   - LEEF: if the text starts with a real LEEF header ("LEEF:1.0|") everything is a single event (line breaks become spaces).
//   - Labeled text: the default template of correlation alerts ("Alert Name: ..." lines) is converted to LEEF.
//
// Other texts (sysName, version information...) are not events and are ignored.
func extractAlertEvents(value []byte) []string {
	t := strings.TrimSpace(string(value))
	if strings.HasPrefix(t, "{") {
		if strings.HasSuffix(t, "}") {
			return []string{flattenLine(t)}
		}
		return nil // truncated JSON object
	}
	if leefHeaderRE.MatchString(t) {
		return []string{flattenLine(joinTrimmedLines(t))}
	}
	if line, ok := labeledAlertToLEEF(t); ok {
		return []string{listenerAlertMark + line}
	}
	return nil
}

// joinTrimmedLines joins the lines of a multi-line text (each trimmed at both ends, empty ones dropped) with a single space: the indented line breaks of SQL become a single space
// (as before in comparison with the same SQL in the archive and in reports).
func joinTrimmedLines(text string) string {
	parts := strings.Split(text, "\n")
	out := parts[:0]
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, " ")
}

// leefExtensionStart gives the place where the extension (the first "key=value") starts in a LEEF line: the header is of the form "LEEF:version|vendor|product|product-version|event|", i.e. the
// extension starts after the FIFTH "|". Even if the event name contains a "key=" such as "Level=High", nothing is inserted into the header. -1 if the header is incomplete.
func leefExtensionStart(l string) int {
	if !strings.HasPrefix(l, "LEEF:") {
		return -1
	}
	pipes := 0
	for i := 0; i < len(l); i++ {
		if l[i] == '|' {
			pipes++
			if pipes == 5 {
				return i + 1
			}
		}
	}
	return -1
}

// alertLabels, labels in the correlation alert's default template -> LEEF key. The key names are the Guardium variable names Vector recognizes.
var alertLabels = map[string]string{
	"subject":              "subject",
	"alert name":           "alertName",
	"alert description":    "description",
	"current value":        "alertQueryValue",
	"base query value":     "alertBaseQueryValue",
	"threshold":            "alertThreshold",
	"query period":         "", // "START - END": split into two keys
	"alert classification": "classification",
	"category":             "category",
	"severity":             "severity",
	"recommended action":   "recommendation",
}

// labeledAlertToLEEF converts the default labeled text of correlation alerts
//
//	Subject: ...
//	Alert Name: ...
//	Alert Description: ...
//	Current value: ... / Base query value: ... / Threshold: ... / Query period: START - END
//	Alert Classification: ... / Category: ... / Severity: ... / Recommended Action: ...
//
// into a single LEEF event. The "Alert Name" label is required and at least two labels must be found; otherwise the text is not counted as an alert message. A label's value
// can overflow onto the following lines (lines that are not labels are appended to the previous value).
func labeledAlertToLEEF(text string) (string, bool) {
	type kv struct{ k, v string }
	var pairs []kv
	cur := -1
	for _, ln := range strings.Split(text, "\n") {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		if i := strings.Index(t, ":"); i > 0 && i < 24 {
			label := strings.ToLower(strings.TrimSpace(t[:i]))
			if key, ok := alertLabels[label]; ok {
				val := strings.TrimSpace(t[i+1:])
				if label == "query period" {
					from, to := val, ""
					if j := strings.Index(val, " - "); j >= 0 {
						from, to = strings.TrimSpace(val[:j]), strings.TrimSpace(val[j+3:])
					}
					pairs = append(pairs, kv{"alertQueryFromDate", from}, kv{"alertQueryToDate", to})
					cur = -1
					continue
				}
				pairs = append(pairs, kv{key, val})
				cur = len(pairs) - 1
				continue
			}
		}
		if cur >= 0 { // a line with no label: continuation of the previous value
			pairs[cur].v += " " + t
		}
	}
	name := ""
	for _, p := range pairs {
		if p.k == "alertName" {
			name = p.v
		}
	}
	if name == "" || len(pairs) < 2 {
		return "", false
	}
	var b strings.Builder
	b.WriteString("LEEF:1.0|IBM|Guardium|1.0|")
	b.WriteString(strings.NewReplacer("|", "/", "\r", " ", "\n", " ").Replace(name))
	// The alert marker (qsEventKind=alert) is not written here: extractAlertEvents puts listenerAlertMark in front of the line, normalizeEventLines writes the marker with the reserved block BEFORE the value
	// text. Vector recognizes the alert from this marker, not from keys such as "alertName=" that can also be written in client text.
	b.WriteByte('|')
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('|')
		}
		b.WriteString(p.k)
		b.WriteByte('=')
		// so that a "|" in the value does not split the fields (an alarm description, a query text can contain "|key=")
		b.WriteString(strings.ReplaceAll(p.v, "|", "\u00a6"))
	}
	return flattenLine(b.String()), true
}
