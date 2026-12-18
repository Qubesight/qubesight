// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/qubesight/control-plane/internal/auth"
)

type VectorConfigHandler struct {
	ConfigFile string
	// Restart restarts Vector after the configuration is written (replaced in tests).
	Restart func()
}

func NewVectorConfigHandler() *VectorConfigHandler {
	h := &VectorConfigHandler{
		ConfigFile: "/etc/qubesight/vector/vector.yaml", // mapped to ./pipeline/vector/vector.yaml in docker-compose
	}
	h.Restart = h.restartVector
	return h
}

// vectorConfigMaxBytes: the largest body the raw configuration editor accepts (the product's own configuration is ~ 60 KiB).
const vectorConfigMaxBytes = 1 << 20

// The components the raw Vector configuration editor allows: the product's pipeline (syslog/SNMP -> parsing -> Kafka) depends only on these. Components that run commands (exec, journald, stdin), read/write local files
// (file, docker_logs, host_metrics), send data to an arbitrary destination over the network (http, socket output...) or run code (lua), and secret providers (secret.*, exec backend)
// CANNOT appear in the configuration: this endpoint is for administrators, but writing the configuration could turn into running commands in the Vector container.
var (
	vectorAllowedTop = map[string]bool{"data_dir": true, "api": true, "sources": true, "transforms": true, "sinks": true}
	// internal_metrics -> prometheus_exporter: Vector's own metrics (events it dropped because it could not write to Kafka = the log loss alarm, worker/vectordrops.go).
	// prometheus_exporter can read only internal_metrics sources (validateVectorConfig): event data cannot be exposed outward this way.
	vectorAllowedSources = map[string]bool{"socket": true, "syslog": true, "kafka": true, "internal_metrics": true}
	vectorAllowedTrans   = map[string]bool{"remap": true, "filter": true, "route": true, "dedupe": true, "sample": true, "throttle": true, "reduce": true} // reduce: summary of the sources the allow list rejected
	vectorAllowedSinks   = map[string]bool{"kafka": true, "console": true, "blackhole": true, "prometheus_exporter": true}
)

func allowListText(m map[string]bool) string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return strings.Join(ks, ", ")
}

// validateVectorConfig verifies that the raw Vector configuration is valid YAML and contains only allowed top-level keys and component types.
func validateVectorConfig(cfg string) error {
	var doc map[string]interface{}
	if err := yaml.Unmarshal([]byte(cfg), &doc); err != nil {
		return fmt.Errorf("geçersiz YAML: %v", err)
	}
	if len(doc) == 0 {
		return fmt.Errorf("yapılandırma boş")
	}
	for k := range doc {
		if !vectorAllowedTop[k] {
			return fmt.Errorf("izin verilmeyen üst anahtar %q (izinli: %s)", k, allowListText(vectorAllowedTop))
		}
	}
	check := func(section string, allowed map[string]bool) error {
		raw, ok := doc[section]
		if !ok || raw == nil {
			return nil
		}
		comps, ok := raw.(map[string]interface{})
		if !ok {
			return fmt.Errorf("%s bir nesne olmalı", section)
		}
		for name, c := range comps {
			m, ok := c.(map[string]interface{})
			if !ok {
				return fmt.Errorf("%s.%s bir nesne olmalı", section, name)
			}
			typ, _ := m["type"].(string)
			if !allowed[typ] {
				return fmt.Errorf("%s.%s: izin verilmeyen bileşen türü %q (izinli: %s)", section, name, typ, allowListText(allowed))
			}
		}
		return nil
	}
	if err := check("sources", vectorAllowedSources); err != nil {
		return err
	}
	if err := check("transforms", vectorAllowedTrans); err != nil {
		return err
	}
	if err := check("sinks", vectorAllowedSinks); err != nil {
		return err
	}
	if err := checkVectorEnvInterpolation(cfg, doc); err != nil {
		return err
	}
	if err := checkKafkaSinkTargets(doc); err != nil {
		return err
	}
	return checkMetricsExporterInputs(doc)
}

// SEC-05 #11: Vector substitutes environment variables (${NAME}, ${NAME:-default}, $NAME) in the whole text BEFORE the YAML is parsed ($$ is the escape).
// So (a) the key Go sees can differ from the one Vector sees ("ty${YOK:-}pe": exec -> type: exec) and (b) the container's secrets
// (${QS_KAFKA_SASL_PASSWORD} etc.) could be written into events by a transform and carried out. Rule: only the variables the product's own template uses,
// only in their places in the template; the default value must be a plain value.
var vectorEnvAllowed = map[string]string{ // variable -> allowed path (sinks.<name>.<field>, name wildcard)
	"QS_KAFKA_BOOTSTRAP":      "sinks.*.bootstrap_servers",
	"QS_KAFKA_SASL_ENABLED":   "sinks.*.sasl.enabled",
	"QS_KAFKA_SASL_MECHANISM": "sinks.*.sasl.mechanism",
	"QS_KAFKA_SASL_USERNAME":  "sinks.*.sasl.username",
	"QS_KAFKA_SASL_PASSWORD":  "sinks.*.sasl.password",
	"QS_KAFKA_TLS_ENABLED":    "sinks.*.tls.enabled",
	"QS_KAFKA_TLS_CA_FILE":    "sinks.*.tls.ca_file",
	"QS_VECTOR_BUFFER_BYTES":  "sinks.*.buffer.max_size",
}

// vectorInterpRe is Vector's substitution syntax (0.38: $$ | ${...} | $word).
var vectorInterpRe = regexp.MustCompile(`\$\$|\$\{([^}]*)\}|\$([A-Za-z0-9_]+)`)

// vectorEnvDefaultRe: the allowed form of the default in ${NAME:-default} / ${NAME-default} (address, number, path, mechanism name).
var vectorEnvDefaultRe = regexp.MustCompile(`^[A-Za-z0-9._:/,=+-]*$`)

// vectorInterpolations returns the variable names of the substitutions in the text (except $$); an expression whose form is not recognised or whose default is not allowed
// returns an error.
func vectorInterpolations(text string) ([]string, error) {
	var names []string
	for _, m := range vectorInterpRe.FindAllStringSubmatch(text, -1) {
		if m[0] == "$$" {
			continue
		}
		if m[2] != "" {
			names = append(names, m[2])
			continue
		}
		body := m[1]
		name, rest := body, ""
		if i := strings.IndexAny(body, ":-?"); i >= 0 {
			name, rest = body[:i], body[i:]
		}
		switch {
		case rest == "":
		case strings.HasPrefix(rest, ":-"):
			rest = rest[2:]
		case strings.HasPrefix(rest, "-"):
			rest = rest[1:]
		default: // ${NAME:?error}, ${NAME?error} and unknown forms
			return nil, fmt.Errorf("ortam değişkeni ifadesi desteklenmiyor: %q", m[0])
		}
		if !vectorEnvDefaultRe.MatchString(rest) {
			return nil, fmt.Errorf("ortam değişkeni öntanımı izinsiz karakter içeriyor: %q", m[0])
		}
		names = append(names, name)
	}
	return names, nil
}

func checkVectorEnvInterpolation(cfg string, doc map[string]interface{}) error {
	names, err := vectorInterpolations(cfg)
	if err != nil {
		return err
	}
	for _, n := range names {
		if _, ok := vectorEnvAllowed[n]; !ok {
			return fmt.Errorf("ortam değişkeni %q kullanılamaz (Vector onu yapılandırmaya yerleştirir; izinli olanlar yalnız ürünün Kafka çıkışı ayarlarıdır)", n)
		}
	}
	var walk func(path []string, v interface{}) error
	walk = func(path []string, v interface{}) error {
		switch t := v.(type) {
		case map[string]interface{}:
			for k, c := range t {
				if strings.Contains(k, "$") {
					return fmt.Errorf("%s: anahtar %q '$' içeremez", strings.Join(path, "."), k)
				}
				if err := walk(append(append([]string{}, path...), k), c); err != nil {
					return err
				}
			}
		case []interface{}:
			for _, c := range t {
				if err := walk(path, c); err != nil {
					return err
				}
			}
		case string:
			ns, _ := vectorInterpolations(t)
			for _, n := range ns {
				want := strings.Split(vectorEnvAllowed[n], ".")
				ok := len(want) == len(path)
				for i := 0; ok && i < len(want); i++ {
					ok = want[i] == "*" || want[i] == path[i]
				}
				if !ok {
					return fmt.Errorf("%s: ortam değişkeni %q yalnız %s alanında kullanılabilir", strings.Join(path, "."), n, vectorEnvAllowed[n])
				}
			}
		}
		return nil
	}
	return walk(nil, doc)
}

// vectorKafkaTargetRe: the allowed targets of the Kafka output: the product's own broker (redpanda, on the first node) or the
// ${QS_KAFKA_BOOTSTRAP} the installation provides (all brokers in a cluster). Sending events to another address (exfiltration) cannot be done from the raw editor.
var vectorKafkaTargetRe = regexp.MustCompile(`^(\$\{QS_KAFKA_BOOTSTRAP(:?-[A-Za-z0-9._:,-]*)?\}|redpanda:[0-9]{1,5})$`)

func checkKafkaSinkTargets(doc map[string]interface{}) error {
	sinks, _ := doc["sinks"].(map[string]interface{})
	for name, c := range sinks {
		m, ok := c.(map[string]interface{})
		if !ok || m["type"] != "kafka" {
			continue
		}
		bs, _ := m["bootstrap_servers"].(string)
		if !vectorKafkaTargetRe.MatchString(strings.TrimSpace(bs)) {
			return fmt.Errorf("sinks.%s: kafka çıkışı yalnız ürünün kendi aracısına yazabilir (${QS_KAFKA_BOOTSTRAP} ya da redpanda:PORT), %q değil", name, bs)
		}
	}
	return nil
}

// checkMetricsExporterInputs: the inputs of a prometheus_exporter output can be only internal_metrics sources or remap transforms all of whose inputs are
// internal_metrics sources (qs_metrics_tag: the digest label of the loaded configuration, vectorcheck). Log events
// are not exposed over HTTP.
func checkMetricsExporterInputs(doc map[string]interface{}) error {
	metricSources := map[string]bool{}
	if srcs, ok := doc["sources"].(map[string]interface{}); ok {
		for name, c := range srcs {
			if m, ok := c.(map[string]interface{}); ok && m["type"] == "internal_metrics" {
				metricSources[name] = true
			}
		}
	}
	// A single step: if all inputs of a remap are internal_metrics sources its output is metrics only. A chain (from transform to transform) is not accepted.
	metricOnly := map[string]bool{}
	for k := range metricSources {
		metricOnly[k] = true
	}
	if trs, ok := doc["transforms"].(map[string]interface{}); ok {
		for name, c := range trs {
			m, ok := c.(map[string]interface{})
			if !ok || m["type"] != "remap" {
				continue
			}
			ins, _ := m["inputs"].([]interface{})
			all := len(ins) > 0
			for _, in := range ins {
				if s, _ := in.(string); !metricSources[s] {
					all = false
				}
			}
			if all {
				metricOnly[name] = true
			}
		}
	}
	metricSources = metricOnly
	sinks, _ := doc["sinks"].(map[string]interface{})
	for name, c := range sinks {
		m, ok := c.(map[string]interface{})
		if !ok || m["type"] != "prometheus_exporter" {
			continue
		}
		inputs, _ := m["inputs"].([]interface{})
		if len(inputs) == 0 {
			return fmt.Errorf("sinks.%s: prometheus_exporter girdisi yok", name)
		}
		for _, in := range inputs {
			if s, _ := in.(string); !metricSources[s] {
				return fmt.Errorf("sinks.%s: prometheus_exporter yalnız internal_metrics kaynağını okuyabilir (%v değil)", name, in)
			}
		}
	}
	return nil
}

// Internal forwarding token (QSINT): lines the control plane resends to Vector skip the ingest source allow list with this token
// (ingest_allowlist.go). The token is embedded as text in vector.yaml; since the GET that reads the raw configuration is open to every role (analyst, dba, auditor)
// the token is hidden in the response: someone who knew it could write a forged audit event from an address outside the allow list.
var vectorInternalTokenRe = regexp.MustCompile(`qi\.t\s*==\s*"([0-9a-f]{64})"`)

// vectorTokenRedacted is the placeholder put in place of the token in the GET response. Since it is not 64 hexadecimal characters it never matches the value Vector
// reads from the QSINT prefix (even if written by mistake the gate stays closed); POST replaces it with the real token in the file.
const vectorTokenRedacted = "GIZLI-IC-ILETIM-BELIRTECI"

// redactVectorConfig replaces the internal forwarding token in the configuration (everywhere it occurs) with the placeholder.
func redactVectorConfig(cfg string) string {
	for _, m := range vectorInternalTokenRe.FindAllStringSubmatch(cfg, -1) {
		cfg = strings.ReplaceAll(cfg, m[1], vectorTokenRedacted)
	}
	return cfg
}

// restoreVectorConfigToken replaces the placeholder in the configuration coming from the editor with the real token in the current file: when the configuration
// GET hid is saved back as it is, internal forwarding keeps working.
func restoreVectorConfigToken(posted, current string) (string, error) {
	if !strings.Contains(posted, vectorTokenRedacted) {
		return posted, nil
	}
	m := vectorInternalTokenRe.FindStringSubmatch(current)
	if m == nil {
		return "", fmt.Errorf("yapılandırmadaki gizli iç iletim belirteci geri konamadı (şu anki dosyada belirteç yok)")
	}
	return strings.ReplaceAll(posted, vectorTokenRedacted, m[1]), nil
}

// writeFileAtomic writes the content to a temporary file in the same directory and moves it into place: so that Vector does not read a half-written file.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".vector-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func (h *VectorConfigHandler) Handle(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		data, err := os.ReadFile(h.ConfigFile)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"config": redactVectorConfig(string(data))})
		return
	}

	if r.Method == http.MethodPost {
		// Writing the raw configuration redefines the whole pipeline (the Vector that parses all monitored database traffic): administrator only. (auth.Decide also ties the write
		// requests of this path to the administrator; this is the second lock.)
		user, ok := auth.UserFromContext(r.Context())
		if !ok || user == nil {
			writeJSONErrorLoc(w, http.StatusUnauthorized, L("yetkisiz", "unauthorized"))
			return
		}
		if auth.NormalizeRole(user.Role) != auth.RoleAdmin {
			writeJSONErrorLoc(w, http.StatusForbidden, L("bu işlem yönetici yetkisi gerektirir", "Action requires administrator privileges"))
			return
		}

		var payload map[string]string
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, vectorConfigMaxBytes)).Decode(&payload); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek gövdesi", "invalid request body"))
			return
		}

		configStr, ok := payload["config"]
		if !ok {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("config alanı eksik", "missing config field"))
			return
		}
		if err := validateVectorConfig(configStr); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("yapılandırma reddedildi: ", "configuration rejected: ", err))
			return
		}
		if strings.Contains(configStr, vectorTokenRedacted) {
			current, _ := os.ReadFile(h.ConfigFile)
			restored, err := restoreVectorConfigToken(configStr, string(current))
			if err != nil {
				writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("yapılandırma reddedildi: ", "configuration rejected: ", err))
				return
			}
			configStr = restored
		}

		if err := writeFileAtomic(h.ConfigFile, []byte(configStr), 0o644); err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}

		// Vector --watch-config should pick it up automatically, but we can also force restart if needed
		if h.Restart != nil {
			h.Restart()
		}

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
		return
	}

	writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
}

func (h *VectorConfigHandler) restartVector() {
	resp, err := dockerClient(dockerSocketFor("qubesight_vector")).Post("http://unix/containers/qubesight_vector/restart", "application/json", nil)
	if err != nil {
		fmt.Printf("Failed to restart vector container: %v\n", err)
		return
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	fmt.Printf("Vector restart response: %s\n", string(b))
}
