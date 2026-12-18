// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/ingestallow"
)

// A minimal UDP listener that accepts the SNMP traps (v1 / v2c) sent by the Guardium alerter's
// "Notification by SNMP using LEEF message template" action. To avoid adding an external dependency the BER/DER parsing
// is done by hand. The LEEF lines in the trap varbinds (in OCTET STRING values) are
// extracted and forwarded to the Vector syslog TCP input; from there the existing LEEF parse ->
// Kafka -> worker pipeline writes to global_db_activity_logs.

const (
	tagInteger     = 0x02
	tagOctetString = 0x04
	tagNull        = 0x05
	tagOID         = 0x06
	tagSequence    = 0x30
	tagSNMPv1Trap  = 0xa4 // Trap-PDU (v1)
	tagSNMPv2Trap  = 0xa7 // SNMPv2-Trap-PDU
)

// RawPacketEntry is the data structure that transparently stores every raw UDP packet that arrives from the network (whether or not it was parsed). The v1/v2c community is a secret: it is not kept in the record, its bytes are turned into "*" in the hex/ASCII dump (maskCommunity).
type RawPacketEntry struct {
	ID         string    `json:"id"`
	Timestamp  time.Time `json:"timestamp"`
	SourceIP   string    `json:"source_ip"`
	Length     int       `json:"length"`
	SNMPVer    string    `json:"snmp_version,omitempty"` // "v1 / v2c", "v3 (USM)", "bilinmeyen"
	Status     string    `json:"status"`                 // "leef_forwarded", "no_leef", "bad_packet", "community_mismatch", "source_not_allowed", "forward_error"
	StatusText string    `json:"status_text"`
	// StatusTextEN / ErrorEN: for the English UI (i18n rule: _en). Empty in old records; the UI then shows the Turkish.
	StatusTextEN string   `json:"status_text_en,omitempty"`
	Error        string   `json:"error,omitempty"`
	ErrorEN      string   `json:"error_en,omitempty"`
	HexDump      string   `json:"hex_dump"`
	RawASCII     string   `json:"raw_ascii"`
	LeefLines    []string `json:"leef_lines,omitempty"`
}

type Server struct {
	addr      string       // udp listen address (e.g. 0.0.0.0:162)
	community atomic.Value // string: the expected community ("" = accept all); changes at run time with SetCommunity
	forward   string       // Vector syslog TCP adresi
	conn      *net.UDPConn
	v3cfg     atomic.Value // V3Config (SNMPv3 USM; disabled if not set)

	running    atomic.Bool
	trapsTotal atomic.Uint64
	leefSent   atomic.Uint64 // ALL events forwarded to Vector (LEEF, JSON or labeled text converted to LEEF); the name is left over from the old LEEF-only period
	jsonSent   atomic.Uint64 // those of them in JSON format
	noLeef     atomic.Uint64 // traps that contain no event text
	badPacket  atomic.Uint64
	dropped    atomic.Uint64 // packets dropped because the processing queue was full (trap flood)
	lastTrapAt atomic.Value  // time.Time
	lastAgent  atomic.Value  // string (version@ip: "v1/v2c@..." or "v3@..."; the community is not written)
	lastError  atomic.Value  // string
	startedAt  time.Time

	// Packets coming from outside (other than the local loop): the answer to the question "can Guardium reach QubeSight". The self-test trap (127.0.0.1)
	// does not affect this: the test verifies only the path inside QubeSight, not reachability over the network.
	externalPackets    atomic.Uint64
	lastExternalAt     atomic.Value // time.Time
	lastExternalSource atomic.Value // string (ip)

	rawMu      sync.RWMutex
	rawPackets []RawPacketEntry
	maxPackets int

	// Source IP allow list and the internal forwarding token (allowlist.go).
	allow allowState
}

// SetCommunity updates the expected v1/v2c community at run time (the SNMP setting in PostgreSQL: it must be the same as the value entered in the UI and
// applied to Guardium).
func (s *Server) SetCommunity(c string) { s.community.Store(c) }

func (s *Server) getCommunity() string {
	c, _ := s.community.Load().(string)
	return c
}

// SetV3Config updates the SNMPv3 USM parameters at run time.
func (s *Server) SetV3Config(cfg V3Config) { s.v3cfg.Store(cfg) }

func (s *Server) getV3Config() V3Config {
	if v, ok := s.v3cfg.Load().(V3Config); ok {
		return v
	}
	return V3Config{}
}

// DefaultCommunity is the product's built-in v1/v2c community (publicly known in open source, not secret): it is accepted only while SNMPv3 is off and no other community
// has been set; while v3 is on it does not by itself enable v1/v2c.
const DefaultCommunity = "qubesight"

func New(addr string, community string, forward string) *Server {
	s := &Server{
		addr:       addr,
		forward:    forward,
		maxPackets: 100,
	}
	s.community.Store(community)
	return s
}

func (s *Server) Start() error {
	addr, err := net.ResolveUDPAddr("udp", s.addr)
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return err
	}
	s.conn = conn
	s.running.Store(true)
	s.startedAt = time.Now()
	go s.readLoop()
	log.Printf("[snmpd] Guardium LEEF SNMP trap listener started (%s, community %s -> vector %s)", s.addr, communityState(s.getCommunity()), s.forward)
	return nil
}

func (s *Server) Stop() {
	s.running.Store(false)
	if s.conn != nil {
		_ = s.conn.Close()
	}
}

func (s *Server) IsRunning() bool {
	return s.running.Load()
}

// packetWorkers / packetQueueSize: a fixed number of goroutines that process packets and the bounded queue in front of them. Previously a separate goroutine (and a separate TCP connection to Vector)
// was opened for every UDP packet: in a trap flood and when Vector was slow, goroutines and memory would grow without bound.
const (
	packetWorkers   = 8
	packetQueueSize = 1024
)

type udpPacket struct {
	data []byte
	src  *net.UDPAddr
}

func (s *Server) readLoop() {
	queue := make(chan udpPacket, packetQueueSize)
	var wg sync.WaitGroup
	for i := 0; i < packetWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range queue {
				s.handlePacket(p.data, p.src)
			}
		}()
	}
	defer func() {
		close(queue)
		wg.Wait()
	}()
	buf := make([]byte, 65535)
	for s.running.Load() {
		n, src, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			if s.running.Load() {
				log.Printf("[snmpd] read error: %v", err)
				time.Sleep(500 * time.Millisecond)
			}
			continue
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		select {
		case queue <- udpPacket{data: pkt, src: src}:
		default:
			// Queue full: the packet is dropped and counted (dropped_packets on screen); the read loop is not blocked.
			if s.dropped.Add(1)%1000 == 1 {
				log.Printf("[snmpd] processing queue is full: dropping packets (total %d)", s.dropped.Load())
			}
		}
	}
}

func (s *Server) addRawPacket(p RawPacketEntry) {
	s.rawMu.Lock()
	defer s.rawMu.Unlock()
	s.rawPackets = append(s.rawPackets, p)
	if len(s.rawPackets) > s.maxPackets {
		s.rawPackets = s.rawPackets[len(s.rawPackets)-s.maxPackets:]
	}
}

// GetRawPackets returns the most recent raw packets ordered from newest to oldest.
func (s *Server) GetRawPackets(limit int) []RawPacketEntry {
	s.rawMu.RLock()
	defer s.rawMu.RUnlock()
	if limit <= 0 || limit > len(s.rawPackets) {
		limit = len(s.rawPackets)
	}
	res := make([]RawPacketEntry, 0, limit)
	for i := len(s.rawPackets) - 1; i >= 0 && len(res) < limit; i-- {
		res = append(res, s.rawPackets[i])
	}
	return res
}

// communityState is the description of the community that can be shown in the log and status: the value itself is never written (SEC-02 R2).
func communityState(c string) string {
	switch c {
	case "":
		return "tanımsız (doğrulama devre dışı)"
	case DefaultCommunity:
		return "ürün varsayılanı"
	}
	return "ayarlı"
}

// tlvHeader reads the BER TLV header (tag, header length, content length); it does not require the content to be present in the buffer (a truncated packet is read too).
func tlvHeader(b []byte) (tag byte, hdr, length int, ok bool) {
	if len(b) < 2 {
		return 0, 0, 0, false
	}
	l := int(b[1])
	hdr = 2
	if l&0x80 != 0 {
		n := l & 0x7f
		if n == 0 || n > 4 || len(b) < 2+n {
			return 0, 0, 0, false
		}
		l = 0
		for i := 0; i < n; i++ {
			l = l<<8 | int(b[2+i])
		}
		hdr += n
	}
	return b[0], hdr, l, true
}

// maskCommunity returns a COPY of the packet with the v1/v2c community bytes turned into "*" (for the raw packet dump and the log). Only the header is read: even if the packet is truncated or what follows
// is corrupt (a packet that cannot be parsed, a rejected packet) the community is found. The length does not change; the BER structure and payload appear in the dump as they are. A v3 packet has no community.
func maskCommunity(pkt []byte) []byte {
	out := append([]byte(nil), pkt...)
	tag, hdr, _, ok := tlvHeader(out)
	if !ok || tag != tagSequence {
		return out
	}
	off := hdr
	tag, hdr, l, ok := tlvHeader(out[off:])
	if !ok || tag != tagInteger || off+hdr+l > len(out) {
		return out
	}
	off += hdr + l
	tag, hdr, l, ok = tlvHeader(out[off:])
	if !ok || tag != tagOctetString {
		return out
	}
	for i := off + hdr; i < off+hdr+l && i < len(out); i++ {
		out[i] = '*'
	}
	return out
}

func toPrintableASCII(b []byte) string {
	var sb strings.Builder
	for _, c := range b {
		if c >= 32 && c <= 126 {
			sb.WriteByte(c)
		} else if c == '\n' || c == '\r' || c == '\t' {
			sb.WriteByte(' ')
		} else {
			sb.WriteByte('.')
		}
	}
	return sb.String()
}

func extractRawLEEF(pkt []byte) []string {
	var lines []string
	idx := 0
	for {
		pos := bytes.Index(pkt[idx:], []byte("LEEF:"))
		if pos == -1 {
			break
		}
		start := idx + pos
		end := bytes.IndexByte(pkt[start:], 0x00)
		var line string
		if end != -1 {
			line = string(pkt[start : start+end])
			idx = start + end + 1
		} else {
			line = string(pkt[start:])
			idx = len(pkt)
		}
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "LEEF:") {
			lines = append(lines, line)
		}
	}
	return lines
}

func (s *Server) handlePacket(pkt []byte, src *net.UDPAddr) {
	packetID := fmt.Sprintf("pkt-%d-%d", time.Now().UnixNano(), len(pkt))
	// When the allow list is "enforce" a packet from a source not in the list is not parsed at all (even before the community/USM check).
	if !s.sourceAllowed(src) {
		s.rejectSource(pkt, src, packetID)
		return
	}
	shown := maskCommunity(pkt) // the copy shown on screen and in the log: community bytes are "*"
	hexDump := hex.Dump(shown)
	rawASCII := toPrintableASCII(shown)

	log.Printf("[snmpd] packet received: %s (%d bytes)", src.String(), len(pkt))
	if len(pkt) > 0 && isExternalSource(src) {
		s.externalPackets.Add(1)
		s.lastExternalAt.Store(time.Now())
		s.lastExternalSource.Store(src.IP.String())
	}

	if len(pkt) == 0 {
		entry := RawPacketEntry{
			ID:           packetID,
			Timestamp:    time.Now(),
			SourceIP:     src.String(),
			Length:       0,
			SNMPVer:      "Test Probu",
			Status:       "probe_ok",
			StatusText:   "Bağlantı Test Probu (0 Bayt)",
			StatusTextEN: "Connection test probe (0 bytes)",
		}
		s.addRawPacket(entry)
		log.Printf("[snmpd] connection test probe received: %s (0 bytes)", src.String())
		return
	}

	community, isV3, leef, err := s.parseAny(pkt)

	entry := RawPacketEntry{
		ID:        packetID,
		Timestamp: time.Now(),
		SourceIP:  src.String(),
		Length:    len(pkt),
		HexDump:   hexDump,
		RawASCII:  rawASCII,
	}

	if isV3 {
		entry.SNMPVer = "v3 (USM)"
	} else if community != "" {
		entry.SNMPVer = "v1 / v2c"
	} else {
		entry.SNMPVer = "bilinmeyen"
	}

	// If the ASN.1 parse failed, try to recover by checking whether there is LEEF: in the raw bytes
	var recoveredFrom error // the actual parse error of the recovered packet (e.g. a rejected v3 security level); shown in the rejection record
	if err != nil && bytes.Contains(pkt, []byte("LEEF:")) {
		extracted := extractRawLEEF(pkt)
		if len(extracted) > 0 {
			leef = make([]string, 0, len(extracted))
			for _, l := range extracted {
				leef = append(leef, flattenLine(l))
			}
			log.Printf("[snmpd] despite an ASN.1 error (%v), %d LEEF lines were recovered from the raw bytes!", err, len(leef))
			recoveredFrom = err
			err = nil
			if entry.SNMPVer == "bilinmeyen" {
				entry.SNMPVer = "raw-leef-recovered"
			}
		}
	}

	if err != nil {
		s.badPacket.Add(1)
		s.lastError.Store(err.Error())
		entry.Status = "bad_packet"
		entry.StatusText = "Ayrıştırma Hatası"
		entry.StatusTextEN = "Parse error"
		entry.Error = err.Error()
		s.addRawPacket(entry)

		dumpLen := min(len(pkt), 64)
		log.Printf("[snmpd] packet parse error (%s, %d bytes): %v | hex: %x", src.String(), len(pkt), err, shown[:dumpLen])
		return
	}

	// The community of a recovered packet (one that cannot be decoded as ASN.1) cannot be read: since it cannot be authenticated it is NOT ACCEPTED while a community is defined (otherwise anyone on the network could
	// inject an event into the audit record with a UDP packet containing
	// "LEEF:"); if the community is empty (verification disabled) it is accepted.
	// A v3 packet was verified with USM (user/authentication); only parseAny's separate flag tells this. The community of a v1/v2c packet
	// is always checked (previously a v1/v2c packet whose community text was exactly "v3" skipped the check).
	// While SNMPv3 is on, a v1/v2c packet (including raw LEEF recovered) is accepted only if the operator has explicitly set a community (AcceptV1V2C); otherwise
	// v3's authentication could be bypassed with a v2c packet sent with the product's publicly known default community.
	if v3 := s.getV3Config(); !isV3 && v3.Enabled && (!v3.AcceptV1V2C || s.getCommunity() == "") {
		s.badPacket.Add(1)
		errStr := "SNMPv3 etkin: v1/v2c trap'i kabul edilmez (v3 ile birlikte kabul edilecek bir community açıkça belirlenmemiş)"
		errStrEN := "SNMPv3 is enabled: v1/v2c traps are not accepted (no community was explicitly set to be accepted alongside v3)"
		if recoveredFrom != nil {
			errStr = fmt.Sprintf("SNMPv3 etkin: paket doğrulanamadı (%v)", recoveredFrom)
			errStrEN = fmt.Sprintf("SNMPv3 is enabled: the packet could not be verified (%v)", recoveredFrom)
		}
		s.lastError.Store(errStr)
		entry.Status = "community_mismatch"
		entry.StatusText = "SNMPv3 Etkin: Paket Reddedildi"
		entry.StatusTextEN = "SNMPv3 enabled: packet rejected"
		entry.Error = errStr
		entry.ErrorEN = errStrEN
		s.addRawPacket(entry)

		log.Printf("[snmpd] packet rejected (%s): %s", src.String(), errStr)
		return
	}
	if want := s.getCommunity(); !isV3 && want != "" && community != want {
		s.badPacket.Add(1)
		// The incoming value is not written: a community entered wrongly or another system's community is also a secret (the status, raw packets and log are open to every role that reaches these endpoints).
		errStr := fmt.Sprintf("community uyuşmazlığı (gelen değer kayıtlı community ile aynı değil; %d karakter)", len(community))
		s.lastError.Store(errStr)
		entry.Status = "community_mismatch"
		entry.StatusText = "Community Uyuşmazlığı"
		entry.StatusTextEN = "Community mismatch"
		entry.Error = errStr
		entry.ErrorEN = fmt.Sprintf("community mismatch (the received value differs from the stored community; %d characters)", len(community))
		s.addRawPacket(entry)

		log.Printf("[snmpd] community mismatch (%s): received %d characters, not the same as the stored community", src.String(), len(community))
		return
	}

	s.trapsTotal.Add(1)
	s.lastTrapAt.Store(time.Now())
	agent := "v1/v2c"
	if isV3 {
		agent = "v3"
	}
	s.lastAgent.Store(fmt.Sprintf("%s@%s", agent, src.IP))
	log.Printf("[snmpd] valid trap received: %s (%s, %d events)", src.String(), agent, len(leef))

	if len(leef) == 0 {
		s.noLeef.Add(1)
		entry.Status = "no_leef"
		entry.StatusText = "Trap Alındı (Olay Metni Yok)"
		entry.StatusTextEN = "Trap received (no event text)"
		s.addRawPacket(entry)
		return
	}

	leef = normalizeEventLines(leef, src.IP, time.Now())
	entry.LeefLines = leef
	if err := s.forwardEvents(leef); err != nil {
		s.lastError.Store(err.Error())
		entry.Status = "forward_error"
		entry.StatusText = "Vector İletim Hatası"
		entry.StatusTextEN = "Vector forwarding error"
		entry.Error = err.Error()
		s.addRawPacket(entry)

		log.Printf("[snmpd] forwarding to Vector failed: %v", err)
		return
	}

	s.leefSent.Add(uint64(len(leef)))
	if r := s.allow.seen.Load(); r != nil && isExternalSource(src) {
		r.Accept(ingestallow.TransportSNMP, src.IP.String(), int64(len(leef)), time.Now())
	}
	for _, l := range leef {
		if strings.HasPrefix(l, "{") {
			s.jsonSent.Add(1)
		}
	}
	entry.Status = "leef_forwarded"
	entry.StatusText = "Olay Ayrıştırıldı ve İletildi"
	entry.StatusTextEN = "Event parsed and forwarded"
	s.addRawPacket(entry)

	log.Printf("[snmpd] %d events forwarded to Vector (%s@%s)", len(leef), agent, src.IP)
}

// The Guardium template is written by the user: the local time key can be devTime, time, receiptTime, SQLTimestamp (including underscored/lowercase spellings). The value is "YYYY-MM-DD hh:mm:ss"
// (with ".mmm" if alert_timestamp_unit is milliseconds).
var (
	leefTimeRE = regexp.MustCompile(`(?i)\|(?:dev_?time|time|receipt_?time|sql_?timestamp)=([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2})(\.[0-9]+)?(?:\||$)`)
	jsonTimeRE = regexp.MustCompile(`(?i)"(?:dev_?time|time|receipt_?time|sql_?timestamp)"\s*:\s*"([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2})(\.[0-9]+)?"`)
)

// Reserved keys QubeSight adds to the event. So that they do not collide with variables in the Guardium template ("%%SenderIP" is the S-TAP host, whereas this is the unit that sent the trap)
// names with a "qs" prefix are used, and they are added at the START of the event, NOT the end: Guardium prints variables without escaping, so text determined by the client such as SQL/program name
// could contain "|key=value" and imitate a key sitting at the end (the event time, the sender). Vector uses the FIRST value for a duplicate key; since the reserved keys
// are always first, imitations are ineffective. qsTimeSource is ALWAYS written (devtime | received | none): when "none", a qsTimeUtc seen later is not trusted.
const (
	keySender = "qsSenderIP"
	keySource = "qsTimeSource"
	keyUTC    = "qsTimeUtc"
	keyOffset = "qsTimeOffsetMin"
	// qsEventKind is written on EVERY event: "alert" only for events where the listener converted a labeled correlation alert, "event" for the others. When Vector decides whether an event is an alert
	// it looks at this marker, not at keys (alertName=...) that can also be written in client text; an imitation arriving later is ineffective by the first-value rule.
	keyKind = "qsEventKind"
)

const (
	maxDevTimeOffset = 14 * time.Hour   // real time zones UTC-12 ... UTC+14
	devTimeOffsetGap = 30 * time.Minute // the offset is assumed to be a multiple of 30 minutes (45-minute zones such as UTC+5:45 are not supported)
	devTimeTolerance = 6 * time.Minute  // if the deviation remaining after rounding (delay + unit clock drift) is larger than this the offset is NOT TRUSTED
)

// devTimeOffset subtracts Guardium devTime's (the unit's LOCAL time; LEEF has no time zone) difference from UTC from the receipt time. The trap is sent at the event moment (at
// the latest the alerter polling interval later); so reading devTime as UTC and comparing it with the receipt time gives the time zone difference.
// The difference is rounded to 30 minutes. If the deviation left after rounding is above the tolerance (a very late / resent trap, the unit clock has drifted) or
// the offset is unrealistic there is a risk of choosing the WRONG offset: ok=false is returned.
func devTimeOffset(devTime string, recvAt time.Time) (offset time.Duration, utc time.Time, ok bool) {
	t, err := time.ParseInLocation("2006-01-02 15:04:05", devTime, time.UTC) // local wall clock, labeled UTC for now
	if err != nil {
		return 0, time.Time{}, false
	}
	diff := t.Sub(recvAt.UTC())
	offset = (diff / devTimeOffsetGap) * devTimeOffsetGap
	if rem := diff - offset; rem >= devTimeOffsetGap/2 {
		offset += devTimeOffsetGap
	} else if rem <= -devTimeOffsetGap/2 {
		offset -= devTimeOffsetGap
	}
	if offset > maxDevTimeOffset || offset < -maxDevTimeOffset {
		return 0, time.Time{}, false
	}
	if dev := diff - offset; dev > devTimeTolerance || dev < -devTimeTolerance {
		return 0, time.Time{}, false
	}
	return offset, t.Add(-offset), true
}

// Exact time anchors: Guardium's full template also carries the event moment as UTC epoch ms (%%receiptTimeMills, the same moment as devTime) and gives the session start both as local
// (%%sessionStart) and as epoch ms (%%sessionStartMills = "start"). When these are present the time zone difference is not estimated, it is computed; however late
// the trap is, the event time is correct (lab 2026-10-22: a trap delayed 6.5 min had fallen to the receipt time with the estimate).
var (
	leefReceiptMsRE  = regexp.MustCompile(`(?i)\|receipt_?time_?mills=([0-9]{12,14})(?:\||$)`)
	leefSessStartRE  = regexp.MustCompile(`(?i)\|session_?start=([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.[0-9]+)?(?:\||$)`)
	leefSessMsRE     = regexp.MustCompile(`(?i)\|(?:start|session_?start_?mills)=([0-9]{12,14})(?:\||$)`)
	jsonReceiptMsRE  = regexp.MustCompile(`(?i)"receipt_?time_?mills"\s*:\s*"?([0-9]{12,14})"?\s*[,}]`)
	jsonSessStartRE  = regexp.MustCompile(`(?i)"session_?start"\s*:\s*"([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.[0-9]+)?"`)
	jsonSessMsRE     = regexp.MustCompile(`(?i)"(?:start|session_?start_?mills)"\s*:\s*"?([0-9]{12,14})"?\s*[,}]`)
	leefClientTextRE = regexp.MustCompile(`(?i)\|(?:db_?user|usr_?name|os_?user|source_?program|sql_?no_?value|sql|sql_?string|current_?db_?user|end_?user)=`)
	jsonClientTextRE = regexp.MustCompile(`(?i)"(?:db_?user|usr_?name|os_?user|source_?program|sql_?no_?value|sql|sql_?string|current_?db_?user|end_?user)"\s*:`)
)

// timeAnchors are the exact time anchors in the line (0/"" means absent).
type timeAnchors struct {
	receiptMs int64  // event moment, UTC epoch ms
	sessLocal string // session start, the unit's local time
	sessMs    int64  // session start, UTC epoch ms
}

// anchorsOf accepts the anchors only if they come BEFORE the first field the client can write (dbUser, SQL ...): Guardium prints variables without escaping, a
// "|receiptTimeMills=..." written inside the SQL must not be able to shift the event time (the same rule for devTime: the time keys are at the start of the template).
func anchorsOf(l string, json bool) timeAnchors {
	res, sl, sm, ct := leefReceiptMsRE, leefSessStartRE, leefSessMsRE, leefClientTextRE
	if json {
		res, sl, sm, ct = jsonReceiptMsRE, jsonSessStartRE, jsonSessMsRE, jsonClientTextRE
	}
	limit := len(l)
	if loc := ct.FindStringIndex(l); loc != nil {
		limit = loc[0]
	}
	var a timeAnchors
	if m := res.FindStringSubmatchIndex(l); m != nil && m[0] < limit {
		a.receiptMs, _ = strconv.ParseInt(l[m[2]:m[3]], 10, 64)
	}
	if m := sl.FindStringSubmatchIndex(l); m != nil && m[0] < limit {
		a.sessLocal = l[m[2]:m[3]]
	}
	if m := sm.FindStringSubmatchIndex(l); m != nil && m[0] < limit {
		a.sessMs, _ = strconv.ParseInt(l[m[2]:m[3]], 10, 64)
	}
	return a
}

const (
	anchorOffsetGap  = 15 * time.Minute // real time zones are multiples of 15 minutes (including UTC+5:45)
	anchorResidual   = 2 * time.Second  // local and epoch values give the same moment; the rounding margin
	anchorMaxPastAge = 24 * time.Hour   // a trap reporting a moment this much older than receipt (a resend) is accepted; an older one and a moment in the future are rejected
)

// exactOffset computes the time zone difference from the local and UTC values of the same moment; ok=false if it is not a multiple of 15 minutes or is unrealistic.
func exactOffset(local string, utcMs int64) (time.Duration, bool) {
	t, err := time.ParseInLocation("2006-01-02 15:04:05", local, time.UTC)
	if err != nil || utcMs <= 0 {
		return 0, false
	}
	diff := t.Sub(time.UnixMilli(utcMs).UTC().Truncate(time.Second))
	off := ((diff + anchorOffsetGap/2) / anchorOffsetGap) * anchorOffsetGap
	if diff < 0 {
		off = ((diff - anchorOffsetGap/2) / anchorOffsetGap) * anchorOffsetGap
	}
	if r := diff - off; r > anchorResidual || r < -anchorResidual || off > maxDevTimeOffset || off < -maxDevTimeOffset {
		return 0, false
	}
	return off, true
}

// anchoredStamp produces the exact event time with the anchors. Order: (1) receiptTimeMills (if consistent with devTime, the offset from it too); (2) the offset from the session start's local/epoch
// pair -> devTime is converted. The event moment cannot be after receipt (a 1-minute clock margin) or older than 24 hours.
func anchoredStamp(devTime, frac string, a timeAnchors, recvAt time.Time) (utc string, offsetMin int, ok bool) {
	plausible := func(t time.Time) bool {
		return !t.After(recvAt.Add(time.Minute)) && recvAt.Sub(t) <= anchorMaxPastAge
	}
	if a.receiptMs > 0 {
		if off, good := exactOffset(devTime, a.receiptMs); good {
			t := time.UnixMilli(a.receiptMs).UTC()
			if plausible(t) {
				ms := ""
				if frac != "" || t.Nanosecond() != 0 {
					ms = fmt.Sprintf(".%03d", t.Nanosecond()/int(time.Millisecond))
				}
				return t.Format("2006-01-02 15:04:05") + ms, int(off / time.Minute), true
			}
		}
	}
	if a.sessLocal != "" && a.sessMs > 0 {
		if off, good := exactOffset(a.sessLocal, a.sessMs); good {
			if lt, err := time.ParseInLocation("2006-01-02 15:04:05", devTime, time.UTC); err == nil {
				t := lt.Add(-off)
				if plausible(t) {
					return t.Format("2006-01-02 15:04:05") + frac, int(off / time.Minute), true
				}
			}
		}
	}
	return "", 0, false
}

// utcStamp produces the event time as UTC from the devTime text: from the exact anchor if there is one, otherwise devTime is converted if the offset can be reliably derived from the receipt time,
// else the receipt time is written. source: "devtime" | "received" | "none" (no time key or it could not be parsed).
func utcStamp(devTime, frac string, a timeAnchors, recvAt time.Time) (utc string, offsetMin int, source string) {
	if u, off, ok := anchoredStamp(devTime, frac, a, recvAt); ok {
		return u, off, "devtime"
	}
	if offset, t, good := devTimeOffset(devTime, recvAt); good {
		return t.Format("2006-01-02 15:04:05") + frac, int(offset / time.Minute), "devtime"
	}
	if _, err := time.Parse("2006-01-02 15:04:05", devTime); err == nil {
		return recvAt.UTC().Format("2006-01-02 15:04:05"), 0, "received"
	}
	return "", 0, "none"
}

// reservedBlock produces, in order, the reserved keys (key, value) to be added to the start of the event. m: the event's first time key match (nil if none). kind: the qsEventKind value
// (event | alert).
func reservedBlock(sender net.IP, m []string, a timeAnchors, recvAt time.Time, kind string) [][2]string {
	ip := ""
	if sender != nil && !sender.IsUnspecified() {
		ip = sender.String()
	}
	out := [][2]string{{keySender, ip}}
	source, utc, off := "none", "", 0
	if m != nil {
		var s string
		utc, off, s = utcStamp(m[1], m[2], a, recvAt)
		source = s
	}
	out = append(out, [2]string{keySource, source})
	if source != "none" {
		out = append(out, [2]string{keyUTC, utc})
		if source == "devtime" {
			out = append(out, [2]string{keyOffset, fmt.Sprint(off)})
		}
	}
	out = append(out, [2]string{keyKind, kind})
	return out
}

// normalizeEventLines adds the information QubeSight knows to every event line extracted from the trap (the original fields are not touched). What is added is put at the START of the event (see keySender):
//
//	qsSenderIP        the Guardium unit that sent the trap
//	qsTimeSource      devtime | received | none
//	qsTimeUtc         event time, UTC (Vector uses this as sql_timestamp; not written if source=none)
//	qsTimeOffsetMin   time zone difference applied to devTime (minutes; only source=devtime)
//
// In LEEF it is written at the START of the extension, i.e. right after the fifth "|" of the header ("LEEF:...|event|qsSenderIP=...|qsTimeSource=...|qsEventKind=event|ruleID=..."; even if the event name
// contains a "key=" such as "Level=High" the header is not touched), in JSON right after the opening "{". If the offset cannot be reliably
// derived (see devTimeOffset) the receipt time is written as the event time: since the trap is sent at the event moment the error is only the delay (seconds); leaving devTime as it is
// would shift all events by the time zone difference. If there is no time key qsTimeSource=none is written (Vector uses the receipt moment).
//
// Lines COME FROM THE NETWORK: the block is ALWAYS written, even if the line itself has qs* keys at its start (SEC-02 R2: previously a line whose extension started with "qsSenderIP=" was treated as "already
// normalized" and passed as is; a forged line coming out of the client's SQL determined the sender/time/kind values itself). qsEventKind=alert is written only for a labeled alert the
// listener converted itself (listenerAlertMark); every other line is an event.
func normalizeEventLines(lines []string, sender net.IP, recvAt time.Time) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		kind := "event"
		if rest, ok := strings.CutPrefix(l, listenerAlertMark); ok {
			l, kind = rest, "alert"
		}
		l = strings.TrimRight(l, " \t\r\n")
		if strings.HasPrefix(l, "{") {
			out[i] = normalizeJSONLine(l, sender, recvAt)
			continue
		}
		start := leefExtensionStart(l)
		if start < 0 || start >= len(l) {
			out[i] = l // no LEEF extension
			continue
		}
		var parts []string
		for _, kv := range reservedBlock(sender, leefTimeRE.FindStringSubmatch(l), anchorsOf(l, false), recvAt, kind) {
			parts = append(parts, kv[0]+"="+kv[1])
		}
		out[i] = l[:start] + strings.Join(parts, "|") + "|" + l[start:]
	}
	return out
}

func normalizeJSONLine(l string, sender net.IP, recvAt time.Time) string {
	if !strings.HasSuffix(l, "}") {
		return l // truncated object (extractAlertEvents does not count it as an event; it does not reach here)
	}
	var parts []string
	for _, kv := range reservedBlock(sender, jsonTimeRE.FindStringSubmatch(l), anchorsOf(l, true), recvAt, "event") {
		parts = append(parts, `"`+kv[0]+`":"`+kv[1]+`"`)
	}
	rest := strings.TrimSpace(l[1:])
	sep := ","
	if rest == "}" {
		sep = ""
	}
	return "{" + strings.Join(parts, ",") + sep + rest
}

// isExternalSource says that the packet came from the network, not from QubeSight's own machine (other than the local loop and the unspecified address).
func isExternalSource(src *net.UDPAddr) bool {
	return src != nil && src.IP != nil && !src.IP.IsLoopback() && !src.IP.IsUnspecified()
}

// forwardEvents forwards the event lines (LEEF or JSON) line by line to the Vector TCP input.
func (s *Server) forwardEvents(lines []string) error {
	conn, err := net.DialTimeout("tcp", s.forward, 10*time.Second)
	if err != nil {
		return fmt.Errorf("vector %s: %w", s.forward, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	tok := s.forwardToken()
	for _, l := range lines {
		if _, err := fmt.Fprintln(conn, ingestallow.PrefixLine(tok, l)); err != nil {
			return err
		}
	}
	return nil
}

// SendSelfTest sends a sample trap packet to the listener (end-to-end test).
func (s *Server) SendSelfTest(pkt []byte) error {
	if !s.running.Load() {
		return fmt.Errorf("dinleyici çalışmıyor")
	}
	addr, err := net.ResolveUDPAddr("udp", s.addr)
	if err != nil {
		return err
	}
	conn, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write(pkt)
	return err
}

// parseAny tries the packet first as v1/v2c; if the version is 3 it falls to the v3 (USM) path. isV3 is true only for a v3 packet verified with USM
// (the community text in a v1/v2c packet is free text chosen by the sender and cannot be used as version information).
func (s *Server) parseAny(pkt []byte) (community string, isV3 bool, leef []string, err error) {
	community, leef, err = ParseTrap(pkt)
	if err == nil {
		return community, false, leef, nil
	}
	cfg := s.getV3Config()
	if !cfg.Enabled {
		return "", false, nil, err
	}
	leef, v3err := cfg.ParseV3Trap(pkt)
	if v3err != nil {
		return "", false, nil, fmt.Errorf("v1/v2c: %v | v3: %v", err, v3err)
	}
	return "", true, leef, nil
}

// Stats returns the listener status.
func (s *Server) Stats() map[string]interface{} {
	lastAt, _ := s.lastTrapAt.Load().(time.Time)
	lastAgent, _ := s.lastAgent.Load().(string)
	lastErr, _ := s.lastError.Load().(string)
	lastAtStr := ""
	if !lastAt.IsZero() {
		lastAtStr = lastAt.Format(time.RFC3339)
	}
	lastExtAt, _ := s.lastExternalAt.Load().(time.Time)
	lastExternalSource, _ := s.lastExternalSource.Load().(string)
	lastExternalAtStr := ""
	if !lastExtAt.IsZero() {
		lastExternalAtStr = lastExtAt.Format(time.RFC3339)
	}
	startedAtStr := ""
	if !s.startedAt.IsZero() {
		startedAtStr = s.startedAt.Format(time.RFC3339)
	}
	v3 := s.getV3Config()
	out := map[string]interface{}{
		"running":         s.running.Load(),
		"listen_addr":     s.addr,
		"community_set":   s.getCommunity() != "", // the value itself is not given (SEC-02 R2): analyst/dba/auditor also reach this endpoint
		"forward_addr":    s.forward,
		"v3_enabled":      v3.Enabled,
		"v3_user":         v3.User,
		"v3_auth":         v3.AuthProto,
		"v3_priv":         v3.PrivProto,
		"traps_total":     s.trapsTotal.Load(),
		"leef_forwarded":  s.leefSent.Load(),
		"json_forwarded":  s.jsonSent.Load(),
		"traps_no_leef":   s.noLeef.Load(),
		"bad_packets":     s.badPacket.Load(),
		"dropped_packets": s.dropped.Load(),
		"last_trap_at":    lastAtStr,
		"last_agent":      lastAgent,
		"last_error":      lastErr,
		// Packets coming from the network (other than 127.0.0.1); empty/0: nothing has yet reached us from Guardium.
		"external_packets_total": s.externalPackets.Load(),
		"last_external_at":       lastExternalAtStr,
		"last_external_source":   lastExternalSource,
		// The counters are kept in memory and reset when the listener (worker) restarts: the screen shows "since this time".
		"started_at": startedAtStr,
	}
	// Source IP allow list: mode, number of entries, number of rejected packets and the last rejected source.
	for k, v := range s.allowStats() {
		out[k] = v
	}
	return out
}

// ParseTrap parses an SNMP v1/v2c message; it returns the community and the LEEF
// lines. The LEEF text is in the OCTET STRING values in the trap varbinds.
func ParseTrap(pkt []byte) (string, []string, error) {
	msg, rest, err := readTLV(pkt)
	if err != nil {
		return "", nil, fmt.Errorf("mesaj TLV: %w", err)
	}
	if len(rest) > 0 || msg.tag != tagSequence {
		return "", nil, fmt.Errorf("üst düzey SEQUENCE bekleniyordu")
	}
	fields, err := parseChildren(msg.content)
	if err != nil || len(fields) < 3 {
		return "", nil, fmt.Errorf("mesaj alanları çözümlenemedi")
	}
	version, err := decodeInt(fields[0].content)
	if err != nil {
		return "", nil, fmt.Errorf("version: %w", err)
	}
	if version != 0 && version != 1 {
		return "", nil, fmt.Errorf("SNMP v3 desteklenmiyor (version=%d) — Guardium'da v1/v2c kullanın", version+1)
	}
	if fields[1].tag != tagOctetString {
		return "", nil, fmt.Errorf("community OCTET STRING bekleniyordu")
	}
	community := string(fields[1].content)
	pdu := fields[2]
	if pdu.tag != tagSNMPv1Trap && pdu.tag != tagSNMPv2Trap {
		return "", nil, fmt.Errorf("trap PDU değil (tag=0x%02x)", pdu.tag)
	}

	pduFields, err := parseChildren(pdu.content)
	if err != nil {
		return "", nil, fmt.Errorf("PDU alanları: %w", err)
	}
	// v2c: [request-id, error-status, error-index, varbinds]
	// v1:  [enterprise, agent-addr, generic, specific, timestamp, varbinds]
	var varbinds tlv
	if pdu.tag == tagSNMPv2Trap {
		if len(pduFields) < 4 {
			return "", nil, fmt.Errorf("v2c PDU alan sayısı yetersiz")
		}
		varbinds = pduFields[3]
	} else {
		if len(pduFields) < 6 {
			return "", nil, fmt.Errorf("v1 PDU alan sayısı yetersiz")
		}
		varbinds = pduFields[5]
	}
	if varbinds.tag != tagSequence {
		return "", nil, fmt.Errorf("varbind listesi SEQUENCE bekleniyordu")
	}

	binds, err := parseChildren(varbinds.content)
	if err != nil {
		return "", nil, fmt.Errorf("varbind listesi: %w", err)
	}
	var leef []string
	for _, b := range binds {
		if b.tag != tagSequence {
			continue
		}
		pair, err := parseChildren(b.content)
		if err != nil || len(pair) < 2 {
			continue
		}
		val := pair[1]
		// The event text (LEEF/JSON/labeled text) is in the OCTET STRING values
		if val.tag != tagOctetString {
			continue
		}
		leef = append(leef, extractAlertEvents(val.content)...)
	}
	return community, leef, nil
}

// --- Minimal BER helpers ---

type tlv struct {
	tag     byte
	content []byte
}

func readTLV(buf []byte) (tlv, []byte, error) {
	if len(buf) < 2 {
		return tlv{}, nil, fmt.Errorf("TLV çok kısa")
	}
	tag := buf[0]
	l := int(buf[1])
	offset := 2
	if l&0x80 != 0 {
		nBytes := l & 0x7f
		if nBytes == 0 || nBytes > 4 || len(buf) < offset+int(nBytes) {
			return tlv{}, nil, fmt.Errorf("geçersiz uzunluk")
		}
		l = 0
		for i := 0; i < int(nBytes); i++ {
			l = l<<8 | int(buf[offset+i])
		}
		offset += int(nBytes)
	}
	if offset+l > len(buf) {
		return tlv{}, nil, fmt.Errorf("TLV verisi taşıyor")
	}
	return tlv{tag: tag, content: buf[offset : offset+l]}, buf[offset+l:], nil
}

func parseChildren(content []byte) ([]tlv, error) {
	var out []tlv
	rest := content
	for len(rest) > 0 {
		item, r, err := readTLV(rest)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
		rest = r
	}
	return out, nil
}

func decodeInt(content []byte) (int, error) {
	if len(content) == 0 || len(content) > 4 {
		return 0, fmt.Errorf("INTEGER uzunluğu desteklenmiyor: %d", len(content))
	}
	var v int64
	if content[0]&0x80 != 0 {
		v = -1
	}
	for _, b := range content {
		v = v<<8 | int64(b)
	}
	return int(v), nil
}

// --- Test/tool helpers: BER encoder (trap sender) ---

// EncodeV2CTrap produces an SNMPv2c trap message for tests and the self-test.
func EncodeV2CTrap(community string, oidValues map[string]string) []byte {
	var binds bytes.Buffer
	for oid, val := range oidValues {
		binds.Write(encodeTLV(tagSequence, concat(
			encodeTLV(tagOID, encodeOID(oid)),
			encodeTLV(tagOctetString, []byte(val)),
		)))
	}
	pdu := encodeTLV(tagSNMPv2Trap, concat(
		encodeTLV(tagInteger, encodeIntContent(12345)),
		encodeTLV(tagInteger, encodeIntContent(0)),
		encodeTLV(tagInteger, encodeIntContent(0)),
		encodeTLV(tagSequence, binds.Bytes()),
	))
	return encodeTLV(tagSequence, concat(
		encodeTLV(tagInteger, encodeIntContent(1)), // v2c
		encodeTLV(tagOctetString, []byte(community)),
		pdu,
	))
}

func encodeTLV(tag byte, content []byte) []byte {
	var lenBytes []byte
	l := len(content)
	if l < 0x80 {
		lenBytes = []byte{byte(l)}
	} else if l <= 0xff {
		lenBytes = []byte{0x81, byte(l)}
	} else {
		lenBytes = []byte{0x82, byte(l >> 8), byte(l)}
	}
	out := make([]byte, 0, 2+len(lenBytes)+l)
	out = append(out, tag)
	out = append(out, lenBytes...)
	out = append(out, content...)
	return out
}

func encodeIntContent(v int) []byte {
	if v == 0 {
		return []byte{0}
	}
	var bigEndian []byte
	n := uint32(v)
	tmp := make([]byte, 4)
	binary.BigEndian.PutUint32(tmp, n)
	i := 0
	for i < 3 && tmp[i] == 0 {
		i++
	}
	bigEndian = tmp[i:]
	if bigEndian[0]&0x80 != 0 {
		return append([]byte{0}, bigEndian...)
	}
	return bigEndian
}

func encodeOID(oid string) []byte {
	var out []byte
	var first, second int
	fmt.Sscanf(oid, "%d.%d", &first, &second)
	out = append(out, byte(first*40+second))
	for _, part := range strings.Split(oid, ".")[2:] {
		v := 0
		for _, ch := range part {
			if ch < '0' || ch > '9' {
				break
			}
			v = v*10 + int(ch-'0')
		}
		if v < 0x80 {
			out = append(out, byte(v))
		} else {
			var rev []byte
			rev = append(rev, byte(v&0x7f))
			v >>= 7
			for v > 0 {
				rev = append(rev, byte(v&0x7f)|0x80)
				v >>= 7
			}
			for i := len(rev) - 1; i >= 0; i-- {
				out = append(out, rev[i])
			}
		}
	}
	return out
}

func concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}
