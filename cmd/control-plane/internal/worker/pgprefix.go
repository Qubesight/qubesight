// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

// Support for a customer-defined PostgreSQL log_line_prefix (S7): the prefix can be changed on an Azure PostgreSQL flexible server; the recommended prefix also carries the program (%a) and
// client machine (%h) information:  "%m [%p] %c %q%u@%d %h app=%a "
//
// If a prefix is defined in the settings the parser uses a matcher anchored ONLY to that format; if undefined the behaviour does not change (default prefix / RDS prefix).
//
// Security: %a (application_name), %u and %d are under the client's control; a fake prefix or a fake audit record can be injected.
//   - %a can only be the LAST escape of the prefix and must be followed by a non-empty delimiter (otherwise the setting is rejected).
//   - Values are matched with narrow patterns (they cannot contain whitespace/delimiters); a line that does not fit does not match the prefix -> if it is an audit record it falls into the queue.
//   - If the "<delimiter><LEVEL>:  " marker occurs more than once after %a the split point is ambiguous: the line is treated as untrusted (queue),
//     the body is never interpreted as an event.
//   - A program name containing audit/control characters is treated as untrusted; the program name is at most 64 characters.

import (
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"
)

type pgPrefixField int

const (
	pfNone pgPrefixField = iota
	pfTime
	pfTimeMs
	pfEpoch
	pfPID
	pfSession
	pfUser
	pfDB
	pfHost
	pfHostPort
	pfApp
	pfBackend
)

type pgPrefix struct {
	src    string
	re     *regexp.Regexp
	fields []pgPrefixField
	// appDelim: the fixed text after %a (split-ambiguity check).
	appDelim string
	hasApp   bool
}

var pgLevelMarker = `(?:LOG|ERROR|FATAL|PANIC|WARNING|NOTICE|INFO|DEBUG[1-5]|STATEMENT|DETAIL|HINT|CONTEXT|LOCATION):\s`

// compilePgPrefix converts the prefix definition into a matcher.
func compilePgPrefix(p string) (*pgPrefix, error) {
	if strings.TrimSpace(p) == "" {
		return nil, errors.New("boş önek")
	}
	if len(p) > 200 {
		return nil, errors.New("önek çok uzun")
	}
	var sb strings.Builder
	sb.WriteString(`(?s)^`)
	out := &pgPrefix{src: p}
	optional := false
	lit := strings.Builder{}
	flushLit := func() {
		if lit.Len() > 0 {
			sb.WriteString(regexp.QuoteMeta(lit.String()))
			lit.Reset()
		}
	}
	escapes := 0
	appIdx := -1
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c != '%' {
			lit.WriteByte(c)
			continue
		}
		if i+1 >= len(p) {
			return nil, errors.New("önek % ile bitiyor")
		}
		i++
		e := p[i]
		if e == '%' {
			lit.WriteByte('%')
			continue
		}
		flushLit()
		escapes++
		add := func(re string, f pgPrefixField) {
			sb.WriteString(re)
			out.fields = append(out.fields, f)
		}
		switch e {
		case 'm':
			add(`(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3} [A-Za-z+\-0-9]{1,8})`, pfTimeMs)
		case 't':
			add(`(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d [A-Za-z+\-0-9]{1,8})`, pfTime)
		case 'n':
			add(`(\d{9,11}\.\d{3})`, pfEpoch)
		case 'p':
			add(`(\d{1,10})`, pfPID)
		case 'c':
			add(`([0-9a-f]{1,16}\.[0-9a-f]{1,16})`, pfSession)
		case 'u':
			add(`([A-Za-z0-9_.\-$]{0,63})`, pfUser)
		case 'd':
			add(`([A-Za-z0-9_.\-$]{0,63})`, pfDB)
		case 'h':
			add(`([A-Za-z0-9_.:\-\[\]]{0,128})`, pfHost)
		case 'r':
			add(`([A-Za-z0-9_.:\-\[\]]{0,128}(?:\(\d{1,5}\))?)`, pfHostPort)
		case 'a':
			appIdx = escapes
			add(`(.{0,64}?)`, pfApp)
			out.hasApp = true
		case 'b':
			add(`([a-z ]{0,40}?)`, pfBackend)
		case 'l', 'x':
			sb.WriteString(`\d{0,20}`)
		case 'e':
			sb.WriteString(`[0-9A-Z]{5}`)
		case 'v':
			sb.WriteString(`[0-9/]{0,24}`)
		case 'i':
			sb.WriteString(`[A-Za-z ]{0,32}?`)
		case 'Q':
			sb.WriteString(`-?\d{0,20}`)
		case 'q':
			// For sessionless processes the rest of the prefix is not written: the remaining part is an optional group.
			if optional {
				return nil, errors.New("önekte birden çok %q")
			}
			optional = true
			sb.WriteString(`(?:`)
		default:
			return nil, errors.New("desteklenmeyen önek kaçışı: %" + string(e))
		}
	}
	// %a must be the last escape; followed by a non-empty delimiter.
	if out.hasApp {
		if appIdx != escapes {
			return nil, errors.New("%a önekin son kaçışı olmalı (istemci kontrolündeki değer bölme noktasını belirsizleştirir)")
		}
		out.appDelim = lit.String()
		if out.appDelim == "" {
			return nil, errors.New("%a'dan sonra ayraç gerekli (ör. \"app=%a \")")
		}
	}
	flushLit()
	if optional {
		sb.WriteString(`)?`)
	}
	sb.WriteString(`([A-Z]+[0-9]?):\s+(.*)$`)
	re, err := regexp.Compile(sb.String())
	if err != nil {
		return nil, err
	}
	out.re = re
	return out, nil
}

type pgPrefixResult struct {
	raw         RawLog
	level, body string
	untrusted   bool
}

// parse splits the line with the prefix. ok=false: the line does not match this prefix.
func (p *pgPrefix) parse(line string) (pgPrefixResult, bool) {
	idx := p.re.FindStringSubmatchIndex(line)
	if idx == nil {
		return pgPrefixResult{}, false
	}
	var r pgPrefixResult
	n := len(p.fields)
	get := func(i int) string {
		s, e := idx[2*(i+1)], idx[2*(i+1)+1]
		if s < 0 {
			return ""
		}
		return line[s:e]
	}
	for i, f := range p.fields {
		v := get(i)
		switch f {
		case pfTime, pfTimeMs:
			if t, ok := parsePgAuditTime(v); ok {
				r.raw.SqlTimestamp = t.UTC().Format("2006-01-02 15:04:05.000")
			}
		case pfEpoch:
			if sec := parseFloatField(v); sec > 0 {
				r.raw.SqlTimestamp = time.UnixMilli(int64(sec * 1000)).UTC().Format("2006-01-02 15:04:05.000")
			}
		case pfPID:
			r.raw.ProcessId = v
			if r.raw.SessionId == "" {
				r.raw.SessionId = v
			}
		case pfSession:
			r.raw.SessionId = v
		case pfUser:
			r.raw.DbUser = v
		case pfDB:
			r.raw.DbName = v
		case pfHost, pfHostPort:
			host, port := v, ""
			if i := strings.LastIndex(v, "("); i > 0 && strings.HasSuffix(v, ")") {
				host, port = v[:i], v[i+1:len(v)-1]
			}
			if host != "" && host != "[local]" {
				r.raw.ClientHostname = host
				if pgLooksLikeIP(host) {
					r.raw.ClientIp = host
				}
				r.raw.ClientPort = port
			}
		case pfApp:
			if strings.IndexFunc(v, func(c rune) bool { return c < 0x20 || c == 0x7f }) >= 0 {
				r.untrusted = true
			}
			r.raw.SourceProgram = v
		case pfBackend:
			r.raw.Program = v
		}
	}
	r.level, r.body = get(n), get(n+1)
	if p.hasApp {
		// Split ambiguity: if "<delimiter><LEVEL>:  " occurs more than once after the start of %a the line is untrusted.
		appStart := -1
		for i, f := range p.fields {
			if f == pfApp {
				appStart = idx[2*(i+1)]
			}
		}
		if appStart >= 0 {
			marker := regexp.MustCompile(regexp.QuoteMeta(p.appDelim) + pgLevelMarker)
			if len(marker.FindAllStringIndex(line[appStart:], 2)) > 1 {
				r.untrusted = true
			}
		}
	}
	return r, true
}

func pgLooksLikeIP(s string) bool {
	if strings.Count(s, ".") == 3 {
		for _, c := range s {
			if (c < '0' || c > '9') && c != '.' {
				return false
			}
		}
		return true
	}
	return strings.Contains(s, ":") && !strings.ContainsAny(s, "gGhHzZ")
}

// The configured prefix: SlowlogSettings.PGLogLinePrefix (Settings -> Stream Sources). Its compiled form is cached.
var pgPrefixCache struct {
	mu  sync.Mutex
	src string
	p   *pgPrefix
	err error
}

// configuredPgPrefix returns the configured prefix (nil if undefined or invalid).
func configuredPgPrefix() *pgPrefix {
	src := strings.TrimSpace(CurrentSlowlogSettings().PGLogLinePrefix)
	if src == "" {
		return nil
	}
	pgPrefixCache.mu.Lock()
	defer pgPrefixCache.mu.Unlock()
	if pgPrefixCache.src != src {
		pgPrefixCache.src = src
		pgPrefixCache.p, pgPrefixCache.err = compilePgPrefix(CurrentSlowlogSettings().PGLogLinePrefix)
	}
	return pgPrefixCache.p
}

// ValidatePgLogLinePrefix: the validation the API uses when saving the setting.
func ValidatePgLogLinePrefix(p string) error {
	if strings.TrimSpace(p) == "" {
		return nil
	}
	_, err := compilePgPrefix(p)
	return err
}
