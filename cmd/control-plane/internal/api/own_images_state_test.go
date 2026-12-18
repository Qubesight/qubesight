// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/ownimages"
	"github.com/qubesight/control-plane/internal/patch"
)

func ownRecordFixture(t *testing.T, priv ed25519.PrivateKey, release string) ownCandidate {
	t.Helper()
	r := &ownimages.Record{Schema: ownimages.Schema, Release: release, Arch: "amd64", Images: []ownimages.Image{
		{Ref: "qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4", ID: "sha256:" + strings.Repeat("1", 64), Layers: []string{"sha256:" + strings.Repeat("a", 64)}}}}
	rec, err := r.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sig, err := ownimages.Sign(priv, rec)
	if err != nil {
		t.Fatal(err)
	}
	return ownCandidate{rec, sig}
}

func TestPickOwnRecord(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	trust := patch.NewTrustStore()
	trust.Add("release", pub)
	old, newer := ownRecordFixture(t, priv, "2.0.141"), ownRecordFixture(t, priv, "2.0.142")
	foreign := ownRecordFixture(t, otherPriv, "2.0.999")
	tampered := ownCandidate{[]byte(strings.Replace(string(newer.record), "1111", "2222", 1)), newer.sig}

	if r, _ := pickOwnRecord(trust); r != nil {
		t.Fatal("no candidate: no record")
	}
	if r, _ := pickOwnRecord(trust, ownCandidate{}); r != nil {
		t.Fatal("an empty candidate is no record")
	}
	if r, _ := pickOwnRecord(trust, old, newer); r == nil || r.Release != "2.0.142" {
		t.Fatalf("the newest verified record wins: %+v", r)
	}
	if r, _ := pickOwnRecord(trust, newer, old); r == nil || r.Release != "2.0.142" {
		t.Fatalf("order does not matter: %+v", r)
	}
	// a record signed by a key that is not a release key, or changed after signing, is never used, even when it is the only one or the newest
	if r, _ := pickOwnRecord(trust, foreign); r != nil {
		t.Fatal("a record signed by a foreign key must not be used")
	}
	if r, _ := pickOwnRecord(trust, tampered, old); r == nil || r.Release != "2.0.141" {
		t.Fatalf("a tampered record is skipped: %+v", r)
	}
	if r, _ := pickOwnRecord(trust, ownCandidate{newer.record, nil}); r != nil {
		t.Fatal("an unsigned record must not be used")
	}
}
