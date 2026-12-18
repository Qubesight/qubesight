// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package awsdas

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
)

// The DECRYPT side of the AWS Encryption SDK message format (https://docs.aws.amazon.com/encryption-sdk/latest/developer-guide/message-format.html),
// the subset used by Database Activity Streams. There is no maintained official Go ESDK; the RDS sample code (Java
// JceMasterKey "BC"/"DataKey", Python RawMasterKeyProvider) opens the data key in the message with the "raw AES keyring" wrapped with AES-256-GCM using the key
// decrypted from KMS. Here:
//   - message version 1 (0x01/0x80) and version 2 (committing algorithms),
//   - all ESDK algorithm suites (no KDF, HKDF-SHA256/384, ECDSA P-256/P-384 signed, HKDF-SHA512 committing),
//   - framed and unframed body, the header authentication tag, key commitment and signature footer are verified.
// No unauthenticated plaintext is returned: every frame is opened with its GCM tag, and in signed suites an error is returned if the signature does not hold either.

// MaxMessageBytes: the upper limit of a single ESDK message (a Kinesis record is at most 1 MiB; a margin is left).
const MaxMessageBytes = 16 << 20

const (
	gcmIVLen  = 12
	gcmTagLen = 16
)

type esdkSuite struct {
	id         uint16
	keyLen     int
	kdf        func() hash.Hash // nil: no KDF (data key used directly)
	curve      elliptic.Curve   // nil: unsigned
	sigHash    crypto.Hash
	committing bool
}

var esdkSuites = map[uint16]esdkSuite{
	0x0014: {id: 0x0014, keyLen: 16},
	0x0046: {id: 0x0046, keyLen: 24},
	0x0078: {id: 0x0078, keyLen: 32},
	0x0114: {id: 0x0114, keyLen: 16, kdf: sha256.New},
	0x0146: {id: 0x0146, keyLen: 24, kdf: sha256.New},
	0x0178: {id: 0x0178, keyLen: 32, kdf: sha256.New},
	0x0214: {id: 0x0214, keyLen: 16, kdf: sha256.New, curve: elliptic.P256(), sigHash: crypto.SHA256},
	0x0346: {id: 0x0346, keyLen: 24, kdf: sha512.New384, curve: elliptic.P384(), sigHash: crypto.SHA384},
	0x0378: {id: 0x0378, keyLen: 32, kdf: sha512.New384, curve: elliptic.P384(), sigHash: crypto.SHA384},
	0x0478: {id: 0x0478, keyLen: 32, kdf: sha512.New, committing: true},
	0x0578: {id: 0x0578, keyLen: 32, kdf: sha512.New, curve: elliptic.P384(), sigHash: crypto.SHA384, committing: true},
}

// ErrMessage: the message format is corrupt, unsupported or could not be verified (a permanent error; specific to the record).
var ErrMessage = errors.New("aws encryption sdk iletisi çözülemedi")

func msgErr(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrMessage, fmt.Sprintf(format, a...))
}

// reader: a big-endian reader with bounds checking.
type reader struct {
	b   []byte
	off int
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || r.off+n > len(r.b) {
		r.err = msgErr("ileti beklenenden kısa (konum %d, %d bayt istendi, %d var)", r.off, n, len(r.b)-r.off)
		return nil
	}
	out := r.b[r.off : r.off+n]
	r.off += n
	return out
}

func (r *reader) u8() byte {
	b := r.take(1)
	if b == nil {
		return 0
	}
	return b[0]
}

func (r *reader) u16() int {
	b := r.take(2)
	if b == nil {
		return 0
	}
	return int(binary.BigEndian.Uint16(b))
}

func (r *reader) u32() uint32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint32(b)
}

func (r *reader) u64() uint64 {
	b := r.take(8)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

type encryptedDataKey struct {
	providerID   string
	providerInfo []byte
	ciphertext   []byte
}

type esdkHeader struct {
	version     byte
	suite       esdkSuite
	messageID   []byte
	aad         []byte // serialized encryption context (as written in the header)
	context     map[string]string
	edks        []encryptedDataKey
	contentType byte
	ivLen       int
	frameLen    uint32
	suiteData   []byte
	headerBody  []byte // AAD of the authentication tag
	headerIV    []byte
	headerTag   []byte
	headerEnd   int // position where the body starts
}

func parseEncryptionContext(aad []byte) (map[string]string, error) {
	ctx := map[string]string{}
	if len(aad) == 0 {
		return ctx, nil
	}
	r := &reader{b: aad}
	n := r.u16()
	for i := 0; i < n && r.err == nil; i++ {
		k := string(r.take(r.u16()))
		v := string(r.take(r.u16()))
		if r.err == nil {
			if _, dup := ctx[k]; dup {
				return nil, msgErr("şifreleme bağlamında yinelenen anahtar")
			}
			ctx[k] = v
		}
	}
	if r.err != nil {
		return nil, r.err
	}
	if r.off != len(aad) {
		return nil, msgErr("şifreleme bağlamından sonra fazladan bayt")
	}
	return ctx, nil
}

func parseHeader(msg []byte) (*esdkHeader, error) {
	r := &reader{b: msg}
	h := &esdkHeader{}
	h.version = r.u8()
	switch h.version {
	case 0x01:
		if t := r.u8(); r.err == nil && t != 0x80 {
			return nil, msgErr("bilinmeyen ileti türü 0x%02x", t)
		}
	case 0x02:
	default:
		if r.err != nil {
			return nil, r.err
		}
		return nil, msgErr("desteklenmeyen ileti sürümü 0x%02x", h.version)
	}
	suiteID := uint16(r.u16())
	if r.err != nil {
		return nil, r.err
	}
	suite, ok := esdkSuites[suiteID]
	if !ok {
		return nil, msgErr("desteklenmeyen algoritma takımı 0x%04x", suiteID)
	}
	if suite.committing != (h.version == 0x02) {
		return nil, msgErr("algoritma takımı 0x%04x ileti sürümüyle uyuşmuyor", suiteID)
	}
	h.suite = suite
	if h.version == 0x01 {
		h.messageID = r.take(16)
	} else {
		h.messageID = r.take(32)
	}
	h.aad = r.take(r.u16())
	if r.err != nil {
		return nil, r.err
	}
	ctx, err := parseEncryptionContext(h.aad)
	if err != nil {
		return nil, err
	}
	h.context = ctx
	n := r.u16()
	if r.err == nil && n == 0 {
		return nil, msgErr("iletide şifreli veri anahtarı yok")
	}
	for i := 0; i < n && r.err == nil; i++ {
		var e encryptedDataKey
		e.providerID = string(r.take(r.u16()))
		e.providerInfo = r.take(r.u16())
		e.ciphertext = r.take(r.u16())
		h.edks = append(h.edks, e)
	}
	h.contentType = r.u8()
	if h.version == 0x01 {
		if res := r.take(4); r.err == nil && !bytes.Equal(res, []byte{0, 0, 0, 0}) {
			return nil, msgErr("ayrılmış alan sıfır değil")
		}
		h.ivLen = int(r.u8())
		if r.err == nil && h.ivLen != gcmIVLen {
			return nil, msgErr("IV uzunluğu %d (12 bekleniyordu)", h.ivLen)
		}
	} else {
		h.ivLen = gcmIVLen
	}
	h.frameLen = r.u32()
	if h.version == 0x02 {
		h.suiteData = r.take(32)
	}
	if r.err != nil {
		return nil, r.err
	}
	switch h.contentType {
	case 0x01:
		if h.frameLen != 0 {
			return nil, msgErr("çerçevesiz iletide çerçeve uzunluğu sıfır olmalı")
		}
	case 0x02:
		if h.frameLen == 0 {
			return nil, msgErr("çerçeveli iletide çerçeve uzunluğu sıfır")
		}
	default:
		return nil, msgErr("bilinmeyen içerik türü 0x%02x", h.contentType)
	}
	h.headerBody = msg[:r.off]
	if h.version == 0x01 {
		h.headerIV = r.take(h.ivLen)
	} else {
		h.headerIV = make([]byte, gcmIVLen)
	}
	h.headerTag = r.take(gcmTagLen)
	if r.err != nil {
		return nil, r.err
	}
	h.headerEnd = r.off
	return h, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// unwrapRawAES: opens the encrypted data key in raw AES keyring format with the wrapping key.
// Provider info = key name + tag length (bits, 4 bytes) + IV length (4 bytes) + IV; ciphertext = key + GCM tag;
// AAD = serialized encryption context.
func unwrapRawAES(e encryptedDataKey, wrappingKey, aad []byte, wantLen int) ([]byte, error) {
	info := e.providerInfo
	if len(info) < 8+gcmIVLen {
		return nil, msgErr("raw AES sağlayıcı bilgisi kısa")
	}
	iv := info[len(info)-gcmIVLen:]
	ivLen := binary.BigEndian.Uint32(info[len(info)-gcmIVLen-4:])
	tagBits := binary.BigEndian.Uint32(info[len(info)-gcmIVLen-8:])
	if ivLen != gcmIVLen || tagBits != gcmTagLen*8 {
		return nil, msgErr("raw AES sağlayıcı bilgisi beklenmeyen IV/etiket uzunluğu")
	}
	if len(e.ciphertext) != wantLen+gcmTagLen {
		return nil, msgErr("şifreli veri anahtarı uzunluğu %d (beklenen %d)", len(e.ciphertext), wantLen+gcmTagLen)
	}
	gcm, err := newGCM(wrappingKey)
	if err != nil {
		return nil, msgErr("sarmalayan anahtar geçersiz: %v", err)
	}
	pt, err := gcm.Open(nil, iv, e.ciphertext, aad)
	if err != nil {
		return nil, msgErr("veri anahtarı bu anahtarla açılamadı")
	}
	return pt, nil
}

func deriveKeys(h *esdkHeader, dataKey []byte) ([]byte, error) {
	s := h.suite
	if s.kdf == nil {
		return dataKey, nil
	}
	if !s.committing {
		info := make([]byte, 2, 2+len(h.messageID))
		binary.BigEndian.PutUint16(info, s.id)
		info = append(info, h.messageID...)
		return hkdf.Key(s.kdf, dataKey, nil, string(info), s.keyLen)
	}
	info := make([]byte, 2, 2+9)
	binary.BigEndian.PutUint16(info, s.id)
	info = append(info, "DERIVEKEY"...)
	key, err := hkdf.Key(s.kdf, dataKey, h.messageID, string(info), s.keyLen)
	if err != nil {
		return nil, err
	}
	commit, err := hkdf.Key(s.kdf, dataKey, h.messageID, "COMMITKEY", 32)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(commit, h.suiteData) != 1 {
		return nil, msgErr("anahtar taahhüdü tutmuyor")
	}
	return key, nil
}

func bodyAAD(messageID []byte, kind string, seq uint32, contentLen uint64) []byte {
	out := make([]byte, 0, len(messageID)+len(kind)+12)
	out = append(out, messageID...)
	out = append(out, kind...)
	out = binary.BigEndian.AppendUint32(out, seq)
	return binary.BigEndian.AppendUint64(out, contentLen)
}

// DecryptMessage decrypts an AWS Encryption SDK message with the wrapping key of the raw AES keyring (the key decrypted from KMS in DAS).
// The first of the encrypted data keys in the message that opens with this key is used.
func DecryptMessage(msg, wrappingKey []byte) ([]byte, error) {
	if len(msg) > MaxMessageBytes {
		return nil, msgErr("ileti boyut sınırını aşıyor (%d bayt)", len(msg))
	}
	switch len(wrappingKey) {
	case 16, 24, 32:
	default:
		return nil, msgErr("sarmalayan anahtar uzunluğu %d", len(wrappingKey))
	}
	h, err := parseHeader(msg)
	if err != nil {
		return nil, err
	}
	var dataKey []byte
	var lastErr error
	for _, e := range h.edks {
		dk, err := unwrapRawAES(e, wrappingKey, h.aad, h.suite.keyLen)
		if err == nil {
			dataKey = dk
			break
		}
		lastErr = err
	}
	if dataKey == nil {
		if lastErr == nil {
			lastErr = msgErr("veri anahtarı yok")
		}
		return nil, lastErr
	}
	key, err := deriveKeys(h, dataKey)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, msgErr("türetilmiş anahtar geçersiz: %v", err)
	}
	if _, err := gcm.Open(nil, h.headerIV, h.headerTag, h.headerBody); err != nil {
		return nil, msgErr("başlık doğrulama etiketi tutmuyor")
	}

	r := &reader{b: msg, off: h.headerEnd}
	var plain []byte
	if h.contentType == 0x01 {
		iv := r.take(gcmIVLen)
		n := r.u64()
		if r.err == nil && n > uint64(len(msg)) {
			return nil, msgErr("içerik uzunluğu ileti boyutunu aşıyor")
		}
		ct := r.take(int(n))
		tag := r.take(gcmTagLen)
		if r.err != nil {
			return nil, r.err
		}
		pt, err := gcm.Open(nil, iv, append(append([]byte(nil), ct...), tag...), bodyAAD(h.messageID, "AWSKMSEncryptionClient Single Block", 1, n))
		if err != nil {
			return nil, msgErr("gövde doğrulama etiketi tutmuyor")
		}
		plain = pt
	} else {
		expect := uint32(1)
		for {
			seq := r.u32()
			if r.err != nil {
				return nil, r.err
			}
			final := seq == 0xFFFFFFFF
			if final {
				seq = r.u32()
			}
			if r.err == nil && seq != expect {
				return nil, msgErr("çerçeve sıra numarası %d (beklenen %d)", seq, expect)
			}
			iv := r.take(gcmIVLen)
			n := uint64(h.frameLen)
			kind := "AWSKMSEncryptionClient Frame"
			if final {
				n = uint64(r.u32())
				kind = "AWSKMSEncryptionClient Final Frame"
				if r.err == nil && n > uint64(h.frameLen) {
					return nil, msgErr("son çerçeve çerçeve uzunluğundan büyük")
				}
			}
			if r.err == nil && n > uint64(len(msg)) {
				return nil, msgErr("çerçeve uzunluğu ileti boyutunu aşıyor")
			}
			ct := r.take(int(n))
			tag := r.take(gcmTagLen)
			if r.err != nil {
				return nil, r.err
			}
			pt, err := gcm.Open(nil, iv, append(append([]byte(nil), ct...), tag...), bodyAAD(h.messageID, kind, seq, n))
			if err != nil {
				return nil, msgErr("çerçeve %d doğrulama etiketi tutmuyor", seq)
			}
			plain = append(plain, pt...)
			if len(plain) > MaxMessageBytes {
				return nil, msgErr("düz metin boyut sınırını aşıyor")
			}
			if final {
				break
			}
			expect++
		}
	}

	if h.suite.curve != nil {
		signed := msg[:r.off]
		sigLen := r.u16()
		sig := r.take(sigLen)
		if r.err != nil {
			return nil, r.err
		}
		if err := verifySignature(h, signed, sig); err != nil {
			return nil, err
		}
	}
	if r.off != len(msg) {
		return nil, msgErr("iletiden sonra fazladan %d bayt", len(msg)-r.off)
	}
	return plain, nil
}

func verifySignature(h *esdkHeader, signed, sig []byte) error {
	pubB64, ok := h.context["aws-crypto-public-key"]
	if !ok {
		return msgErr("imzalı takımda aws-crypto-public-key bağlamda yok")
	}
	raw, err := base64.StdEncoding.DecodeString(pubB64)
	if err != nil {
		return msgErr("imza açık anahtarı base64 değil")
	}
	x, y := elliptic.UnmarshalCompressed(h.suite.curve, raw)
	if x == nil {
		return msgErr("imza açık anahtarı geçersiz")
	}
	pub := &ecdsa.PublicKey{Curve: h.suite.curve, X: x, Y: y}
	hh := h.suite.sigHash.New()
	hh.Write(signed)
	if !ecdsa.VerifyASN1(pub, hh.Sum(nil), sig) {
		return msgErr("ileti imzası tutmuyor")
	}
	return nil
}
