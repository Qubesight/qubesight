// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// guardiumCLIInputSafe verifies that a value (password, user name) to be written as a LINE to Guardium's interactive CLI session contains no control characters. The CLI treats every line ending as
// the sending of an input line: a CR/LF inside the value would run an extra command line in the same session (command injection).
func guardiumCLIInputSafe(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 {
			return false
		}
	}
	return true
}

// configureGuardiumSNMPAgentCLI changes only the selected appliance's SNMP
// query agent. Never include a secret or the appliance's echoed output in an
// error: some CLI builds echo answers despite PTY ECHO=0.
func (gm *GuardiumManager) configureGuardiumSNMPAgentCLI(ctx context.Context, host, username, password string, req guardiumSNMPCommunityRequest, tr sshTrust) error {
	if req.Version == "v3" && (len(req.V3AuthPass) < 8 || len(req.V3AuthPass) > 12 || len(req.V3PrivPass) < 8 || len(req.V3PrivPass) > 20) {
		return fmt.Errorf("Guardium SNMPv3 Auth şifresi 8–12, Priv şifresi 8–20 karakter olmalı")
	}
	if req.Version == "v3" && (!guardiumCLIInputSafe(req.V3Username) || !guardiumCLIInputSafe(req.V3AuthPass) || !guardiumCLIInputSafe(req.V3PrivPass)) {
		return fmt.Errorf("Guardium SNMPv3 kullanıcı adı ve şifreleri satır sonu ya da denetim karakteri içeremez")
	}
	client, err := gm.createSSHClient(ctx, host, username, password, tr)
	if err != nil {
		return fmt.Errorf("Guardium CLI bağlantısı kurulamadı: %w", err)
	}
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return fmt.Errorf("Guardium CLI oturumu açılamadı: %w", err)
	}
	defer session.Close()
	// Match the operator's plain terminal. Guardium's ReadKey password
	// confirmation stalls with the vt100/no-echo PTY used by generic commands.
	if err := session.RequestPty("dumb", 40, 160, ssh.TerminalModes{ssh.ECHO: 1}); err != nil {
		return fmt.Errorf("Guardium CLI terminali açılamadı: %w", err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		return fmt.Errorf("Guardium CLI girişi açılamadı: %w", err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		return fmt.Errorf("Guardium CLI çıktısı açılamadı: %w", err)
	}
	if err := session.Shell(); err != nil {
		return fmt.Errorf("Guardium CLI başlatılamadı: %w", err)
	}
	output := make(chan string, 32)
	go func() {
		buffer := make([]byte, 1024)
		for {
			n, readErr := stdout.Read(buffer)
			if n > 0 {
				select {
				case output <- string(buffer[:n]):
				case <-ctx.Done():
					return
				}
			}
			if readErr != nil {
				close(output)
				return
			}
		}
	}()
	defer func() { _, _ = io.WriteString(stdin, "exit\n") }()
	wait := func(stage string, timeout time.Duration, markers ...string) (string, error) {
		deadline := time.NewTimer(timeout)
		defer deadline.Stop()
		var seen strings.Builder
		for {
			select {
			case <-ctx.Done():
				return "", fmt.Errorf("Guardium SNMP CLI %s vazgeçildi", stage)
			case <-deadline.C:
				lower := strings.ToLower(seen.String())
				return "", fmt.Errorf("Guardium SNMP CLI %s yanıtı zaman aşımına uğradı (istem: auth=%t, tekrar=%t, priv=%t, geçersiz=%t)", stage,
					strings.Contains(lower, "authentication passphrase"), strings.Contains(lower, "re-enter"),
					strings.Contains(lower, "encryption protocol"), strings.Contains(lower, "invalid") || strings.Contains(lower, "error"))
			case chunk, ok := <-output:
				if !ok {
					return "", fmt.Errorf("Guardium SNMP CLI %s oturumu kapandı", stage)
				}
				seen.WriteString(chunk)
				if seen.Len() > 16000 {
					return "", fmt.Errorf("Guardium SNMP CLI %s beklenenden uzun yanıt verdi", stage)
				}
				lower := strings.ToLower(seen.String())
				for _, marker := range markers {
					if strings.Contains(lower, strings.ToLower(marker)) {
						return seen.String(), nil
					}
				}
			}
		}
	}
	send := func(value string) error {
		// Guardium's interactive secret prompts consume LF, while CR can leave
		// the confirmation prompt waiting indefinitely after a PTY write.
		_, err := io.WriteString(stdin, value+"\n")
		if err != nil {
			return fmt.Errorf("Guardium SNMP CLI girişi gönderilemedi")
		}
		return nil
	}
	if _, err := wait("karşılama", 60*time.Second, "> "); err != nil {
		return err
	}
	if err := send("show system snmp version"); err != nil {
		return err
	}
	versionOutput, err := wait("sürüm sorgusu", 20*time.Second, "> ")
	if err != nil {
		return err
	}
	currentVersion := ""
	if strings.Contains(strings.ToLower(versionOutput), "snmp version") {
		if strings.Contains(strings.ToLower(versionOutput), "v3") {
			currentVersion = "v3"
		} else if strings.Contains(strings.ToLower(versionOutput), "v2c") {
			currentVersion = "v2c"
		}
	}
	if currentVersion == "" {
		return fmt.Errorf("Guardium SNMP sürümü CLI ile doğrulanamadı")
	}
	if req.Version == "v2c" {
		if currentVersion != "v2c" {
			if err := send("store system snmp version v2c"); err != nil {
				return err
			}
			result, err := wait("v2c sürümü", 30*time.Second, "are you sure you want to proceed", "\nok\n", "\nok\r", "\r\nok")
			if err != nil {
				return err
			}
			if strings.Contains(strings.ToLower(result), "are you sure you want to proceed") {
				if err := send("y"); err != nil {
					return err
				}
				if _, err := wait("v2c onayı", 30*time.Second, "\nok\n", "\nok\r", "\r\nok"); err != nil {
					return err
				}
			}
		}
		if err := send("store system snmp query community " + req.Community); err != nil {
			return err
		}
		result, err := wait("v2c community", 30*time.Second, "\nok\n", "\nok\r", "\r\nok", "error")
		if err != nil || strings.Contains(strings.ToLower(result), "error") {
			return fmt.Errorf("Guardium SNMP v2c community CLI ile doğrulanamadı")
		}
		return nil
	}
	if currentVersion != "v3" {
		if err := send("store system snmp version v3"); err != nil {
			return err
		}
		result, err := wait("v3 sürümü", 30*time.Second, "are you sure you want to proceed", "> ")
		if err != nil {
			return err
		}
		if strings.Contains(strings.ToLower(result), "are you sure you want to proceed") {
			if err := send("y"); err != nil {
				return err
			}
			if _, err := wait("v3 onayı", 30*time.Second, "> "); err != nil {
				return err
			}
		}
		if err := send("show system snmp version"); err != nil {
			return err
		}
		verifiedVersion, err := wait("v3 sürüm doğrulaması", 25*time.Second, "> ")
		if err != nil || !strings.EqualFold(guardiumSNMPCLIField(verifiedVersion, "SNMP Version"), "v3") {
			return fmt.Errorf("Guardium SNMPv3 sürümü CLI ile doğrulanamadı")
		}
	}
	if err := send("show system snmp user"); err != nil {
		return err
	}
	userOutput, err := wait("kullanıcı sorgusu", 25*time.Second, "> ")
	if err != nil {
		return err
	}
	currentUser := guardiumSNMPCLIField(userOutput, "SNMP v3 user")
	if currentUser != "" && !strings.EqualFold(currentUser, "NULL") {
		if err := send("store system snmp user delete"); err != nil {
			return err
		}
		result, err := wait("eski kullanıcı silme", 35*time.Second, "> ")
		if err != nil || !strings.Contains(strings.ToLower(result), "removed snmp v3 user information") || strings.Contains(strings.ToLower(result), "\nerr") {
			return fmt.Errorf("Guardium CLI mevcut SNMPv3 kullanıcısını silemedi; yeni kullanıcı oluşturulmadı")
		}
		if err := send("show system snmp user"); err != nil {
			return err
		}
		deleted, err := wait("kullanıcı silme doğrulaması", 25*time.Second, "> ")
		if err != nil {
			return err
		}
		remaining := guardiumSNMPCLIField(deleted, "SNMP v3 user")
		if remaining != "" && !strings.EqualFold(remaining, "NULL") {
			return fmt.Errorf("Guardium CLI mevcut SNMPv3 kullanıcısının silindiğini doğrulayamadı")
		}
	}
	if err := send("store system snmp user create"); err != nil {
		return err
	}
	steps := []struct {
		stage  string
		prompt string
		answer string
	}{
		{"kullanıcı adı", "Enter SNMPv3 user name:", req.V3Username},
		{"Auth protokolü", ") :", strings.ToUpper(req.V3AuthProto)},
		{"Auth şifresi", "Create authentication passphrase (8 to 12 chars):", req.V3AuthPass},
		{"Auth şifresi tekrar", "Re-enter authentication passphrase:", req.V3AuthPass},
		{"Priv protokolü", ") :", strings.ToUpper(req.V3PrivProto)},
		{"Priv şifresi", "Create encryption passphrase (8 to 20 chars):", req.V3PrivPass},
		{"Priv şifresi tekrar", "Re-enter encryption passphrase:", req.V3PrivPass},
	}
	for _, step := range steps {
		stageTimeout := 25 * time.Second
		result, err := wait(step.stage, stageTimeout, step.prompt, "already exists", "error in creating", "error in updating")
		if err != nil {
			return err
		}
		if strings.Contains(strings.ToLower(result), "already exists") {
			return fmt.Errorf("Guardium CLI eski SNMPv3 kullanıcısı silinmiş görünse de yeni kullanıcı için hâlâ mevcut diyor; cihaz durumunu yeniden kontrol edin")
		}
		if strings.Contains(strings.ToLower(result), "error in creating snmpv3 user") {
			return fmt.Errorf("Guardium CLI SNMPv3 kullanıcı istemlerini açmadan oluşturma hatası verdi; cihazın CLI/Tomcat durumunu yöneticiniz kontrol etmeli")
		}
		if strings.Contains(strings.ToLower(result), "error in") {
			return fmt.Errorf("Guardium SNMPv3 %s CLI adımı tamamlanamadı", step.stage)
		}
		// ReadKey changes terminal mode after printing the prompt. Let it finish
		// before sending the line, just as an interactive operator does.
		timer := time.NewTimer(300 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("Guardium SNMP CLI %s vazgeçildi", step.stage)
		case <-timer.C:
		}
		if err := send(step.answer); err != nil {
			return err
		}
	}
	result, err := wait("kullanıcı kaydı", 35*time.Second, "> ")
	if err != nil || strings.Contains(strings.ToLower(result), "error") {
		return fmt.Errorf("Guardium SNMPv3 kullanıcısı CLI ile oluşturulamadı")
	}
	if err := send("show system snmp user"); err != nil {
		return err
	}
	verified, err := wait("kullanıcı doğrulaması", 25*time.Second, "> ")
	if err != nil {
		return err
	}
	if guardiumSNMPCLIField(verified, "SNMP v3 user") != req.V3Username ||
		!strings.EqualFold(guardiumSNMPCLIField(verified, "authentication protocol"), req.V3AuthProto) ||
		!strings.EqualFold(guardiumSNMPCLIField(verified, "encryption protocol"), req.V3PrivProto) {
		return fmt.Errorf("Guardium SNMPv3 kullanıcı ve protokol kaydı CLI ile doğrulanamadı")
	}
	return nil
}

// Guardium prints SNMP passphrases in show output. Read only the named field;
// never include the full output in an error or log entry.
func guardiumSNMPCLIField(output, name string) string {
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && strings.EqualFold(strings.TrimSpace(key), name) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
