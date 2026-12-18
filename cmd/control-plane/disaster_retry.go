// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"errors"
	"log"
	"net"
	"strings"
	"time"
)

// The first connections to the backup location are made at the most fragile moment of the installation: the containers have just been started/stopped and podman rewrites the
// network (NAT) rules meanwhile. So that such a transient network error does not end the restore, the connection steps are retried several times.
// Permanent errors such as a wrong passphrase or a missing backup are not retried.
var netRetryWaits = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second}

func retryNet[T any](ctx context.Context, what string, fn func() (T, error)) (T, error) {
	for i := 0; ; i++ {
		v, err := fn()
		if err == nil || !transientNetErr(err) || i >= len(netRetryWaits) {
			return v, err
		}
		log.Printf("%s: temporary network error, will retry in %s (%d/%d): %v", what, netRetryWaits[i], i+1, len(netRetryWaits), err)
		select {
		case <-ctx.Done():
			return v, err
		case <-time.After(netRetryWaits[i]):
		}
	}
}

func transientNetErr(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, s := range []string{"i/o timeout", "connection refused", "connection reset", "no route to host", "network is unreachable", "tls handshake timeout"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}
