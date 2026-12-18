// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package ldaptest is a small in-process LDAP v3 server for tests: it supports simple bind, StartTLS, search
// (AND/OR/NOT/equality/substring/present filters) and binding. It is only meant for testing the
// authentication flow in place of a real directory.
package ldaptest

import (
	"crypto/tls"
	"net"
	"strings"
	"sync"
	"testing"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"
)

// Entry is a record in the directory.
type Entry struct {
	DN       string
	Attrs    map[string][]string
	Password string // simple bind password (empty: cannot bind with this DN)
}

// Server, test LDAP sunucusudur.
type Server struct {
	t        testing.TB
	ln       net.Listener
	tlsCfg   *tls.Config
	mu       sync.Mutex
	entries  []Entry
	binds    []string // DNs that bound successfully (for testing)
	searches []string
	plainOps int  // number of bind/search requests received over an unencrypted connection (to test the fallback to plain text)
	startTLS int  // number of StartTLS requests received
	Down     bool // while true, new connections are closed immediately (outage simulation)
}

// Start opens the server. If tlsCfg is given it runs as ldaps (implicit TLS), and the same configuration is used for StartTLS requests.
func Start(t testing.TB, entries []Entry, tlsCfg *tls.Config, implicitTLS bool) *Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if implicitTLS && tlsCfg != nil {
		ln = tls.NewListener(ln, tlsCfg)
	}
	s := &Server{t: t, ln: ln, tlsCfg: tlsCfg, entries: entries}
	go s.serve()
	t.Cleanup(func() { ln.Close() })
	return s
}

// Addr returns "host:port".
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Binds returns a copy of the DNs that bound successfully.
func (s *Server) Binds() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.binds...)
}

// Searches returns the search filters received.
func (s *Server) Searches() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.searches...)
}

// PlainOps is the number of bind and search requests received over an unencrypted (non-TLS) connection. If the client falls back to
// plain text when StartTLS is rejected, this number goes up.
func (s *Server) PlainOps() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.plainOps
}

// StartTLSRequests is the number of StartTLS requests received.
func (s *Server) StartTLSRequests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startTLS
}

// SetEntries replaces the directory.
func (s *Server) SetEntries(e []Entry) {
	s.mu.Lock()
	s.entries = e
	s.mu.Unlock()
}

func (s *Server) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		down := s.Down
		s.mu.Unlock()
		if down {
			c.Close()
			continue
		}
		go s.handle(c)
	}
}

func (s *Server) handle(conn net.Conn) {
	defer func() { conn.Close() }()
	for {
		p, err := ber.ReadPacket(conn)
		if err != nil {
			return
		}
		if len(p.Children) < 2 {
			return
		}
		id, _ := p.Children[0].Value.(int64)
		op := p.Children[1]
		if _, isTLS := conn.(*tls.Conn); !isTLS && (op.Tag == ldap.ApplicationBindRequest || op.Tag == ldap.ApplicationSearchRequest) {
			s.mu.Lock()
			s.plainOps++
			s.mu.Unlock()
		}
		switch op.Tag {
		case ldap.ApplicationBindRequest:
			s.bind(conn, id, op)
		case ldap.ApplicationSearchRequest:
			s.search(conn, id, op)
		case ldap.ApplicationExtendedRequest:
			oid := ""
			if len(op.Children) > 0 {
				oid = string(op.Children[0].ByteValue)
				if oid == "" {
					oid = op.Children[0].Data.String()
				}
			}
			if oid == "1.3.6.1.4.1.1466.20037" {
				s.mu.Lock()
				s.startTLS++
				s.mu.Unlock()
			}
			if _, already := conn.(*tls.Conn); oid == "1.3.6.1.4.1.1466.20037" && s.tlsCfg != nil && !already {
				s.reply(conn, id, ldap.ApplicationExtendedResponse, 0, "")
				tc := tls.Server(conn, s.tlsCfg)
				if err := tc.Handshake(); err != nil {
					return
				}
				conn = tc
				continue
			}
			s.reply(conn, id, ldap.ApplicationExtendedResponse, 2, "unsupported extended operation")
		case ldap.ApplicationUnbindRequest:
			return
		default:
			s.reply(conn, id, ldap.ApplicationSearchResultDone, 2, "unsupported")
		}
	}
}

func (s *Server) reply(conn net.Conn, id int64, tag ber.Tag, code int, diag string) {
	msg := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "LDAP")
	msg.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, id, "MessageID"))
	resp := ber.Encode(ber.ClassApplication, ber.TypeConstructed, tag, nil, "response")
	resp.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagEnumerated, int64(code), "resultCode"))
	resp.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, "", "matchedDN"))
	resp.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, diag, "diagnostic"))
	msg.AppendChild(resp)
	_, _ = conn.Write(msg.Bytes())
}

func (s *Server) bind(conn net.Conn, id int64, op *ber.Packet) {
	if len(op.Children) < 3 {
		s.reply(conn, id, ldap.ApplicationBindResponse, 2, "protocol error")
		return
	}
	dn := string(op.Children[1].ByteValue)
	if dn == "" {
		dn = op.Children[1].Data.String()
	}
	pw := string(op.Children[2].ByteValue)
	if pw == "" {
		pw = op.Children[2].Data.String()
	}
	if dn == "" && pw == "" { // anonymous bind
		s.reply(conn, id, ldap.ApplicationBindResponse, 0, "")
		return
	}
	s.mu.Lock()
	var ok bool
	for _, e := range s.entries {
		if strings.EqualFold(e.DN, dn) && e.Password != "" && e.Password == pw {
			ok = true
			s.binds = append(s.binds, e.DN)
			break
		}
	}
	s.mu.Unlock()
	if !ok {
		s.reply(conn, id, ldap.ApplicationBindResponse, 49, "invalid credentials")
		return
	}
	s.reply(conn, id, ldap.ApplicationBindResponse, 0, "")
}

func (s *Server) search(conn net.Conn, id int64, op *ber.Packet) {
	if len(op.Children) < 8 {
		s.reply(conn, id, ldap.ApplicationSearchResultDone, 2, "protocol error")
		return
	}
	base := strings.ToLower(string(op.Children[0].ByteValue))
	scope, _ := op.Children[1].Value.(int64)
	sizeLimit, _ := op.Children[3].Value.(int64)
	filter := op.Children[6]
	var want []string
	for _, a := range op.Children[7].Children {
		want = append(want, strings.ToLower(string(a.ByteValue)))
	}
	s.mu.Lock()
	s.searches = append(s.searches, decompile(filter))
	entries := append([]Entry(nil), s.entries...)
	s.mu.Unlock()

	sent := 0
	for _, e := range entries {
		dn := strings.ToLower(e.DN)
		inScope := false
		switch scope {
		case 0:
			inScope = dn == base
		case 1:
			inScope = strings.HasSuffix(dn, ","+base) && !strings.Contains(strings.TrimSuffix(dn, ","+base), ",")
		default:
			inScope = dn == base || strings.HasSuffix(dn, ","+base)
		}
		if !inScope || !match(filter, e) {
			continue
		}
		if sizeLimit > 0 && int64(sent) >= sizeLimit {
			s.reply(conn, id, ldap.ApplicationSearchResultDone, 4, "size limit exceeded")
			return
		}
		sent++
		msg := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "LDAP")
		msg.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, id, "MessageID"))
		ent := ber.Encode(ber.ClassApplication, ber.TypeConstructed, ldap.ApplicationSearchResultEntry, nil, "entry")
		ent.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, e.DN, "dn"))
		attrs := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "attributes")
		for name, vals := range e.Attrs {
			if len(want) > 0 && !contains(want, strings.ToLower(name)) {
				continue
			}
			pa := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "attr")
			pa.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, name, "type"))
			set := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSet, nil, "vals")
			for _, v := range vals {
				set.AppendChild(ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, v, "val"))
			}
			pa.AppendChild(set)
			attrs.AppendChild(pa)
		}
		ent.AppendChild(attrs)
		msg.AppendChild(ent)
		_, _ = conn.Write(msg.Bytes())
	}
	s.reply(conn, id, ldap.ApplicationSearchResultDone, 0, "")
}

func contains(l []string, v string) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

func attrValues(e Entry, name string) []string {
	for k, v := range e.Attrs {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	if strings.EqualFold(name, "dn") {
		return []string{e.DN}
	}
	return nil
}

func str(p *ber.Packet) string {
	if s, ok := p.Value.(string); ok {
		return s
	}
	return string(p.ByteValue)
}

// match applies a BER-decoded filter to the entry.
func match(f *ber.Packet, e Entry) bool {
	switch f.Tag {
	case 0: // and
		for _, c := range f.Children {
			if !match(c, e) {
				return false
			}
		}
		return true
	case 1: // or
		for _, c := range f.Children {
			if match(c, e) {
				return true
			}
		}
		return false
	case 2: // not
		return len(f.Children) == 1 && !match(f.Children[0], e)
	case 3, 8: // equality / approximate
		if len(f.Children) < 2 {
			return false
		}
		attr, want := str(f.Children[0]), str(f.Children[1])
		for _, v := range attrValues(e, attr) {
			if strings.EqualFold(v, want) {
				return true
			}
		}
		return false
	case 4: // substring
		if len(f.Children) < 2 {
			return false
		}
		attr := str(f.Children[0])
		for _, v := range attrValues(e, attr) {
			lv := strings.ToLower(v)
			ok, pos := true, 0
			for _, sub := range f.Children[1].Children {
				part := strings.ToLower(string(sub.ByteValue))
				switch sub.Tag {
				case 0:
					ok = ok && strings.HasPrefix(lv, part)
					pos = len(part)
				case 1:
					i := strings.Index(lv[min(pos, len(lv)):], part)
					ok = ok && i >= 0
					if i >= 0 {
						pos += i + len(part)
					}
				case 2:
					ok = ok && strings.HasSuffix(lv, part)
				}
			}
			if ok {
				return true
			}
		}
		return false
	case 7: // var
		return len(attrValues(e, string(f.ByteValue))) > 0
	}
	return false
}

func decompile(f *ber.Packet) string {
	s, err := ldap.DecompileFilter(f)
	if err != nil {
		return "?"
	}
	return s
}
