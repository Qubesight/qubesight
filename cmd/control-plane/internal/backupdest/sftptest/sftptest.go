// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package sftptest is an in-process SSH/SFTP server with password authentication for tests (real file system, temporary folder).
package sftptest

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Server is a running test server.
type Server struct {
	Host        string
	Port        int
	Fingerprint string
	User        string
	Password    string
	// Fingerprints: with StartMultiKey, the fingerprints of all keys by type (ed25519, ecdsa, rsa).
	Fingerprints map[string]string
}

// Start opens the server (ED25519 key only); it shuts down when the test ends.
func Start(t *testing.T, user, password string) Server {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return start(t, user, password, signer)
}

// StartMultiKey opens the server like a real OpenSSH server with ED25519 + ECDSA + RSA keys (whichever the client asks for is presented).
func StartMultiKey(t *testing.T, user, password string) Server {
	t.Helper()
	_, edk, _ := ed25519.GenerateKey(rand.Reader)
	eck, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var signers []ssh.Signer
	for _, k := range []any{edk, eck, rsk} {
		s, err := ssh.NewSignerFromKey(k)
		if err != nil {
			t.Fatal(err)
		}
		signers = append(signers, s)
	}
	srv := start(t, user, password, signers...)
	srv.Fingerprints = map[string]string{
		"ed25519": ssh.FingerprintSHA256(signers[0].PublicKey()),
		"ecdsa":   ssh.FingerprintSHA256(signers[1].PublicKey()),
		"rsa":     ssh.FingerprintSHA256(signers[2].PublicKey()),
	}
	return srv
}

func start(t *testing.T, user, password string, signers ...ssh.Signer) Server {
	t.Helper()
	signer := signers[0]
	cfg := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
		if c.User() == user && string(pass) == password {
			return nil, nil
		}
		return nil, errors.New("reddedildi")
	}}
	for _, s := range signers {
		cfg.AddHostKey(s)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(nc, cfg)
		}
	}()
	return Server{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, Fingerprint: ssh.FingerprintSHA256(signer.PublicKey()), User: user, Password: password}
}

func serve(nc net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		nc.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for nch := range chans {
		if nch.ChannelType() != "session" {
			_ = nch.Reject(ssh.UnknownChannelType, "")
			continue
		}
		ch, in, err := nch.Accept()
		if err != nil {
			return
		}
		go func(in <-chan *ssh.Request) {
			for req := range in {
				ok := req.Type == "subsystem" && len(req.Payload) > 4 && string(req.Payload[4:]) == "sftp"
				_ = req.Reply(ok, nil)
			}
		}(in)
		srv, err := sftp.NewServer(ch)
		if err != nil {
			return
		}
		_ = srv.Serve()
		srv.Close()
	}
}
