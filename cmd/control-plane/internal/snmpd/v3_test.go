// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

const v3LEEF = "LEEF:1.0|IBM|Guardium|11.5|v3-test|devTime=2026-09-10 12:00:00|src=10.1.1.1|dbUser=v3user|sql=SELECT 1 -- v3 test"

func TestV3NoAuthNoPriv(t *testing.T) {
	cfg := V3Config{Enabled: true, User: "qsuser"}
	leef, err := cfg.ParseV3Trap(EncodeV3Trap("qsuser", "", "", v3LEEF))
	if err != nil {
		t.Fatalf("noAuthNoPriv: %v", err)
	}
	if len(leef) != 1 || leef[0] != v3LEEF {
		t.Errorf("leef=%v", leef)
	}
}

func TestV3AuthPrivAES(t *testing.T) {
	cfg := V3Config{
		Enabled: true, User: "qsuser",
		AuthProto: "SHA", AuthPassword: "AuthSifre123",
		PrivProto: "AES128", PrivPassword: "PrivSifre456",
	}
	pkt := EncodeV3Trap("qsuser", "AuthSifre123", "PrivSifre456", v3LEEF)
	leef, err := cfg.ParseV3Trap(pkt)
	if err != nil {
		t.Fatalf("authPriv AES: %v", err)
	}
	if len(leef) != 1 || !strings.Contains(leef[0], "v3 test") {
		t.Errorf("leef=%v", leef)
	}

	// A wrong auth password must be rejected
	bad := V3Config{Enabled: true, User: "qsuser", AuthProto: "SHA", AuthPassword: "YANLIS", PrivProto: "AES128", PrivPassword: "PrivSifre456"}
	if _, err := bad.ParseV3Trap(pkt); err == nil {
		t.Error("yanlış auth şifresi kabul edildi")
	}
	// A wrong user must be rejected
	wrongUser := V3Config{Enabled: true, User: "baskasi", AuthProto: "SHA", AuthPassword: "AuthSifre123", PrivProto: "AES128", PrivPassword: "PrivSifre456"}
	if _, err := wrongUser.ParseV3Trap(pkt); err == nil {
		t.Error("yanlış kullanıcı kabul edildi")
	}
}

func TestV3ServerEndToEnd(t *testing.T) {
	sink, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan string, 2)
	go func() {
		c, err := sink.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 8192)
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		n, _ := c.Read(buf)
		received <- string(buf[:n])
	}()

	srv := New("127.0.0.1:0", "", sink.Addr().String())
	srv.SetV3Config(V3Config{
		Enabled: true, User: "qsuser",
		AuthProto: "SHA", AuthPassword: "AuthSifre123",
		PrivProto: "AES128", PrivPassword: "PrivSifre456",
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()

	udpAddr, _ := net.ResolveUDPAddr("udp", srv.conn.LocalAddr().String())
	conn, err := net.DialUDP("udp", nil, udpAddr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(EncodeV3Trap("qsuser", "AuthSifre123", "PrivSifre456", v3LEEF)); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-received:
		if !strings.Contains(withoutReservedBlock(got), v3LEEF) {
			t.Fatalf("vector'e giden: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("v3 trap işlenmedi")
	}

	st := srv.Stats()
	if st["traps_total"].(uint64) != 1 || st["v3_enabled"].(bool) != true {
		t.Fatalf("stats: %v", st)
	}
}

func TestRealGuardiumPacket(t *testing.T) {
	rawHex := `
30 82 02 66 02 01 03 30  11 02 04 74 8b b4 7e 02
03 00 ff e3 04 01 03 02  01 03 04 3b 30 39 04 0b
80 00 1f 88 03 00 50 56  b2 a9 11 02 01 01 02 04
07 ce 2a 77 04 09 71 75  62 65 73 69 67 68 74 04
0c 62 81 80 bc 11 df 32  3a 37 1e 88 93 04 08 60
30 c0 d6 96 5c 6d 88 04  82 02 0f ed b7 a2 24 7f
3f c1 50 36 3e 7c d9 3a  97 ad 2c b8 61 31 7e 90
ab 81 63 4d 82 42 0d 73  7b 69 20 9d 21 d2 09 87
f6 1a b9 9e 5a 02 cf 7f  cc d6 60 24 d3 ea a2 36
aa 94 c6 69 22 0b f0 1a  5b 65 11 62 50 25 eb cd
a9 7f 96 ab 2b 99 5c 9c  53 1c 11 da 9f 3a 4b 8d
e8 d3 4f 04 86 bb c6 bd  b5 51 c9 f8 47 96 fb e5
11 05 43 2f 0d 0d 57 97  c9 73 2b 18 8b 86 49 03
59 aa 71 e5 58 4e 76 de  ea 86 54 62 62 4f cd ec
f5 40 55 fd d1 fe a6 eb  a0 eb d2 24 96 1b cb b7
72 57 b0 69 ff 43 99 b1  56 05 de fa b8 cc ff 37
03 27 3f 31 87 a3 ce 6e  37 a7 f4 17 bc ca 38 a9
56 65 d6 f4 4c 36 1f cc  31 f2 2e f2 3a 8c f7 54
70 a5 22 fa 8c d2 5d 29  f0 fb 7b 08 65 7c 79 89
70 4e 2e ba 62 92 4f 5b  ba 18 b6 af b8 e9 d2 f9
00 f4 bc 3c 9e 45 a0 0d  b2 a2 3d ba 2f f3 f8 38
c9 91 01 ef c6 0a 98 7b  3e 5d 23 fb f1 4c 71 b9
12 d5 c1 a3 33 0a 77 9a  2b 23 59 16 40 f5 54 fb
70 08 04 46 b7 e3 3c 31  34 75 d7 12 ee 97 50 1f
a3 39 1a 02 49 14 a1 85  ba 06 0f b0 98 a1 8b 60
09 a5 ca 7c ba c7 9d 78  8b 24 50 7e c1 26 dd 7c
96 83 b7 43 47 d2 75 aa  90 3d 23 80 cc ae 74 14
ac 4b cb e7 23 6b 15 f6  c0 8f a0 23 a1 e9 3a 56
0c da 56 94 6a e6 e7 fa  65 9b bb ae 3c 09 9d 34
55 72 9f 88 92 ef 18 68  1d 5a 8f 2b e4 6f 72 1e
26 e4 84 f4 1e 7d 94 03  69 c3 a2 90 83 e0 ef d5
a5 ec 2c 3a b5 9b 2a 74  66 09 18 15 f7 f9 19 8f
27 fe ad d0 fa 05 20 c0  ed 19 48 ac bc c6 ad 04
26 2d a0 02 0b dc c3 03  56 c1 f4 cf 00 06 dd dc
54 27 37 7c c7 d0 b0 60  ec 5e 81 f3 36 19 e7 f1
8e b5 b5 be 5c 2f 67 a7  3c fd d7 fe 48 7f f3 9a
09 5a db 32 d3 e3 9d 6f  f6 ad b2 f5 77 ed 99 18
f5 e1 b7 ce 55 0c 9c 3d  62 fc 2d 0c da 80 1d 83
b8 76 32 6c 3d 09 10 f9  d9 5c`

	cleaned := strings.ReplaceAll(rawHex, " ", "")
	cleaned = strings.ReplaceAll(cleaned, "\n", "")
	cleaned = strings.ReplaceAll(cleaned, "\r", "")
	cleaned = strings.ReplaceAll(cleaned, "\t", "")

	var pkt []byte
	for i := 0; i < len(cleaned); i += 2 {
		var b byte
		fmt.Sscanf(cleaned[i:i+2], "%02x", &b)
		pkt = append(pkt, b)
	}

	// Test directly what key is generated, what zeroed message is, etc.
	msg, _, err := readTLV(pkt)
	t.Logf("msg tag=%d len=%d, err=%v", msg.tag, len(msg.content), err)
	fields, _ := parseChildren(msg.content)
	usm, _, _ := readTLV(fields[2].content)
	usmFields, _ := parseChildren(usm.content)
	engineID := usmFields[0].content
	userName := string(usmFields[3].content)
	_ = userName
	authParams := usmFields[4].content
	privParams := usmFields[5].content
	_ = privParams

	dec := func(enc string) string {
		data, _ := base64.StdEncoding.DecodeString(enc)
		sum := sha256.Sum256([]byte("qubesight-dev-guardium-secret"))
		block, _ := aes.NewCipher(sum[:])
		gcm, _ := cipher.NewGCM(block)
		if len(data) < gcm.NonceSize() {
			return ""
		}
		pt, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], nil)
		if err != nil {
			return "ERROR: " + err.Error()
		}
		return string(pt)
	}
	cliPassEnc := "R6XoKzB1TQimteA+VZNQQeX/o0HQ2/Ds9rp3freHOR2SI5j9Wg=="
	t.Logf("DECRYPTED Guardium CLI Pass: %q", dec(cliPassEnc))
	authEnc := "dfS1OJK5ZbzWpACb5J1RPZEKZ80AjRrVXbDJ5MDRNX/YGBThKlMOEldMkQ=="
	privEnc := "e3P7NaW9kxsp7Ik7Bqrepj5ZSp+8sOmkytV+FkiX793TqadiW14let3UAw=="
	t.Logf("DECRYPTED DB AuthPass: %q", dec(authEnc))
	t.Logf("DECRYPTED DB PrivPass: %q", dec(privEnc))

	// Test HMAC directly
	zeroed := make([]byte, len(pkt))
	copy(zeroed, pkt)
	authOff := bytes.Index(zeroed, authParams)
	t.Logf("authOff=%d, len=%d", authOff, len(authParams))
	for i := 0; i < len(authParams) && i < 12; i++ {
		zeroed[authOff+i] = 0
	}

	key := localizeKey("AuthPassword", engineID, sha1.New)
	mac := hmac.New(sha1.New, key)
	mac.Write(zeroed)
	want := mac.Sum(nil)[:12]
	t.Logf("HMAC with AuthPassword: %x (target: %x) match=%v", want, authParams, hmac.Equal(want, authParams))

	boots, _ := decodeInt(usmFields[1].content)
	engineTime, _ := decodeInt(usmFields[2].content)
	t.Logf("boots=%d, engineTime=%d, salt=%x", boots, engineTime, privParams)

	cfg := V3Config{
		Enabled:      true,
		User:         "qubesight",
		AuthProto:    "SHA",
		AuthPassword: "AuthPassword123",
		PrivProto:    "AES",
		PrivPassword: "PrivPassword123",
	}
	leefs, err := cfg.ParseV3Trap(pkt)
	t.Logf("cfg.ParseV3Trap result: err=%v, leefs=%v", err, leefs)
	if err != nil {
		t.Fatalf("ParseV3Trap failed: %v", err)
	}
	if len(leefs) == 0 {
		t.Fatalf("No LEEF extracted!")
	}
	t.Logf("SUCCESSFULLY EXTRACTED LEEF: %s", leefs[0])
}
