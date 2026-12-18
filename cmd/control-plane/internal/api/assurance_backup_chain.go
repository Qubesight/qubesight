// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"

	"github.com/qubesight/control-plane/internal/chain"
)

// backupChain, while the backup archive is read, takes the rows as a stream and verifies the self-audit chain INSIDE THE BACKUP ITSELF
// (hash + Ed25519 signature + sequence continuity): a backup must not only be "readable", it must also be "untampered".
type backupChain struct {
	keys  map[string]ed25519.PublicKey
	audit *chainState
}

type chainState struct {
	seen     bool
	prev     string
	lastSeq  int64
	rows     int64
	ok       bool
	reason   string
	firstBad int64
	headSeq  int64
	headHash string
}

func newChainState() *chainState { return &chainState{prev: chain.GenesisHash, ok: true} }

func newBackupChain() *backupChain {
	return &backupChain{keys: map[string]ed25519.PublicKey{}, audit: newChainState()}
}

func (c *chainState) step(l chain.Link, keys map[string]ed25519.PublicKey) {
	c.seen = true
	c.rows++
	if !c.ok {
		return
	}
	if c.lastSeq != 0 && l.Seq != c.lastSeq+1 {
		c.ok, c.firstBad, c.reason = false, l.Seq, fmt.Sprintf("sıra boşluğu: %d sonrası %d", c.lastSeq, l.Seq)
		return
	}
	r := chain.Verify([]chain.Link{l}, c.prev, keys, true)
	if !r.OK {
		c.ok, c.firstBad, c.reason = false, l.Seq, r.Reason
		return
	}
	c.prev, c.lastSeq, c.headSeq, c.headHash = l.Hash, l.Seq, l.Seq, l.Hash
}

func (b *backupChain) Row(table string, raw json.RawMessage) error {
	switch table {
	case "assurance_keys":
		var k struct {
			KeyID string `json:"key_id"`
			PEM   string `json:"public_pem"`
		}
		if err := json.Unmarshal(raw, &k); err != nil {
			return err
		}
		if pub, err := chain.ParsePublicPEM([]byte(k.PEM)); err == nil {
			b.keys[k.KeyID] = pub
		}
	case "audit_events":
		var e AuditEvent
		if err := json.Unmarshal(raw, &e); err != nil {
			return err
		}
		payload, err := auditPayload(e)
		if err != nil {
			return err
		}
		b.audit.step(chain.Link{Seq: e.Seq, PrevHash: e.PrevHash, Payload: payload, Hash: e.RowHash, Signature: e.Signature, KeyID: e.KeyID}, b.keys)
	}
	return nil
}

func (b *backupChain) EndTable(string) error { return nil }

func (c *chainState) summary() *chainSummary {
	if !c.seen {
		return nil
	}
	return &chainSummary{Rows: c.rows, OK: c.ok, Reason: c.reason, FirstBad: c.firstBad, HeadSeq: c.headSeq, HeadHash: c.headHash}
}

func (b *backupChain) summary() *chainSummary { return b.audit.summary() }
