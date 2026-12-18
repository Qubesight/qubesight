// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/license"
)

type fakeProofLicense struct {
	token   string
	awsOK   bool
	azOK    bool
	onTrial bool
	ent     bool
	trial   *license.Trial
}

func (f fakeProofLicense) OfflineLicenseToken() string     { return f.token }
func (f fakeProofLicense) AWSInstanceProofAllowed() bool   { return f.awsOK }
func (f fakeProofLicense) AzureInstanceProofAllowed() bool { return f.azOK }
func (f fakeProofLicense) IsEnterprise() bool              { return f.ent }
func (f fakeProofLicense) OnTrial() bool                   { return f.onTrial }
func (f fakeProofLicense) Trial() *license.Trial           { return f.trial }

// 2.0.101 (AWS cluster test F4): the AWS Marketplace trial sends aws-iid to the update channel; the licence file always comes first.
// 2.0.140: an installation without Enterprise proof (unlicensed, expired licence, manually started trial) sends an anonymous "community" proof.
func TestUpdateProof(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	calls := 0
	iid := func(context.Context) (string, string, error) { calls++; return `{"instanceId":"i-1"}`, "c2ln", nil }
	azCalls := 0
	att := func(context.Context) (string, error) { azCalls++; return "cGtjczc=", nil }
	idCalls := 0
	inst := func(context.Context) (string, error) { idCalls++; return "qsi-0123456789abcdef", nil }

	p, err := updateProof(ctx, fakeProofLicense{token: "jws.token.sig", awsOK: true, ent: true}, iid, att, inst)
	if err != nil || p.Type != "license" || p.License != "jws.token.sig" || calls != 0 || idCalls != 0 {
		t.Fatalf("lisans dosyası önce gelmeli: %+v %v (iid çağrısı %d)", p, err, calls)
	}

	awsTrial := &license.Trial{StartedAt: now, EndsAt: now.Add(30 * 24 * time.Hour), Source: "aws-marketplace"}
	p, err = updateProof(ctx, fakeProofLicense{awsOK: true, onTrial: true, ent: true, trial: awsTrial}, iid, att, inst)
	if err != nil || p.Type != "aws-iid" || p.Document == "" || p.Signature == "" || calls != 1 {
		t.Fatalf("AWS denemesi aws-iid göndermeli: %+v %v", p, err)
	}

	azTrial := &license.Trial{StartedAt: now, EndsAt: now.Add(30 * 24 * time.Hour), Source: "azure-marketplace"}
	p, err = updateProof(ctx, fakeProofLicense{azOK: true, onTrial: true, ent: true, trial: azTrial}, iid, att, inst)
	if err != nil || p.Type != "azure-attested" || p.Signature == "" || azCalls != 1 {
		t.Fatalf("Azure denemesi azure-attested göndermeli: %+v %v", p, err)
	}

	// Unlicensed (Community): anonymous proof, with the installation identity; marketplace identity documents are not requested.
	p, err = updateProof(ctx, fakeProofLicense{}, iid, att, inst)
	if err != nil || p.Type != "community" || p.DeploymentID != "qsi-0123456789abcdef" || p.License != "" || p.Signature != "" {
		t.Fatalf("lisanssız: community kanıtı beklenirdi: %+v %v", p, err)
	}
	// A licence file whose period (grace included) has expired: no longer Enterprise, no licence proof is sent (the server would return 403 license_expired).
	p, err = updateProof(ctx, fakeProofLicense{token: "expired.jws.token"}, iid, att, inst)
	if err != nil || p.Type != "community" {
		t.Fatalf("süresi dolmuş lisans Community olarak güncelleme almalı: %+v %v", p, err)
	}
	// Non-marketplace, manually started trial: it has no proof, Community path.
	other := &license.Trial{StartedAt: now, EndsAt: now.Add(30 * 24 * time.Hour), Source: "manual"}
	if p, err = updateProof(ctx, fakeProofLicense{onTrial: true, ent: true, trial: other}, iid, att, inst); err != nil || p.Type != "community" {
		t.Fatalf("elle deneme: %+v %v", p, err)
	}
	// If the installation identity cannot be read, an honest error (visible on the status screen), no made-up identity.
	failID := func(context.Context) (string, error) { return "", errors.New("no database") }
	if _, err = updateProof(ctx, fakeProofLicense{}, iid, att, failID); err == nil || err != errNoUpdateProof || !strings.Contains(err.Error(), "patch") {
		t.Fatalf("kimlik yoksa hata: %v", err)
	}
	if calls != 1 || azCalls != 1 {
		t.Fatalf("kimlik belgeleri yalnız izinliyken istenmeli (aws %d, azure %d)", calls, azCalls)
	}
}
