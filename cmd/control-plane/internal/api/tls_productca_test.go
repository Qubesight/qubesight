// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/x509"

	"sync"
	"testing"

	"github.com/qubesight/control-plane/internal/tlsmgr"
)

type memCAStore struct {
	mu sync.Mutex
	c  *guiCA
}

func (s *memCAStore) loadCA(context.Context) (*guiCA, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c == nil {
		return nil, nil
	}
	c := *s.c
	return &c, nil
}

func (s *memCAStore) insertCAIfAbsent(_ context.Context, c *guiCA) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c == nil {
		cp := *c
		s.c = &cp
	}
	return nil
}

func caPool(t *testing.T, ca *guiCA) *x509.CertPool {
	t.Helper()
	certs, _ := tlsmgr.ParseCertificates([]byte(ca.Certificate))
	p := x509.NewCertPool()
	p.AddCert(certs[0])
	return p
}
