// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package awsdas

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/smithy-go"
)

// testdata/esdk_vectors.json was produced with the AWS Encryption SDK for Python 4.0.7 in the DAS format (raw AES keyring, provider "BC", key "DataKey",
// payload = gzip(JSON)): every algorithm suite x unframed / multi-frame / single-frame x four engine samples, plus
// an exact multiple of the frame length (empty final frame). Generator script: genvec.py in the scratchpad (fixed wrapping key bytes(range(32))).
type vectorFile struct {
	WrappingKey string `json:"wrapping_key"`
	Vectors     []struct {
		Name        string `json:"name"`
		Suite       string `json:"suite"`
		FrameLength int    `json:"frame_length"`
		Ciphertext  string `json:"ciphertext"`
		PlainSHA    string `json:"plaintext_sha256"`
		Events      string `json:"events"`
	} `json:"vectors"`
}

func loadVectors(t *testing.T) (vectorFile, []byte) {
	t.Helper()
	b, err := os.ReadFile("testdata/esdk_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vf vectorFile
	if err := json.Unmarshal(b, &vf); err != nil {
		t.Fatal(err)
	}
	key, _ := base64.StdEncoding.DecodeString(vf.WrappingKey)
	return vf, key
}

func TestDecryptMessageVectors(t *testing.T) {
	vf, key := loadVectors(t)
	if len(vf.Vectors) < 80 {
		t.Fatalf("too few vectors: %d", len(vf.Vectors))
	}
	suites := map[string]bool{}
	for _, v := range vf.Vectors {
		ct, _ := base64.StdEncoding.DecodeString(v.Ciphertext)
		pt, err := DecryptMessage(ct, key)
		if err != nil {
			t.Fatalf("%s: %v", v.Name, err)
		}
		sum := sha256.Sum256(pt)
		if hex.EncodeToString(sum[:]) != v.PlainSHA {
			t.Fatalf("%s: plaintext hash mismatch", v.Name)
		}
		suites[v.Suite] = true
		if v.Events != "" {
			b, err := DecodePayload(ct, key, "1.1")
			if err != nil {
				t.Fatalf("%s: DecodePayload: %v", v.Name, err)
			}
			if b.Type != RecordType || len(b.Events) == 0 {
				t.Fatalf("%s: unexpected batch %+v", v.Name, b)
			}
		}
	}
	for _, s := range []string{"0x0014", "0x0078", "0x0178", "0x0214", "0x0346", "0x0378", "0x0478", "0x0578"} {
		if !suites[s] {
			t.Fatalf("suite %s not covered", s)
		}
	}
}

// Every byte change (header, data key, frame, tag, signature) must fail; no unauthenticated plaintext must be returned. A truncated and
// an extended message and a wrong key also fail. None must panic.
func TestDecryptMessageRejectsTampering(t *testing.T) {
	vf, key := loadVectors(t)
	picked := map[string]bool{}
	for _, v := range vf.Vectors {
		if picked[v.Suite] || v.FrameLength != 128 || v.Events == "" {
			continue
		}
		picked[v.Suite] = true
		ct, _ := base64.StdEncoding.DecodeString(v.Ciphertext)
		step := len(ct) / 97
		if step == 0 {
			step = 1
		}
		for i := 0; i < len(ct); i += step {
			mut := append([]byte(nil), ct...)
			mut[i] ^= 0x41
			if _, err := DecryptMessage(mut, key); err == nil {
				t.Fatalf("%s: flipped byte %d accepted", v.Name, i)
			}
		}
		for _, n := range []int{0, 1, 10, len(ct) / 2, len(ct) - 1} {
			if _, err := DecryptMessage(ct[:n], key); err == nil {
				t.Fatalf("%s: truncated to %d accepted", v.Name, n)
			}
		}
		if _, err := DecryptMessage(append(append([]byte(nil), ct...), 0), key); err == nil {
			t.Fatalf("%s: trailing byte accepted", v.Name)
		}
		wrong := append([]byte(nil), key...)
		wrong[0] ^= 1
		if _, err := DecryptMessage(ct, wrong); !errors.Is(err, ErrMessage) {
			t.Fatalf("%s: wrong key: %v", v.Name, err)
		}
	}
	if len(picked) < 8 {
		t.Fatalf("tampering covered %d suites", len(picked))
	}
}

func TestEncryptionContextForStream(t *testing.T) {
	cases := map[string]map[string]string{
		"aws-rds-das-cluster-ABCD123456":                                       {"aws:rds:dbc-id": "cluster-ABCD123456"},
		"aws-rds-das-db-ABCD123456":                                            {"aws:rds:db-id": "db-ABCD123456"},
		"arn:aws:kinesis:us-east-1:111122223333:stream/aws-rds-das-cluster-X1": {"aws:rds:dbc-id": "cluster-X1"},
	}
	for in, want := range cases {
		got, _, err := EncryptionContextForStream(in)
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: %v %v", in, got, err)
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("%s: %v", in, got)
			}
		}
	}
	for _, bad := range []string{"rds-audit-logs", "aws-rds-das-", "aws-rds-das-foo-1", "aws-rds-das-cluster-"} {
		if _, _, err := EncryptionContextForStream(bad); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}

type fakeKMS struct {
	key   []byte
	calls atomic.Int64
	err   error
	ctx   map[string]string
}

func (f *fakeKMS) Decrypt(ctx context.Context, in *kms.DecryptInput, _ ...func(*kms.Options)) (*kms.DecryptOutput, error) {
	f.calls.Add(1)
	f.ctx = in.EncryptionContext
	if f.err != nil {
		return nil, f.err
	}
	return &kms.DecryptOutput{Plaintext: f.key}, nil
}

func envelopeFor(t *testing.T, ct []byte, encKey string) []byte {
	t.Helper()
	b, _ := json.Marshal(Envelope{Type: RecordsType, Version: "1.1", DatabaseActivityEvents: base64.StdEncoding.EncodeToString(ct), Key: encKey})
	return b
}

func TestDecryptorCachesDataKeysAndClassifiesKMSErrors(t *testing.T) {
	vf, key := loadVectors(t)
	ct, _ := base64.StdEncoding.DecodeString(vf.Vectors[len(vf.Vectors)-2].Ciphertext)
	fk := &fakeKMS{key: key}
	encCtx, _, _ := EncryptionContextForStream("aws-rds-das-cluster-TEST")
	d := NewDecryptor(fk, encCtx)
	for i := 0; i < 5; i++ {
		env, ok, err := ParseEnvelope(envelopeFor(t, ct, base64.StdEncoding.EncodeToString([]byte("encrypted-data-key-1"))))
		if !ok || err != nil {
			t.Fatalf("envelope: %v %v", ok, err)
		}
		if _, err := d.Decode(context.Background(), env); err != nil {
			t.Fatal(err)
		}
	}
	if fk.calls.Load() != 1 || d.Stats().CacheHits != 4 {
		t.Fatalf("kms calls=%d stats=%+v (cache not used)", fk.calls.Load(), d.Stats())
	}
	if fk.ctx["aws:rds:dbc-id"] != "cluster-TEST" {
		t.Fatalf("encryption context not passed: %v", fk.ctx)
	}
	// TTL dolunca yeniden KMS.
	d.now = func() time.Time { return time.Now().Add(7 * time.Hour) }
	env, _, _ := ParseEnvelope(envelopeFor(t, ct, base64.StdEncoding.EncodeToString([]byte("encrypted-data-key-1"))))
	if _, err := d.Decode(context.Background(), env); err != nil || fk.calls.Load() != 2 {
		t.Fatalf("ttl refresh: %v calls=%d", err, fk.calls.Load())
	}
	// The cache is bounded.
	d.maxKeys = 3
	for i := 0; i < 10; i++ {
		env, _, _ := ParseEnvelope(envelopeFor(t, ct, base64.StdEncoding.EncodeToString([]byte{byte(i), 1, 2})))
		if _, err := d.Decode(context.Background(), env); err != nil {
			t.Fatal(err)
		}
	}
	if len(d.cache) > 3 || len(d.order) > 3 {
		t.Fatalf("cache not bounded: %d", len(d.cache))
	}

	// A permission error is blocking, a corrupt encrypted key is specific to the record.
	for code, blocking := range map[string]bool{"AccessDeniedException": true, "KMSInvalidStateException": true, "DisabledException": true, "ThrottlingException": true, "InvalidCiphertextException": false} {
		fk2 := &fakeKMS{err: &smithy.GenericAPIError{Code: code, Message: "test"}}
		d2 := NewDecryptor(fk2, encCtx)
		_, err := d2.Decode(context.Background(), env)
		var ke *KMSError
		if !errors.As(err, &ke) || ke.Blocking != blocking || ke.Code != code {
			t.Fatalf("%s: %v", code, err)
		}
		if code == "AccessDeniedException" && !ke.IsAccessDenied() {
			t.Fatal("IsAccessDenied")
		}
	}
	// A non-network error without a code is also blocking.
	d3 := NewDecryptor(&fakeKMS{err: errors.New("dial tcp: connection refused")}, encCtx)
	_, err := d3.Decode(context.Background(), env)
	var ke *KMSError
	if !errors.As(err, &ke) || !ke.Blocking {
		t.Fatalf("network error: %v", err)
	}
}

func TestParseEnvelopeAndBadPayloads(t *testing.T) {
	if _, ok, _ := ParseEnvelope([]byte(`{"messageType":"DATA_MESSAGE","logEvents":[]}`)); ok {
		t.Fatal("CloudWatch envelope taken as DAS")
	}
	if _, ok, _ := ParseEnvelope([]byte(`{"type":"DatabaseActivityMonitoringRecordsX"}`)); ok {
		t.Fatal("wrong type accepted")
	}
	if _, ok, err := ParseEnvelope([]byte(`{"type":"DatabaseActivityMonitoringRecords","version":"1.1"}`)); !ok || !errors.Is(err, ErrPayload) {
		t.Fatalf("missing fields: %v %v", ok, err)
	}
	vf, key := loadVectors(t)
	fk := &fakeKMS{key: key}
	d := NewDecryptor(fk, map[string]string{"aws:rds:dbc-id": "cluster-T"})
	ct, _ := base64.StdEncoding.DecodeString(vf.Vectors[0].Ciphertext)
	bad := []Envelope{
		{Type: RecordsType, DatabaseActivityEvents: "!!!", Key: "a2V5"},
		{Type: RecordsType, DatabaseActivityEvents: base64.StdEncoding.EncodeToString(ct), Key: "%%%"},
		{Type: RecordsType, DatabaseActivityEvents: base64.StdEncoding.EncodeToString([]byte("not an esdk message")), Key: "a2V5"},
		{Type: RecordsType, DatabaseActivityEvents: base64.StdEncoding.EncodeToString(ct[:len(ct)-5]), Key: "a2V5"},
	}
	for i, env := range bad {
		if _, err := d.Decode(context.Background(), env); !errors.Is(err, ErrPayload) {
			t.Fatalf("bad %d: %v", i, err)
		}
	}
	// It decrypts but is not gzip / not JSON.
	if _, err := ParseBatch([]byte(`{"type":"DatabaseActivityMonitoringRecord"}`)); !errors.Is(err, ErrPayload) {
		t.Fatalf("missing list: %v", err)
	}
	if _, err := gunzip([]byte("plain")); err == nil {
		t.Fatal("gunzip accepted plain")
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write([]byte(`{"type":"DatabaseActivityMonitoringRecord","databaseActivityEventList":[{"type":"heartbeat"}, 5]}`))
	zw.Close()
	b, err := ParseBatch(mustGunzip(t, buf.Bytes()))
	if err != nil || len(b.Events) != 2 || b.Events[1]["type"] != "invalid" {
		t.Fatalf("non-object event: %+v %v", b, err)
	}
	if !strings.Contains(ErrPayload.Error(), "DAS") {
		t.Fatal("ErrPayload text")
	}
}

func mustGunzip(t *testing.T, b []byte) []byte {
	out, err := gunzip(b)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
