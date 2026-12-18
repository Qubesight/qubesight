// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package gateway

import (
	"bufio"
	"context"
	"net"
	"strconv"
	"testing"
)

func TestParseTCPForwards(t *testing.T) {
	got, err := ParseTCPForwards(" 19090=192.0.2.10:9092, 19094=[fd00::4]:9092 ,")
	if err != nil || len(got) != 2 || got[0] != (TCPForward{":19090", "192.0.2.10:9092"}) || got[1].Target != "[fd00::4]:9092" {
		t.Fatalf("%+v %v", got, err)
	}
	for _, bad := range []string{"x=1.2.3.4:9092", "19090", "19090=1.2.3.4", "70000=1.2.3.4:9092", "19090=:9092"} {
		if _, err := ParseTCPForwards(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestTCPForwardRelaysBothWays(t *testing.T) {
	up, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	go func() {
		for {
			c, err := up.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				l, _ := bufio.NewReader(c).ReadString('\n')
				_, _ = c.Write([]byte("echo:" + l))
			}()
		}
	}()
	probe, _ := net.Listen("tcp", "127.0.0.1:0")
	port := probe.Addr().(*net.TCPAddr).Port
	probe.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := ServeTCPForwards(ctx, []TCPForward{{Listen: net.JoinHostPort("127.0.0.1", itoa(port)), Target: up.Addr().String()}}, t.Logf); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", itoa(port)))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write([]byte("kafka\n"))
		got, _ := bufio.NewReader(c).ReadString('\n')
		c.Close()
		if got != "echo:kafka\n" {
			t.Fatalf("relay: %q", got)
		}
	}
	// if the target is closed only that connection closes
	up.Close()
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(c).ReadString('\n'); err == nil {
		t.Fatal("bağlantı kapanmalıydı")
	}
	c.Close()
}

func itoa(i int) string { return strconv.Itoa(i) }
