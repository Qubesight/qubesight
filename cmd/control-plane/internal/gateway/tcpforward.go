// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TCPForward is a plain TCP relay the gateway runs next to its HTTP listeners. The cluster uses it for Kafka through the virtual IP:
// every broker advertises <virtual IP>:<19090 + broker id> on its external listener, and whichever node holds the virtual IP relays
// that port to the broker's own external listener (<broker address>:9092). Clients (Filebeat) then only need the virtual IP.
type TCPForward struct {
	Listen string // ":19090"
	Target string // "192.0.2.10:9092"
}

// ParseTCPForwards reads "19090=192.0.2.10:9092,19092=192.0.2.183:9092".
func ParseTCPForwards(s string) ([]TCPForward, error) {
	var out []TCPForward
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		port, target, ok := strings.Cut(item, "=")
		p, err := strconv.Atoi(strings.TrimSpace(port))
		if !ok || err != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf("invalid forward %q (want PORT=HOST:PORT)", item)
		}
		host, tport, err := net.SplitHostPort(strings.TrimSpace(target))
		if tp, perr := strconv.Atoi(tport); err != nil || host == "" || perr != nil || tp < 1 || tp > 65535 {
			return nil, fmt.Errorf("invalid forward target %q", target)
		}
		out = append(out, TCPForward{Listen: ":" + strconv.Itoa(p), Target: net.JoinHostPort(host, tport)})
	}
	return out, nil
}

// ServeTCPForwards listens on every forward and relays connections until ctx ends. A failing target only fails that connection.
func ServeTCPForwards(ctx context.Context, fwds []TCPForward, logf func(string, ...any)) error {
	var lns []net.Listener
	for _, f := range fwds {
		ln, err := net.Listen("tcp", f.Listen)
		if err != nil {
			for _, l := range lns {
				_ = l.Close()
			}
			return fmt.Errorf("tcp forward %s: %w", f.Listen, err)
		}
		lns = append(lns, ln)
		go relayLoop(ctx, ln, f.Target, logf)
	}
	go func() {
		<-ctx.Done()
		for _, l := range lns {
			_ = l.Close()
		}
	}()
	return nil
}

func relayLoop(ctx context.Context, ln net.Listener, target string, logf func(string, ...any)) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		go func() {
			defer c.Close()
			d := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
			up, err := d.DialContext(ctx, "tcp", target)
			if err != nil {
				logf("[gateway] tcp forward %s → %s: %v", ln.Addr(), target, err)
				return
			}
			defer up.Close()
			var wg sync.WaitGroup
			wg.Add(2)
			pipe := func(dst, src net.Conn) {
				defer wg.Done()
				_, _ = io.Copy(dst, src)
				if tc, ok := dst.(*net.TCPConn); ok {
					_ = tc.CloseWrite()
				}
			}
			go pipe(up, c)
			go pipe(c, up)
			wg.Wait()
		}()
	}
}
