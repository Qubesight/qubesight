// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package kafkaauth makes QubeSight connect to its own Kafka (Redpanda) cluster with SASL/SCRAM. The credential is read from the environment:
//
//	KAFKA_SASL_USERNAME, KAFKA_SASL_PASSWORD (or KAFKA_SASL_PASSWORD_FILE), KAFKA_SASL_MECHANISM (SCRAM-SHA-256 default | SCRAM-SHA-512)
//
// If the user name is empty the connection is made without credentials (old installations without SASL enabled). With SASL enabled on the broker a client without credentials cannot connect.
//
// In a cluster (Enterprise: ha_cluster) the internal listener may have TLS: if QUBESIGHT_KAFKA_TLS_CA (the cluster CA, base64 PEM) is given the connection uses TLS
// and the broker's certificate is verified with that CA, and the name with the address connected to (brokers advertise node IPs; IP SAN in the certificate).
// External Kafka endpoints such as Event Hub do NOT use this package; they connect with their own credentials.
package kafkaauth

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/sasl"
	"github.com/segmentio/kafka-go/sasl/scram"
)

// Credentials, ortamdaki SASL kimlik bilgisidir.
type Credentials struct {
	Username  string
	Password  string
	Mechanism string // SCRAM-SHA-256 | SCRAM-SHA-512
}

// FromEnv reads the KAFKA_SASL_* variables. If there is no user name it returns the zero value (no credentials).
func FromEnv() Credentials {
	c := Credentials{
		Username:  strings.TrimSpace(os.Getenv("KAFKA_SASL_USERNAME")),
		Password:  os.Getenv("KAFKA_SASL_PASSWORD"),
		Mechanism: strings.ToUpper(strings.TrimSpace(os.Getenv("KAFKA_SASL_MECHANISM"))),
	}
	if c.Password == "" {
		if f := strings.TrimSpace(os.Getenv("KAFKA_SASL_PASSWORD_FILE")); f != "" {
			if b, err := os.ReadFile(f); err == nil {
				c.Password = strings.TrimSpace(string(b))
			}
		}
	}
	if c.Mechanism == "" {
		c.Mechanism = "SCRAM-SHA-256"
	}
	return c
}

// Enabled: whether SASL will be used.
func (c Credentials) Enabled() bool { return c.Username != "" }

// Mechanism is the kafka-go SASL mechanism; nil if there are no credentials.
func (c Credentials) SASLMechanism() (sasl.Mechanism, error) {
	if !c.Enabled() {
		return nil, nil
	}
	algo := scram.SHA256
	switch c.Mechanism {
	case "SCRAM-SHA-256":
	case "SCRAM-SHA-512":
		algo = scram.SHA512
	default:
		return nil, fmt.Errorf("desteklenmeyen KAFKA_SASL_MECHANISM %q (SCRAM-SHA-256 ya da SCRAM-SHA-512)", c.Mechanism)
	}
	if c.Password == "" {
		return nil, fmt.Errorf("KAFKA_SASL_USERNAME tanımlı ama parola (KAFKA_SASL_PASSWORD / _FILE) yok")
	}
	return scram.Mechanism(algo, c.Username, c.Password)
}

// TLSCAEnv: the CA that verifies the cluster's internal Kafka listener (base64 PEM; clusternode.KafkaTLSCAEnv).
const TLSCAEnv = "QUBESIGHT_KAFKA_TLS_CA"

// TLSFromEnv is the TLS setting if QUBESIGHT_KAFKA_TLS_CA is given; nil (clear text) if not. If the value cannot be read an error is returned: instead of connecting
// to a TLS listener in clear text the connection is not made and the reason appears in the log.
func TLSFromEnv() (*tls.Config, error) {
	raw := strings.TrimSpace(os.Getenv(TLSCAEnv))
	if raw == "" {
		return nil, nil
	}
	return TLSWithCA(raw)
}

// TLSWithCA is the TLS setting that verifies with the given cluster CA (base64 PEM). ServerName is left empty: kafka-go puts the address connected to
// on every connection.
func TLSWithCA(b64 string) (*tls.Config, error) {
	pemBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("%s okunamadı: %w", TLSCAEnv, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, errors.New(TLSCAEnv + " geçerli bir PEM sertifikası değil")
	}
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}

// Dialer is kafka-go's Dialer for readers and one-off connections (with SASL and cluster TLS attached if present).
func Dialer(timeout time.Duration) (*kafka.Dialer, error) {
	m, err := FromEnv().SASLMechanism()
	if err != nil {
		return nil, err
	}
	t, err := TLSFromEnv()
	if err != nil {
		return nil, err
	}
	return &kafka.Dialer{Timeout: timeout, DualStack: true, SASLMechanism: m, TLS: t}, nil
}

// Transport is the transport for kafka.Writer / Client (with SASL and cluster TLS attached if present).
func Transport() (*kafka.Transport, error) {
	m, err := FromEnv().SASLMechanism()
	if err != nil {
		return nil, err
	}
	t, err := TLSFromEnv()
	if err != nil {
		return nil, err
	}
	return &kafka.Transport{SASL: m, TLS: t}, nil
}
