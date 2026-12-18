// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"net/url"

	"net"
)

const SevCritical = 2

const SevError = 3

const SevWarning = 4

const SevNotice = 5

const SevInfo = 6

// SyslogConfig is the settings of a syslog target.
type SyslogConfig struct {
	Network  string `json:"network"`  // udp | tcp | tls
	Address  string `json:"address"`  // host:port
	Facility string `json:"facility"` // e.g. local0, authpriv (default local0)
	AppName  string `json:"app_name"` // default qubesight
	Hostname string `json:"hostname"` // if empty, os.Hostname
	Format   string `json:"format"`   // rfc5424 (default) | cef
	CAFile   string `json:"ca_file"`  // optional CA for tls
	// CAPEM is the PEM text of the (internal) CA that signs the receiver's certificate in tls; it is added to the system trust store.
	CAPEM      string `json:"ca_pem,omitempty"`
	ServerName string `json:"server_name"`
	// InsecureSkipVerify is for tests only; it must not be used in production.
	InsecureSkipVerify bool `json:"insecure_skip_verify"`
	TimeoutSeconds     int  `json:"timeout_seconds"`
}

// SyslogMessage is an event to be sent.
type SyslogMessage struct {
	Severity  int
	Timestamp time.Time
	MsgID     string                       // event type, e.g. AUTH_LOGIN_FAILED
	SD        map[string]map[string]string // structured data: id -> param -> value
	Text      string
	// CEF fields (when format=cef)
	CEFSignature string
	CEFName      string
	CEFSeverity  int
	CEFExt       map[string]string
	// If Body is set it replaces the MSG part (the output of the syslog template in Settings -> Notifications -> Notification templates). The header
	// (PRI, time, host, application, MSGID) and the structured data (SD) stay standard so that SIEM parsers keep recognizing the line.
	Body string
	// NoSD writes "-" instead of the structured data (SD) (the template's preference for receivers that work with MSG only).
	NoSD bool
}

func sdEscape(v string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `]`, `\]`)
	return r.Replace(v)
}

func cefEscapeHeader(v string) string {
	return strings.NewReplacer(`\`, `\\`, `|`, `\|`, "\n", " ", "\r", " ").Replace(v)
}

func cefEscapeExt(v string) string {
	return strings.NewReplacer(`\`, `\\`, `=`, `\=`, "\n", `\n`, "\r", `\r`).Replace(v)
}

// SyslogBody is the MSG part of the RFC 5424 line: Body if set (line breaks are turned into spaces), otherwise the built-in form -- in rfc5424
// the "title -- summary" text, in cef the CEF:0|... body.
func SyslogBody(cfg SyslogConfig, m SyslogMessage) string {
	if strings.TrimSpace(m.Body) != "" {
		return oneLine(m.Body)
	}
	body := oneLine(m.Text)
	if cfg.Format != "cef" {
		return body
	}
	msgid := m.MsgID
	if msgid == "" {
		msgid = "-"
	}
	ext := make([]string, 0, len(m.CEFExt))
	keys := make([]string, 0, len(m.CEFExt))
	for k := range m.CEFExt {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ext = append(ext, k+"="+cefEscapeExt(m.CEFExt[k]))
	}
	sig := m.CEFSignature
	if sig == "" {
		sig = msgid
	}
	name := m.CEFName
	if name == "" {
		name = body
	}
	return fmt.Sprintf("CEF:0|QubeSight|Assurance|1.0|%s|%s|%d|%s", cefEscapeHeader(sig), cefEscapeHeader(name), m.CEFSeverity, strings.Join(ext, " "))
}

// oneLine reduces the syslog MSG to a single line: CR/LF/NUL become spaces (framing and UDP receivers treat a line break as the end of a record).
func oneLine(s string) string {
	return strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\x00", " ").Replace(s)
}

func postJSON(ctx context.Context, rawURL string, body []byte, timeout time.Duration, headers map[string]string, caFile string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return redactURLError(err, rawURL)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "QubeSight-Notifier/1.0")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: timeout}
	if caFile != "" {
		pem, rerr := os.ReadFile(caFile)
		if rerr != nil {
			return &PermanentError{Err: fmt.Errorf("CA dosyası okunamadı: %w", rerr)}
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return &PermanentError{Err: errors.New("CA dosyasında geçerli sertifika yok")}
		}
		// Single-send carrier: the connection is not kept in a pool and closes when the job is done (since every send builds a new Transport, nobody would
		// close the connections and goroutines left open).
		tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, DisableKeepAlives: true,
			TLSHandshakeTimeout: 10 * time.Second}
		defer tr.CloseIdleConnections()
		client.Transport = tr
	}
	resp, err := client.Do(req)
	if err != nil {
		return redactURLError(err, rawURL)
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &HTTPError{Status: resp.StatusCode, Body: scrubURL(strings.TrimSpace(string(snippet)), rawURL), RetryAfter: resp.Header.Get("Retry-After")}
	}
	return nil
}

// PermanentError is an error that must not be retried (invalid configuration, a rejected recipient, etc.).
type PermanentError struct{ Err error }

// On a send error only the scheme and host of the target URL remain. In a Slack/Teams incoming webhook the path (and in
// generic webhooks often the query) is a secret token; *url.Error prints the full URL. This text is written to the outbox,
// the channel test and the audit record and reaches roles that cannot see the secret value (analyst, DBA, auditor)
// (SEC-02 #5).
func redactURLError(err error, rawURL string) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return &redactedError{msg: scrubURL(fmt.Sprintf("istek başarısız: %s %q: %v", ue.Op, redactedURL(rawURL), ue.Err), rawURL), err: ue.Err}
	}
	return &redactedError{msg: scrubURL("istek başarısız: "+err.Error(), rawURL)} // the inner error may carry the URL: it is not put in the chain
}

// scrubURL removes the full URL and its secret parts (path, query, user info) from the text. The inner error or
// the provider's response body may repeat the URL; every form is caught here.
func scrubURL(msg, rawURL string) string {
	if rawURL == "" {
		return msg
	}
	parts := []string{rawURL}
	if u, err := url.Parse(rawURL); err == nil {
		parts = append(parts, u.String(), u.Redacted())
		if u.Path != "" && u.Path != "/" {
			parts = append(parts, u.EscapedPath(), u.Path)
		}
		if u.RawQuery != "" {
			parts = append(parts, u.RawQuery)
		}
		if u.User != nil {
			parts = append(parts, u.User.String())
		}
	}
	for _, p := range parts {
		if p != "" {
			msg = strings.ReplaceAll(msg, p, "…")
		}
	}
	return msg
}

// HTTPError carries non-2xx responses; Retryable() tells transient errors apart (429, 5xx).
type HTTPError struct {
	Status     int
	Body       string
	RetryAfter string
}

// redactedError carries the error text with the URL cleaned; the inner error (timeout, DNS, etc.) stays in the chain.
type redactedError struct {
	msg string
	err error
}

// redactedURL reduces the URL to the "scheme://host/..." form; the path, query and user info are dropped.
func redactedURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "[gizli URL]"
	}
	out := u.Scheme + "://" + u.Host
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		out += "/…"
	}
	return out
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Unwrap() error { return e.err }

func (e *HTTPError) Error() string { return fmt.Sprintf("hedef %d döndürdü: %s", e.Status, e.Body) }

// Retryable: is the error worth retrying?
func (e *HTTPError) Retryable() bool { return e.Status == 429 || e.Status >= 500 }

func (e *PermanentError) Error() string { return e.Err.Error() }

func (e *PermanentError) Unwrap() error { return e.Err }

// Validate checks the settings and applies the defaults.
func (c *SyslogConfig) Validate() error {
	c.Network = strings.ToLower(strings.TrimSpace(c.Network))
	if c.Network == "" {
		c.Network = "udp"
	}
	switch c.Network {
	case "udp", "tcp", "tls":
	default:
		return fmt.Errorf("syslog network udp, tcp veya tls olmalı")
	}
	if strings.TrimSpace(c.Address) == "" {
		return errors.New("syslog adresi (host:port) zorunlu")
	}
	if _, _, err := net.SplitHostPort(c.Address); err != nil {
		return fmt.Errorf("syslog adresi host:port biçiminde olmalı: %w", err)
	}
	if c.Facility == "" {
		c.Facility = "local0"
	}
	if _, ok := syslogFacilities[strings.ToLower(c.Facility)]; !ok {
		return fmt.Errorf("bilinmeyen syslog facility: %s", c.Facility)
	}
	if c.AppName == "" {
		c.AppName = "qubesight"
	}
	c.Format = strings.ToLower(strings.TrimSpace(c.Format))
	if c.Format == "" {
		c.Format = "rfc5424"
	}
	if c.Format != "rfc5424" && c.Format != "cef" {
		return errors.New("syslog format rfc5424 veya cef olmalı")
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = 5
	}
	if strings.TrimSpace(c.CAPEM) != "" && !x509.NewCertPool().AppendCertsFromPEM([]byte(c.CAPEM)) {
		return errors.New("syslog CA sertifikasında (PEM) geçerli sertifika yok")
	}
	return nil
}

// DefaultSyslogHostname is the name written to the line if no HOSTNAME is entered in the channel. The container's own name (a random ID, e.g.
// 3bf3a1398212) tells the receiver nothing; in order QUBESIGHT_SYSLOG_HOSTNAME, the cluster node name (QUBESIGHT_NODE_NAME) and finally
// os.Hostname are used.
func DefaultSyslogHostname() string {
	for _, k := range []string{"QUBESIGHT_SYSLOG_HOSTNAME", "QUBESIGHT_NODE_NAME"} {
		if v := syslogHostField(os.Getenv(k)); v != "" {
			return v
		}
	}
	h, _ := os.Hostname()
	return syslogHostField(h)
}

// syslogHostField makes the value suitable for the RFC 5424 HOSTNAME field: printable ASCII only, no spaces, at most 255 characters.
func syslogHostField(v string) string {
	v = strings.TrimSpace(v)
	var b strings.Builder
	for _, r := range v {
		if r > 32 && r < 127 {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > 255 {
		out = out[:255]
	}
	return out
}

func sdName(v string) string {
	var b strings.Builder
	for _, r := range sdFold.Replace(v) {
		if r >= 33 && r <= 126 && r != '=' && r != ' ' && r != ']' && r != '"' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "x"
	}
	s := b.String()
	if len(s) > 32 {
		s = s[:32]
	}
	return s
}

// FormatSyslog converts a message to an RFC 5424 line (or to RFC 5424 with a CEF body).
func FormatSyslog(cfg SyslogConfig, m SyslogMessage) string {
	fac := syslogFacilities[strings.ToLower(cfg.Facility)]
	if cfg.Facility == "" {
		fac = syslogFacilities["local0"]
	}
	pri := fac*8 + m.Severity
	ts := m.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	host := syslogHostField(cfg.Hostname)
	if host == "" {
		host = DefaultSyslogHostname()
	}
	if host == "" {
		host = "-"
	}
	app := cfg.AppName
	if app == "" {
		app = "qubesight"
	}
	msgid := m.MsgID
	if msgid == "" {
		msgid = "-"
	}
	sd := "-"
	if len(m.SD) > 0 && !m.NoSD {
		ids := make([]string, 0, len(m.SD))
		for id := range m.SD {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		var b strings.Builder
		for _, id := range ids {
			b.WriteString("[" + sdName(id))
			params := m.SD[id]
			keys := make([]string, 0, len(params))
			for k := range params {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				b.WriteString(fmt.Sprintf(` %s="%s"`, sdName(k), sdEscape(params[k])))
			}
			b.WriteString("]")
		}
		sd = b.String()
	}
	body := SyslogBody(cfg, m)
	// RFC 5424: <PRI>1 TIMESTAMP HOSTNAME APP-NAME PROCID MSGID SD MSG
	return fmt.Sprintf("<%d>1 %s %s %s %d %s %s %s", pri, ts.UTC().Format("2006-01-02T15:04:05.000Z"), host, app, os.Getpid(), msgid, sd, body)
}

// Syslog facility values (only the commonly used ones).
var syslogFacilities = map[string]int{
	"kern": 0, "user": 1, "mail": 2, "daemon": 3, "auth": 4, "syslog": 5, "lpr": 6, "news": 7,
	"uucp": 8, "cron": 9, "authpriv": 10, "ftp": 11, "local0": 16, "local1": 17, "local2": 18,
	"local3": 19, "local4": 20, "local5": 21, "local6": 22, "local7": 23,
}

// sdFold converts Turkish letters to their ASCII counterparts because RFC 5424 SD-NAME accepts only printable US-ASCII
// ("Kullanıcı" -> "Kullanici"); otherwise it would be corrupted with '_' ("T_r").
var sdFold = strings.NewReplacer("ç", "c", "Ç", "C", "ğ", "g", "Ğ", "G", "ı", "i", "İ", "I", "ö", "o", "Ö", "O", "ş", "s", "Ş", "S", "ü", "u", "Ü", "U")

// IsRetryable says whether a send error is transient. Network errors are transient;
// 4xx (except 429), validation and configuration errors are permanent.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	var he *HTTPError
	if errors.As(err, &he) {
		return he.Retryable()
	}
	var pe *PermanentError
	if errors.As(err, &pe) {
		return false
	}
	return true
}
