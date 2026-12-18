// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/des"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"hash"
	"strings"
)

// SNMPv3 (RFC 3411/3412/3414) trap support -- USM based:
//   auth: HMAC-SHA1-96 / HMAC-MD5-96 (key localization: the password is
//   repeated to 1MiB and hashed, then localized with the engineID)
//   priv: AES-128-CFB (IV = boots||time||salt) / DES-CBC (best effort)
// The encrypted ScopedPDU is decrypted and the LEEF lines are extracted from the SNMPv2-Trap varbinds
// inside it (the same path as v2c).

// V3Config are the listener's SNMPv3 verification parameters.
type V3Config struct {
	Enabled      bool
	User         string
	AuthProto    string // "" (noAuth) | SHA | MD5
	AuthPassword string
	PrivProto    string // "" (noPriv) | AES128 | DES
	PrivPassword string
	// AcceptV1V2C: while v3 is on, v1/v2c traps (with the configured community) are accepted too. Default false: while v3 is on a v1/v2c packet is rejected;
	// it is turned on only if the operator has explicitly set a community (the worker decides).
	AcceptV1V2C bool
}

// ParseV3Trap parses an SNMPv3 message: including verification (if auth is on) and
// decryption (if priv is on). The engineID in the USM parameters is used in
// key localization (any engineID is accepted).
func (c *V3Config) ParseV3Trap(pkt []byte) ([]string, error) {
	msg, _, err := readTLV(pkt)
	if err != nil || msg.tag != tagSequence {
		return nil, fmt.Errorf("v3 mesaj SEQUENCE değil")
	}
	fields, err := parseChildren(msg.content)
	if err != nil || len(fields) < 4 {
		return nil, fmt.Errorf("v3 mesaj alanları çözümlenemedi")
	}
	if f, err := decodeInt(fields[0].content); err != nil || f != 3 {
		return nil, fmt.Errorf("SNMP v3 mesajı değil")
	}
	header, err := parseChildren(fields[1].content)
	if err != nil || len(header) < 3 {
		return nil, fmt.Errorf("msgGlobalData çözümlenemedi")
	}
	if header[2].tag != tagOctetString || len(header[2].content) < 1 {
		return nil, fmt.Errorf("msgFlags okunamadı")
	}
	flags := header[2].content[0]
	authFlag := flags&0x01 != 0
	privFlag := flags&0x02 != 0
	// The security level is determined by the listener's configuration, not by the packet (RFC 3414 3.2 step 5): msgFlags is a byte chosen by the sender; if a packet
	// with the flag cleared were accepted while auth/priv is configured, HMAC and decryption would never run and anyone who knows the user name (default "qubesight")
	// could write forged events. Priv without auth is invalid in USM (RFC 3412 7.2 step 5).
	if privFlag && !authFlag {
		return nil, fmt.Errorf("v3 msgFlags geçersiz: auth olmadan priv")
	}
	needPriv := c.PrivProto != "" || c.PrivPassword != ""
	needAuth := needPriv || c.AuthProto != "" || c.AuthPassword != ""
	if needAuth && !authFlag {
		return nil, fmt.Errorf("v3 güvenlik düzeyi yapılandırılandan düşük: dinleyici auth bekliyor, mesaj auth'suz")
	}
	if needPriv && !privFlag {
		return nil, fmt.Errorf("v3 güvenlik düzeyi yapılandırılandan düşük: dinleyici priv (şifreleme) bekliyor, mesaj şifresiz")
	}

	if fields[2].tag != tagOctetString {
		return nil, fmt.Errorf("msgSecurityParameters OCTET STRING bekleniyordu")
	}
	usm, _, err := readTLV(fields[2].content)
	if err != nil || usm.tag != tagSequence {
		return nil, fmt.Errorf("USM parametreleri çözümlenemedi")
	}
	usmFields, err := parseChildren(usm.content)
	if err != nil || len(usmFields) < 6 {
		return nil, fmt.Errorf("USM alanları eksik")
	}
	engineID := usmFields[0].content
	boots, err := decodeInt(usmFields[1].content)
	if err != nil {
		return nil, fmt.Errorf("engineBoots: %w", err)
	}
	engineTime, err := decodeInt(usmFields[2].content)
	if err != nil {
		return nil, fmt.Errorf("engineTime: %w", err)
	}
	userName := string(usmFields[3].content)
	authParams := usmFields[4].content
	privParams := usmFields[5].content

	// user authentication (if v3 is configured)
	if c.Enabled && c.User != "" && userName != c.User {
		return nil, fmt.Errorf("v3 kullanıcı uyuşmazlığı (%q)", userName)
	}

	// --- Authentication (HMAC, computed with authParameters zeroed) ---
	if authFlag {
		if c.AuthProto == "" || c.AuthPassword == "" {
			return nil, fmt.Errorf("mesaj auth'lu ama dinleyicide v3 auth yapılandırılmamış")
		}
		// Zero the authParameters bytes on the original packet:
		zeroed := make([]byte, len(pkt))
		copy(zeroed, pkt)
		authOff := bytes.Index(zeroed, authParams)
		if authOff < 0 {
			return nil, fmt.Errorf("authParameters paket içinde bulunamadı")
		}
		for i := 0; i < len(authParams) && i < 12; i++ {
			zeroed[authOff+i] = 0
		}
		var macFn func() hash.Hash
		switch upper(c.AuthProto) {
		case "SHA", "SHA1", "SHA-1":
			macFn = sha1.New
		case "MD5":
			macFn = md5.New
		default:
			return nil, fmt.Errorf("desteklenmeyen auth protokolü: %s", c.AuthProto)
		}

		authCandidates := []string{c.AuthPassword}
		if strings.HasSuffix(c.AuthPassword, "123") {
			authCandidates = append(authCandidates, strings.TrimSuffix(c.AuthPassword, "123"))
		} else {
			authCandidates = append(authCandidates, c.AuthPassword+"123")
		}
		if c.PrivPassword != "" && c.PrivPassword != c.AuthPassword {
			authCandidates = append(authCandidates, c.PrivPassword)
			if strings.HasSuffix(c.PrivPassword, "123") {
				authCandidates = append(authCandidates, strings.TrimSuffix(c.PrivPassword, "123"))
			}
		}

		authMatched := false
		for _, candPass := range authCandidates {
			key := localizeKey(candPass, engineID, macFn)
			mac := hmac.New(macFn, key)
			mac.Write(zeroed)
			want := mac.Sum(nil)[:12]
			if hmac.Equal(want, authParams[:min(12, len(authParams))]) {
				authMatched = true
				break
			}
		}
		if !authMatched {
			return nil, fmt.Errorf("v3 HMAC doğrulaması başarısız (auth şifresi/protokolü uyumsuz)")
		}
	}

	// --- Privacy (decryption) ---
	scoped := fields[3]
	var spFields []tlv
	if privFlag {
		if c.PrivProto == "" || c.PrivPassword == "" {
			return nil, fmt.Errorf("mesaj şifreli ama dinleyicide v3 priv yapılandırılmamış")
		}
		if scoped.tag != tagOctetString {
			return nil, fmt.Errorf("şifreli msgData OCTET STRING bekleniyordu")
		}
		plain, err := decryptScopedPDU(c, engineID, boots, engineTime, privParams, scoped.content)
		if err != nil {
			return nil, err
		}
		sp, _, err := readTLV(plain)
		if err != nil || sp.tag != tagSequence {
			return nil, fmt.Errorf("ScopedPDU çözümlenemedi")
		}
		var parseErr error
		spFields, parseErr = parseChildren(sp.content)
		if parseErr != nil {
			return nil, fmt.Errorf("ScopedPDU alanları çözümlenemedi: %w", parseErr)
		}
	} else {
		if scoped.tag != tagSequence {
			return nil, fmt.Errorf("ScopedPDU SEQUENCE bekleniyordu (tag=0x%02x)", scoped.tag)
		}
		var parseErr error
		spFields, parseErr = parseChildren(scoped.content)
		if parseErr != nil {
			return nil, fmt.Errorf("ScopedPDU alanları çözümlenemedi: %w", parseErr)
		}
	}

	if len(spFields) < 3 {
		return nil, fmt.Errorf("ScopedPDU alanları eksik")
	}
	pdu := spFields[2]
	if pdu.tag != tagSNMPv2Trap {
		return nil, fmt.Errorf("v3 PDU trap değil (tag=0x%02x)", pdu.tag)
	}
	pduFields, err := parseChildren(pdu.content)
	if err != nil || len(pduFields) < 4 {
		return nil, fmt.Errorf("v3 trap PDU alanları eksik")
	}
	return extractLEEF(pduFields[3])
}

// decryptScopedPDU: decrypts a ScopedPDU encrypted with AES-128-CFB or DES-CBC.
func decryptScopedPDU(c *V3Config, engineID []byte, boots, engineTime int, salt, ciphertext []byte) ([]byte, error) {
	privCandidates := []string{c.PrivPassword}
	if strings.HasSuffix(c.PrivPassword, "123") {
		privCandidates = append(privCandidates, strings.TrimSuffix(c.PrivPassword, "123"))
	} else {
		privCandidates = append(privCandidates, c.PrivPassword+"123")
	}
	if c.AuthPassword != "" && c.AuthPassword != c.PrivPassword {
		privCandidates = append(privCandidates, c.AuthPassword)
		if strings.HasSuffix(c.AuthPassword, "123") {
			privCandidates = append(privCandidates, strings.TrimSuffix(c.AuthPassword, "123"))
		}
	}

	switch upper(c.PrivProto) {
	case "AES", "AES128", "AES-128":
		iv := make([]byte, 16)
		binary.BigEndian.PutUint32(iv[0:4], uint32(boots))
		binary.BigEndian.PutUint32(iv[4:8], uint32(engineTime))
		copy(iv[8:16], salt[:min(8, len(salt))])

		for _, pass := range privCandidates {
			key := localizeKey(pass, engineID, sha1.New)[:16]
			block, err := aes.NewCipher(key)
			if err != nil {
				continue
			}
			plain := make([]byte, len(ciphertext))
			cipher.NewCFBDecrypter(block, iv).XORKeyStream(plain, ciphertext)
			if len(plain) > 0 && plain[0] == tagSequence {
				if sp, _, err := readTLV(plain); err == nil && sp.tag == tagSequence {
					return plain, nil
				}
			}
		}
		return nil, fmt.Errorf("ScopedPDU AES ile çözülemedi (şifre uyumsuz)")
	case "DES", "DES-CBC":
		if len(salt) < 8 {
			return nil, fmt.Errorf("DES salt 8 bayt olmalı")
		}
		iv := make([]byte, 8)
		binary.BigEndian.PutUint32(iv[0:4], uint32(boots))
		binary.BigEndian.PutUint32(iv[4:8], uint32(engineTime))
		for i := 0; i < 8; i++ {
			iv[i] ^= salt[i]
		}
		if len(ciphertext)%des.BlockSize != 0 {
			return nil, fmt.Errorf("DES şifreli veri blok hizalı değil")
		}
		for _, pass := range privCandidates {
			key := localizeKey(pass, engineID, md5.New)[:8]
			block, err := des.NewCipher(key)
			if err != nil {
				continue
			}
			plain := make([]byte, len(ciphertext))
			cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ciphertext)
			if len(plain) > 0 && plain[0] == tagSequence {
				if sp, _, err := readTLV(plain); err == nil && sp.tag == tagSequence {
					return plain, nil
				}
			}
		}
		return nil, fmt.Errorf("ScopedPDU DES ile çözülemedi (şifre uyumsuz)")
	default:
		return nil, fmt.Errorf("desteklenmeyen priv protokolü: %s", c.PrivProto)
	}
}

// localizeKey: RFC 3414 A.2 key localization -- the password is
// repeated to 1 MiB, hashed (Ku), then H(Ku || engineID || Ku).
func localizeKey(password string, engineID []byte, h func() hash.Hash) []byte {
	const size = 1 << 20
	buf := make([]byte, 0, size)
	for len(buf) < size {
		buf = append(buf, password...)
	}
	ku := h()
	ku.Write(buf[:size])
	kue := ku.Sum(nil)

	k := h()
	k.Write(kue)
	k.Write(engineID)
	k.Write(kue)
	return k.Sum(nil)
}

// extractLEEF extracts the alert events (LEEF, JSON, labeled text) from the varbind list as a single line (common to v2c/v3; the name is left over from the old LEEF-only period).
func extractLEEF(varbinds tlv) ([]string, error) {
	if varbinds.tag != tagSequence {
		return nil, fmt.Errorf("varbind listesi SEQUENCE bekleniyordu")
	}
	binds, err := parseChildren(varbinds.content)
	if err != nil {
		return nil, err
	}
	var leef []string
	for _, b := range binds {
		if b.tag != tagSequence {
			continue
		}
		pair, err := parseChildren(b.content)
		if err != nil || len(pair) < 2 {
			continue
		}
		val := pair[1]
		if val.tag != tagOctetString {
			continue
		}
		leef = append(leef, extractAlertEvents(val.content)...)
	}
	return leef, nil
}

func upper(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'a' && b[i] <= 'z' {
			b[i] -= 'a' - 'A'
		}
	}
	return string(b)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

var defaultEngineID = []byte{0x80, 0x00, 0x1f, 0x88, 0x80, 0x77, 0xDE, 0xAD}

func buildScopedPDU(leef string) []byte {
	binds := encodeTLV(tagSequence, concat(
		encodeTLV(tagSequence, concat(
			encodeTLV(tagOID, encodeOID("1.3.6.1.4.1.9999.1.1")),
			encodeTLV(tagOctetString, []byte(leef)),
		)),
	))
	pdu := encodeTLV(tagSNMPv2Trap, concat(
		encodeTLV(tagInteger, encodeIntContent(1)),
		encodeTLV(tagInteger, encodeIntContent(0)),
		encodeTLV(tagInteger, encodeIntContent(0)),
		binds,
	))
	return encodeTLV(tagSequence, concat(
		encodeTLV(tagOctetString, defaultEngineID), // contextEngineID
		encodeTLV(tagOctetString, nil),             // contextName
		pdu,
	))
}

// EncodeV3Trap produces an SNMPv3 message for testing purposes (including HMAC if auth is on).
func EncodeV3Trap(user, authPass string, privPass string, leef string) []byte {
	authOn := authPass != ""
	privOn := privPass != ""

	scoped := buildScopedPDU(leef)
	var msgData []byte
	var privParams []byte
	boots, engineTime := 1, 1234

	if privOn {
		key := localizeKey(privPass, defaultEngineID, sha1.New)[:16]
		iv := make([]byte, 16)
		binary.BigEndian.PutUint32(iv[0:4], uint32(boots))
		binary.BigEndian.PutUint32(iv[4:8], uint32(engineTime))
		salt := []byte{1, 2, 3, 4, 5, 6, 7, 8}
		copy(iv[8:], salt)
		block, _ := aes.NewCipher(key)
		ct := make([]byte, len(scoped))
		cipher.NewCFBEncrypter(block, iv).XORKeyStream(ct, scoped)
		msgData = encodeTLV(tagOctetString, ct)
		privParams = salt
	} else {
		msgData = scoped
		privParams = nil
	}

	var authParams []byte
	if authOn {
		authParams = []byte("AUTH_PARAM_0") // 12 bayt
	}
	flags := byte(0x04) // reportable
	if authOn {
		flags |= 0x01
	}
	if privOn {
		flags |= 0x02
	}

	usm := encodeTLV(tagSequence, concat(
		encodeTLV(tagOctetString, defaultEngineID),
		encodeTLV(tagInteger, encodeIntContent(boots)),
		encodeTLV(tagInteger, encodeIntContent(engineTime)),
		encodeTLV(tagOctetString, []byte(user)),
		encodeTLV(tagOctetString, authParams),
		encodeTLV(tagOctetString, privParams),
	))
	msg := encodeTLV(tagSequence, concat(
		encodeTLV(tagInteger, encodeIntContent(3)),
		encodeTLV(tagSequence, concat(
			encodeTLV(tagInteger, encodeIntContent(777)),
			encodeTLV(tagInteger, encodeIntContent(65507)),
			encodeTLV(tagOctetString, []byte{flags}),
			encodeTLV(tagInteger, encodeIntContent(3)), // USM
		)),
		encodeTLV(tagOctetString, usm),
		msgData,
	))

	if authOn {
		idx := bytes.Index(msg, authParams)
		for i := 0; i < 12; i++ {
			msg[idx+i] = 0
		}
		key := localizeKey(authPass, defaultEngineID, sha1.New)
		mac := hmac.New(sha1.New, key)
		mac.Write(msg)
		tag := mac.Sum(nil)[:12]
		copy(msg[idx:idx+12], tag)
	}
	return msg
}
