// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"crypto/tls"
	"net"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

func init() { Register(MongoDB, mongoConnector{}) }

type mongoConnector struct{}

type mongoSession struct {
	client     *mongo.Client
	authSource string
}

// mongoProbeTimeout is the upper limit of the TLS attempt in "prefer" mode: since a plain (non-TLS) server does not respond to a TLS handshake the attempt
// would last until the timeout; it is kept short so that the fallback to a plain connection is quick.
const mongoProbeTimeout = 6 * time.Second

// mongoClientOptions are the driver settings. For TLS the per-mode setting (clientTLS) is used: verify verifies the certificate (with the target's CA); prefer/require
// do not, the connection (authentication included) is open to someone who gets in between inside TLS ("unprotected").
func mongoClientOptions(p Params, useTLS bool, timeout time.Duration) (*options.ClientOptions, error) {
	authSource := p.Service
	if authSource == "" {
		authSource = "admin"
	}
	o := options.Client().
		SetHosts([]string{p.addr()}).
		SetDirect(true).
		SetReadPreference(readpref.SecondaryPreferred()).
		SetAppName("qubesight-scan").
		SetConnectTimeout(timeout).
		SetServerSelectionTimeout(timeout)
	if p.Username != "" { // if there is no user name no authentication is done (a server with authorization off, no_auth on the target)
		o.SetAuth(options.Credential{Username: p.Username, Password: p.Password, AuthSource: authSource})
	}
	if useTLS {
		tc, err := p.clientTLS()
		if err != nil {
			return nil, err
		}
		o.SetTLSConfig(tc)
	}
	return o, nil
}

// mongoTLSAvailable quickly probes whether the server accepts the TLS handshake. A plain (non-TLS) mongod answers a TLS request with an error that the driver
// retries until its timeout; a raw TLS connection shows that it was rejected immediately and the "prefer" mode falls back to a plain connection without delay.
func mongoTLSAvailable(ctx context.Context, addr string) bool {
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 4 * time.Second}, Config: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} //nolint:gosec // yalnızca TLS desteği yoklanır, veri gönderilmez
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := d.DialContext(pctx, "tcp", addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (mongoConnector) Open(ctx context.Context, p Params) (Session, error) {
	attempts := []bool{false}
	mode := p.tlsMode()
	if mode == TLSPrefer && p.noPlainFallback() {
		mode = TLSRequire // it does not fall back to a plain connection when there is a password
	}
	switch mode {
	case TLSRequire, TLSVerify:
		// A server without TLS while TLS is mandatory: the driver retries until "timeout" and hides the cause; the quick probe reports the real cause at once.
		if !mongoTLSAvailable(ctx, p.addr()) {
			if p.Username == "" {
				return nil, &Error{Kind: KindTLS, Msg: "sunucu TLS el sıkışmasını kabul etmiyor (TLS etkin değil ya da başka bir protokol): kimlik doğrulamasız bağlantıda gönderilecek parola yok; şifresiz bağlanmak için Ayarlar'da bağlantı şifrelemesini \"prefer\" ya da \"disable\" yapın (örneklenen değerler ağda açık gider) ya da sunucuda TLS'i etkinleştirin"}
			}
			return nil, &Error{Kind: KindTLS, Msg: "sunucu TLS el sıkışmasını kabul etmiyor (TLS etkin değil ya da başka bir protokol): parola düz (şifresiz) bağlantıyla gönderilmez; sunucuda TLS'i etkinleştirin"}
		}
		attempts = []bool{true}
	case TLSPrefer:
		if mongoTLSAvailable(ctx, p.addr()) {
			attempts = []bool{true, false}
		}
	}
	authSource := p.Service
	if authSource == "" {
		authSource = "admin"
	}
	var lastErr error
	for i, useTLS := range attempts {
		timeout := p.timeout()
		if useTLS && i < len(attempts)-1 && timeout > mongoProbeTimeout {
			timeout = mongoProbeTimeout // there is a plain connection attempt behind it: keep the TLS attempt short
		}
		opts, err := mongoClientOptions(p, useTLS, timeout)
		if err != nil {
			return nil, err
		}
		client, err := mongo.Connect(opts)
		if err != nil {
			lastErr = err
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
		err = client.Ping(pctx, readpref.SecondaryPreferred())
		cancel()
		if err != nil {
			_ = client.Disconnect(context.Background())
			lastErr = err
			if KindOf(Wrap(err, p.Password)) == KindAuth {
				return nil, err // the connection was established and the identity rejected: trying a plain connection would hide the real cause (the password)
			}
			continue
		}
		return &mongoSession{client: client, authSource: authSource}, nil
	}
	return nil, lastErr
}

func (s *mongoSession) Schemaless() bool { return true }

func (s *mongoSession) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.client.Disconnect(ctx)
}

func (s *mongoSession) Version(ctx context.Context) (string, error) {
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	var res struct {
		Version string `bson:"version"`
	}
	if err := s.client.Database("admin").RunCommand(qctx, bson.D{{Key: "buildInfo", Value: 1}}).Decode(&res); err != nil {
		return "", err
	}
	return "MongoDB " + res.Version, nil
}

func (s *mongoSession) Databases(ctx context.Context) ([]string, error) {
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	names, err := s.client.ListDatabaseNames(qctx, bson.D{})
	if err != nil {
		// If there is no listDatabases privilege and the authentication database is known, scan only that one
		if KindOf(Wrap(err)) == KindPermission && s.authSource != "admin" {
			return []string{s.authSource}, nil
		}
		return nil, err
	}
	var out []string
	for _, n := range names {
		if IsSystemDB(MongoDB, n) {
			continue
		}
		out = append(out, n)
	}
	return out, nil
}

func (s *mongoSession) Tables(ctx context.Context, db string) ([]Table, error) {
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	names, err := s.client.Database(db).ListCollectionNames(qctx, bson.D{})
	if err != nil {
		return nil, err
	}
	var out []Table
	for _, n := range names {
		if strings.HasPrefix(n, "system.") {
			continue
		}
		t := Table{Name: n, Type: "COLLECTION", RowEstimate: -1}
		if len(out) < 500 {
			if c, err := s.client.Database(db).Collection(n).EstimatedDocumentCount(qctx); err == nil {
				t.RowEstimate = c
			}
		}
		out = append(out, t)
	}
	return out, nil
}

// bsonValue converts a BSON value to the plain types the flattener understands.
func bsonValue(v any) any {
	switch x := v.(type) {
	case bson.D:
		d := make(orderedDoc, 0, len(x))
		for _, e := range x {
			d = append(d, kv{Key: e.Key, Val: bsonValue(e.Value)})
		}
		return d
	case bson.M:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[k] = bsonValue(e)
		}
		return m
	case bson.A:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = bsonValue(e)
		}
		return out
	case bson.DateTime:
		return x.Time()
	case bson.ObjectID:
		return x.Hex()
	case bson.Decimal128:
		return x.String()
	case bson.Binary, bson.Timestamp, bson.Regex, bson.JavaScript, bson.Symbol, bson.CodeWithScope, bson.DBPointer, bson.MinKey, bson.MaxKey, bson.Undefined:
		return nil
	}
	return v
}

func (s *mongoSession) Sample(ctx context.Context, db string, t Table, _ []Column, limit int) (Sample, error) {
	if limit <= 0 {
		return Sample{}, nil
	}
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	// Random sample ($sample); if not supported (old version, view privilege) the first N documents.
	coll := s.client.Database(db).Collection(t.Name)
	cur, err := coll.Aggregate(qctx, bson.A{bson.D{{Key: "$sample", Value: bson.D{{Key: "size", Value: limit}}}}})
	if err != nil {
		if qctx.Err() != nil {
			return Sample{}, err
		}
		if cur, err = coll.Find(qctx, bson.D{}, options.Find().SetLimit(int64(limit))); err != nil {
			return Sample{}, err
		}
	}
	defer cur.Close(qctx)
	var docs []*flatDoc
	for cur.Next(qctx) {
		var d bson.D
		if err := cur.Decode(&d); err != nil {
			return Sample{}, err
		}
		f := newFlatDoc()
		f.add("", bsonValue(d), 0)
		docs = append(docs, f)
	}
	if err := cur.Err(); err != nil {
		return Sample{}, err
	}
	return inferSample(docs), nil
}
