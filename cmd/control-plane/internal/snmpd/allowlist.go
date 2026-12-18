// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"fmt"
	"log"
	"net"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/ingestallow"
)

// Source IP allow list (ingestallow): when "enforce", a packet arriving from an address not in the list is rejected without being parsed (source_not_allowed), counted and
// shown in the raw packet view. The local loop (the self-test trap) is always accepted: that address can only come from inside the container.
// The list is read from PostgreSQL by the worker and given with SetSourceAllowlist (every 15 s and immediately with snmp-reload).

// sourcePolicy is a snapshot of the list the listener applies.
type sourcePolicy struct {
	enforce bool
	entries int
	m       *ingestallow.Matcher
}

// allowState is the allow list and counters (embedded in Server).
type allowState struct {
	policy atomic.Pointer[sourcePolicy]
	// fwdToken is the internal forwarding token of lines forwarded to Vector: when the allow list is on, Vector accepts the lines even if the listener's address (on the container network, variable)
	// is not in the list; the prefix is removed in Vector.
	fwdToken atomic.Value // string
	seen     atomic.Pointer[ingestallow.SeenRecorder]

	sourceRejected     atomic.Uint64
	lastRejectedAt     atomic.Value // time.Time
	lastRejectedSource atomic.Value // string
	lastRejectLog      atomic.Int64 // unix nano; the rejection log is thinned out (so it does not fill the log under a flood)
	rejectsSinceLog    atomic.Uint64
}

// SetSourceAllowlist gives the list to apply (if "off" every source is accepted).
func (s *Server) SetSourceAllowlist(st ingestallow.Setting) {
	s.allow.policy.Store(&sourcePolicy{enforce: st.Enforcing(), entries: len(st.Entries), m: ingestallow.NewMatcher(st.Entries)})
}

// SetForwardToken gives the internal forwarding token of lines forwarded to Vector ("" = no prefix).
func (s *Server) SetForwardToken(token string) {
	if !ingestallow.ValidToken(token) {
		token = ""
	}
	s.allow.fwdToken.Store(token)
}

// SetSeenRecorder gives the counter where the per-source accept/reject counters are written (nil = not counted).
func (s *Server) SetSeenRecorder(r *ingestallow.SeenRecorder) { s.allow.seen.Store(r) }

func (s *Server) forwardToken() string {
	t, _ := s.allow.fwdToken.Load().(string)
	return t
}

// sourceAllowed returns true if the packet's source is accepted.
func (s *Server) sourceAllowed(src *net.UDPAddr) bool {
	p := s.allow.policy.Load()
	if p == nil || !p.enforce {
		return true
	}
	if src == nil || src.IP == nil {
		return false
	}
	if src.IP.IsLoopback() {
		return true
	}
	return p.m.Contains(src.IP)
}

// rejectSource records a packet from a source not in the allow list (without parsing; the content is untrusted and no processing power is spent under a flood).
func (s *Server) rejectSource(pkt []byte, src *net.UDPAddr, packetID string) {
	now := time.Now()
	ip := ""
	if src != nil && src.IP != nil {
		ip = src.IP.String()
	}
	s.allow.sourceRejected.Add(1)
	s.allow.lastRejectedAt.Store(now)
	s.allow.lastRejectedSource.Store(ip)
	if r := s.allow.seen.Load(); r != nil {
		r.Reject(ingestallow.TransportSNMP, ip, 1, now, now)
	}
	errStr := fmt.Sprintf("kaynak adres izin listesinde değil (%s)", ip)
	s.lastError.Store(errStr)
	addr := ""
	if src != nil {
		addr = src.String()
	}
	dump := maskCommunity(pkt) // a packet from a unit that came with the correct community but is not in the list does not show the secret either
	if len(dump) > 256 {
		dump = dump[:256] // only the head of the rejected packet is shown
	}
	s.addRawPacket(RawPacketEntry{
		ID:           packetID,
		Timestamp:    now,
		SourceIP:     addr,
		Length:       len(pkt),
		Status:       "source_not_allowed",
		StatusText:   "Kaynak İzin Listesinde Yok",
		StatusTextEN: "Source not on the allowlist",
		Error:        errStr,
		RawASCII:     toPrintableASCII(dump),
	})
	n := s.allow.rejectsSinceLog.Add(1)
	if last := s.allow.lastRejectLog.Load(); now.UnixNano()-last > int64(10*time.Second) && s.allow.lastRejectLog.CompareAndSwap(last, now.UnixNano()) {
		s.allow.rejectsSinceLog.Store(0)
		log.Printf("[snmpd] packet rejected from a source not on the allow list: %s (%d packets since the last log)", ip, n)
	}
}

// allowStats are the allow list counters added to Stats.
func (s *Server) allowStats() map[string]interface{} {
	out := map[string]interface{}{"allowlist_mode": ingestallow.ModeOff, "allowlist_entries": 0}
	if p := s.allow.policy.Load(); p != nil {
		if p.enforce {
			out["allowlist_mode"] = ingestallow.ModeEnforce
		}
		out["allowlist_entries"] = p.entries
	}
	out["source_rejected"] = s.allow.sourceRejected.Load()
	src, _ := s.allow.lastRejectedSource.Load().(string)
	out["last_rejected_source"] = src
	at, _ := s.allow.lastRejectedAt.Load().(time.Time)
	if !at.IsZero() {
		out["last_rejected_at"] = at.Format(time.RFC3339)
	} else {
		out["last_rejected_at"] = ""
	}
	return out
}
