// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"sort"
	"strings"
	"time"
)

// SMTPConfig is the settings for outgoing e-mail (alarm/notification).
type SMTPConfig struct {
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	Security string   `json:"security"` // none | starttls | tls
	Username string   `json:"username"`
	Password string   `json:"password,omitempty"` // in memory only; stored encrypted in the persistent setting
	From     string   `json:"from"`
	To       []string `json:"to"`
	// Subject prefix, e.g. "[QubeSight]"
	SubjectPrefix string `json:"subject_prefix"`
	CAFile        string `json:"ca_file"`
	// CAPEM is the PEM text of the (internal) CA that signs the server certificate; it is added to the system trust store.
	CAPEM string `json:"ca_pem,omitempty"`
	// InsecureSkipVerify is for tests only.
	InsecureSkipVerify bool `json:"insecure_skip_verify"`
	TimeoutSeconds     int  `json:"timeout_seconds"`
}

// EmailMessage is the e-mail to be sent.
type EmailMessage struct {
	Subject string
	Text    string
	HTML    string
	To      []string // if empty, the recipients in the configuration
	// Attachments are the files attached to the message (report delivery: CSV/PDF). If empty the message is single-body as before.
	Attachments []Attachment
	// ReplyTo (optional): the reply address. If empty the header is not written. It cannot contain a line break (ValidateHeaders).
	ReplyTo string
	// MessageID (optional, without angle brackets): the message's Message-ID; if empty the send generates its own. Later messages use it as a reference
	// for the thread (In-Reply-To/References).
	MessageID string
	// Headers (optional): extra headers (In-Reply-To, References, X-QubeSight-Ticket ...). A line break in the name or value, or ':' or a space in the name,
	// is not allowed; it cannot override the headers the product writes itself (From, To, Subject, Date, Message-ID, MIME-Version, Content-*, X-Mailer, Reply-To).
	Headers map[string]string
}

// reservedHeaders are the headers BuildEmail writes itself; they cannot be overridden with Headers.
var reservedHeaders = map[string]bool{
	"from": true, "to": true, "cc": true, "bcc": true, "subject": true, "date": true, "message-id": true, "mime-version": true,
	"x-mailer": true, "reply-to": true, "content-type": true, "content-transfer-encoding": true, "content-disposition": true,
}

// ValidateHeaders verifies that ReplyTo, MessageID and Headers are not open to header injection: line breaks (CR/LF) and NUL are rejected.
func (m EmailMessage) ValidateHeaders() error {
	if strings.ContainsAny(m.ReplyTo, "\r\n\x00") {
		return errors.New("Reply-To değerinde satır sonu olamaz")
	}
	if m.ReplyTo != "" {
		if _, err := mail.ParseAddress(m.ReplyTo); err != nil {
			return fmt.Errorf("Reply-To adresi geçersiz: %w", err)
		}
	}
	if strings.ContainsAny(m.MessageID, "\r\n\x00<> ") {
		return errors.New("Message-ID geçersiz (satır sonu, boşluk ya da açılı parantez olamaz)")
	}
	for k, v := range m.Headers {
		if k == "" || strings.ContainsAny(k, "\r\n\x00: \t") {
			return fmt.Errorf("başlık adı geçersiz: %q", k)
		}
		if reservedHeaders[strings.ToLower(k)] {
			return fmt.Errorf("başlık ürün tarafından yönetilir: %s", k)
		}
		if strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("başlık değerinde satır sonu olamaz: %s", k)
		}
	}
	return nil
}

// Attachment is an e-mail attachment. The name is written to the header encoded with RFC 2047/2231; a name containing a line break is not rejected, it is cleaned.
type Attachment struct {
	Name        string
	ContentType string
	Data        []byte
}

func (c *SMTPConfig) Validate() error {
	c.Host = strings.TrimSpace(c.Host)
	if c.Host == "" {
		return errors.New("SMTP sunucusu zorunlu")
	}
	if c.Port <= 0 {
		c.Port = 25
	}
	c.Security = strings.ToLower(strings.TrimSpace(c.Security))
	if c.Security == "" {
		c.Security = "none"
	}
	switch c.Security {
	case "none", "starttls", "tls":
	default:
		return errors.New("SMTP güvenlik none, starttls veya tls olmalı")
	}
	if _, err := mail.ParseAddress(c.From); err != nil {
		return fmt.Errorf("gönderen adresi geçersiz: %w", err)
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = 10
	}
	return nil
}

func (c SMTPConfig) tlsConfig() (*tls.Config, error) {
	cfg := &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: c.InsecureSkipVerify}
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("SMTP CA dosyası okunamadı: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("SMTP CA dosyasında geçerli sertifika yok")
		}
		cfg.RootCAs = pool
	}
	if strings.TrimSpace(c.CAPEM) != "" {
		pool := cfg.RootCAs
		if pool == nil {
			if sys, err := x509.SystemCertPool(); err == nil && sys != nil {
				pool = sys
			} else {
				pool = x509.NewCertPool()
			}
		}
		if !pool.AppendCertsFromPEM([]byte(c.CAPEM)) {
			return nil, errors.New("SMTP CA sertifikasında (PEM) geçerli sertifika yok")
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

// ValidateCAPEM checks whether the PEM text contains at least one valid certificate (empty text is valid: the system trust store).
func ValidateCAPEM(pem string) error {
	if strings.TrimSpace(pem) == "" {
		return nil
	}
	if !x509.NewCertPool().AppendCertsFromPEM([]byte(pem)) {
		return errors.New("CA sertifikası PEM biçiminde değil ya da geçerli sertifika içermiyor")
	}
	return nil
}

// BuildEmail produces an RFC 5322 compliant multipart (text + html) message; if there are attachments the body is put into multipart/mixed.
func BuildEmail(cfg SMTPConfig, msg EmailMessage, to []string, messageID string, now time.Time) []byte {
	boundary := "qs-" + fmt.Sprintf("%x", now.UnixNano())
	subj := msg.Subject
	if cfg.SubjectPrefix != "" {
		subj = cfg.SubjectPrefix + " " + subj
	}
	var b strings.Builder
	b.WriteString("From: " + cfg.From + "\r\n")
	b.WriteString("To: " + strings.Join(to, ", ") + "\r\n")
	b.WriteString("Subject: " + mime.QEncoding.Encode("utf-8", subj) + "\r\n")
	b.WriteString("Date: " + now.Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: <" + messageID + ">\r\n")
	b.WriteString("X-Mailer: QubeSight\r\n")
	// Unverified values (with line breaks) are silently skipped; SendEmail already rejects them with ValidateHeaders.
	if msg.ValidateHeaders() == nil {
		if msg.ReplyTo != "" {
			b.WriteString("Reply-To: " + msg.ReplyTo + "\r\n")
		}
		keys := make([]string, 0, len(msg.Headers))
		for k := range msg.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString(k + ": " + msg.Headers[k] + "\r\n")
		}
	}
	b.WriteString("MIME-Version: 1.0\r\n")
	if len(msg.Attachments) > 0 {
		mixed := boundary + "-m"
		b.WriteString("Content-Type: multipart/mixed; boundary=\"" + mixed + "\"\r\n\r\n")
		b.WriteString("--" + mixed + "\r\n")
		writeBody(&b, msg, boundary)
		for _, a := range msg.Attachments {
			name := attachmentName(a.Name)
			ct := a.ContentType
			if ct == "" || strings.ContainsAny(ct, "\r\n\"") {
				ct = "application/octet-stream"
			}
			b.WriteString("\r\n--" + mixed + "\r\n")
			b.WriteString("Content-Type: " + ct + "; name=\"" + mime.QEncoding.Encode("utf-8", name) + "\"\r\n")
			b.WriteString("Content-Transfer-Encoding: base64\r\n")
			b.WriteString("Content-Disposition: attachment; filename=\"" + mime.QEncoding.Encode("utf-8", name) + "\"\r\n\r\n")
			b.WriteString(wrap76(base64.StdEncoding.EncodeToString(a.Data)))
		}
		b.WriteString("\r\n--" + mixed + "--\r\n")
		return []byte(b.String())
	}
	writeBody(&b, msg, boundary)
	return []byte(b.String())
}

// writeBody writes the message's text (and HTML if any) body with its headers.
func writeBody(b *strings.Builder, msg EmailMessage, boundary string) {
	if msg.HTML == "" {
		b.WriteString("Content-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n")
		b.WriteString(wrap76(base64.StdEncoding.EncodeToString([]byte(msg.Text))))
		return
	}
	b.WriteString("Content-Type: multipart/alternative; boundary=\"" + boundary + "\"\r\n\r\n")
	b.WriteString("--" + boundary + "\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n")
	b.WriteString(wrap76(base64.StdEncoding.EncodeToString([]byte(msg.Text))))
	b.WriteString("\r\n--" + boundary + "\r\nContent-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n")
	b.WriteString(wrap76(base64.StdEncoding.EncodeToString([]byte(msg.HTML))))
	b.WriteString("\r\n--" + boundary + "--\r\n")
}

// attachmentName makes the attachment name safe to write into the header: path separators, quotes and control characters are dropped.
func attachmentName(n string) string {
	n = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, n)
	if strings.TrimSpace(n) == "" {
		return "ek"
	}
	return n
}

func wrap76(s string) string {
	var b strings.Builder
	for len(s) > 76 {
		b.WriteString(s[:76] + "\r\n")
		s = s[76:]
	}
	b.WriteString(s + "\r\n")
	return b.String()
}

// SendEmail delivers the message to the SMTP server. Success means the server accepted the message (250).
func SendEmail(ctx context.Context, cfg SMTPConfig, msg EmailMessage) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	to := msg.To
	if len(to) == 0 {
		to = cfg.To
	}
	if len(to) == 0 {
		return errors.New("alıcı yok")
	}
	// From and To are written into the e-mail header as is: a value with a line break could add a new header (header injection), so it is rejected.
	if strings.ContainsAny(cfg.From, "\r\n") {
		return errors.New("gönderen adresinde satır sonu olamaz")
	}
	for _, a := range to {
		if strings.ContainsAny(a, "\r\n") {
			return fmt.Errorf("alıcı adresinde satır sonu olamaz: %q", a)
		}
		if _, err := mail.ParseAddress(a); err != nil {
			return fmt.Errorf("alıcı adresi geçersiz (%s): %w", a, err)
		}
	}
	if err := msg.ValidateHeaders(); err != nil {
		return err
	}
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	addr := net.JoinHostPort(cfg.Host, fmt.Sprint(cfg.Port))
	d := net.Dialer{Timeout: timeout}
	var conn net.Conn
	var err error
	if cfg.Security == "tls" {
		tc, terr := cfg.tlsConfig()
		if terr != nil {
			return terr
		}
		conn, err = (&tls.Dialer{NetDialer: &d, Config: tc}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("SMTP bağlantısı kurulamadı (%s): %w", addr, err)
	}
	_ = conn.SetDeadline(time.Now().Add(2 * timeout))
	c, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("SMTP karşılama hatası: %w", err)
	}
	defer c.Close()
	if cfg.Security == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("sunucu STARTTLS desteklemiyor")
		}
		tc, terr := cfg.tlsConfig()
		if terr != nil {
			return terr
		}
		if err := c.StartTLS(tc); err != nil {
			return fmt.Errorf("STARTTLS başarısız: %w", err)
		}
	}
	if cfg.Username != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("sunucu kimlik doğrulama (AUTH) sunmuyor")
		}
		// The password is sent in plain text only under TLS (net/smtp PlainAuth enforces this).
		host := cfg.Host
		var auth smtp.Auth = smtp.PlainAuth("", cfg.Username, cfg.Password, host)
		if cfg.Security == "none" {
			auth = &plainAuthInsecure{user: cfg.Username, pass: cfg.Password}
		}
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("SMTP kimlik doğrulama başarısız: %w", err)
		}
	}
	from, _ := mail.ParseAddress(cfg.From)
	if err := c.Mail(from.Address); err != nil {
		return fmt.Errorf("MAIL FROM reddedildi: %w", err)
	}
	for _, a := range to {
		pa, _ := mail.ParseAddress(a)
		if err := c.Rcpt(pa.Address); err != nil {
			return fmt.Errorf("RCPT TO reddedildi (%s): %w", pa.Address, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("DATA başlatılamadı: %w", err)
	}
	now := time.Now()
	msgID := msg.MessageID
	if msgID == "" {
		msgID = fmt.Sprintf("%d.%d@qubesight", now.UnixNano(), os.Getpid())
	}
	body := BuildEmail(cfg, msg, to, msgID, now)
	if _, err := w.Write(body); err != nil {
		return fmt.Errorf("ileti yazılamadı: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("sunucu iletiyi kabul etmedi: %w", err)
	}
	_ = c.Quit()
	return nil
}

// plainAuthInsecure: PLAIN authentication for non-TLS test/internal network scenarios (the user deliberately
// chose the "none" security; the UI shows a warning in this case).
type plainAuthInsecure struct{ user, pass string }

func (a *plainAuthInsecure) Start(server *smtp.ServerInfo) (string, []byte, error) {
	return "PLAIN", []byte("\x00" + a.user + "\x00" + a.pass), nil
}
func (a *plainAuthInsecure) Next(fromServer []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("beklenmeyen sunucu yanıtı")
	}
	return nil, nil
}
