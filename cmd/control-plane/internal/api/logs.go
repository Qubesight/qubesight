// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/secrets"
	"github.com/qubesight/control-plane/internal/updater"
)

// Operations -> Live Logs. For security the Docker socket is connected only to the update service; the control plane does not have it. Live logs therefore come
// from the update service (GET /v1/logs/{service}, with a token): the service is on an allow list, its currently running replica is found
// by compose labels (side-by-side switching changes the names: qubesight-control-plane-2, qubesight-node-... on a wizard node). The control plane relays the stream as SSE
// and masks every line a second time.
//
// On a node without an update service (a node installed with the wizard in a cluster) the request is forwarded to the source node (same path as patch_cluster_proxy.go):
// the screen says "no live log on this node" and shows the source node's logs. If there is no cluster or the source cannot be reached only the special socketless paths
// remain: the worker's own HTTP log stream and the Restore MySQL performance_schema error log.

type LogStreamer struct {
	// p is the update service client and the source node relay; if nil or p.base is empty there is no update service on this node.
	p *patchAdmin
	// sourceTarget gives the address of the source node (tests replace it); if nil p.sourceNodeTarget is used.
	sourceTarget func(ctx context.Context) (*url.URL, *tls.Config, error)
}

// logServiceRe: the service name is appended to the update service's path; "/", "?", "#", ".." or a space would break the path and query.
var logServiceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

const (
	logStreamTail = 50
	// logStreamMaxDuration is the longest duration of a single stream (the update service cuts it at 30 minutes; the browser reconnects).
	logStreamMaxDuration = 31 * time.Minute
)

func NewLogStreamer() (*LogStreamer, error) {
	return &LogStreamer{}, nil
}

// RegisterLogRoutes sets up the Live Logs endpoints: the service list (those installed on this node) and the SSE stream. Authorization: audit_logs capability;
// an auditor cannot watch raw infrastructure logs (auth.Decide rule 6.2 and the second lock in the handler).
func (a *Assurance) RegisterLogRoutes(mux *http.ServeMux, cap func(capabilities.CapabilityID, http.HandlerFunc) http.HandlerFunc) {
	ls := &LogStreamer{p: &patchAdmin{
		a:     a,
		base:  strings.TrimRight(strings.TrimSpace(os.Getenv("UPDATER_URL")), "/"),
		token: updaterToken(),
		client: &http.Client{Transport: &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
			ResponseHeaderTimeout: 30 * time.Second, // the service list runs docker ps/inspect for each service
			MaxIdleConnsPerHost:   4,
			DisableCompression:    true,
		}},
	}}
	mux.HandleFunc("GET /api/v1/system/logs", cap(capabilities.CapAuditLogs, ls.viaSource(ls.StreamLogsHandler, true)))
	mux.HandleFunc("GET /api/v1/system/logs/services", cap(capabilities.CapAuditLogs, ls.viaSource(ls.ServicesHandler, false)))
	mux.HandleFunc("GET /api/v1/system/logs/bundle", cap(capabilities.CapAuditLogs, ls.viaSource(ls.SupportBundleHandler, true)))
}

func (s *LogStreamer) hasUpdater() bool { return s.p != nil && s.p.base != "" }

func denyAuditor(w http.ResponseWriter, r *http.Request) bool {
	if u, ok := auth.UserFromContext(r.Context()); ok && u != nil && u.Role == auth.RoleAuditor {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":"forbidden","message":"denetçi rolü sistem altyapı günlüklerini akıtamaz","message_en":"Auditor role is not authorized to stream system infrastructure logs"}`))
		return true
	}
	return false
}

// ---- relay to the source node ----

// viaSource: if there is no update service on this node and the cluster's source node is another server the request is forwarded there (the session is in the shared PostgreSQL,
// the source node checks authorization itself; the connection is verified with the cluster's root certificate). The source node does not forward a forwarded request again.
func (s *LogStreamer) viaSource(h http.HandlerFunc, stream bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.hasUpdater() || r.Header.Get(patchForwardedHeader) != "" {
			h(w, r)
			return
		}
		target, tlsCfg, err := s.source(r.Context())
		if err != nil || target == nil {
			if err != nil {
				log.Printf("[logs] cannot forward to the source node: %v", err)
			}
			h(w, r) // no cluster or the source is this node: "no live log on this node"
			return
		}
		if stream {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(logStreamMaxDuration + time.Minute))
		}
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(target)
				pr.Out.Host = target.Host
				pr.Out.Header.Set(patchForwardedHeader, "1")
			},
			Transport: &http.Transport{
				DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				TLSClientConfig:       tlsCfg,
				ResponseHeaderTimeout: 45 * time.Second,
				DisableCompression:    true,
			},
			FlushInterval: -1,
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				log.Printf("[logs] could not reach the source node (%s): %v", target.Host, err)
				if stream {
					startSSE(w)
					writeNotice(w, logNotice{Code: "relay_unreachable", Service: r.URL.Query().Get("service"), Node: target.Hostname(), Final: false})
					return
				}
				writeJSON(w, http.StatusOK, logServicesResponse{Services: []logServiceInfo{}, Status: "relay_unreachable", Node: target.Hostname(),
					Message: "Bu düğümde canlı log yok; kaynak düğüme ulaşılamadı."})
			},
		}
		proxy.ServeHTTP(w, r)
	}
}

func (s *LogStreamer) source(ctx context.Context) (*url.URL, *tls.Config, error) {
	if s.sourceTarget != nil {
		return s.sourceTarget(ctx)
	}
	if s.p == nil {
		return nil, nil, nil
	}
	target, pool, err := s.p.sourceNodeTarget(ctx)
	if err != nil || target == nil {
		return nil, nil, err
	}
	return target, &tls.Config{RootCAs: pool, ServerName: target.Hostname(), MinVersion: tls.VersionTLS12}, nil
}

func nodeName() string { return strings.TrimSpace(os.Getenv("QUBESIGHT_NODE_NAME")) }

// ---- servis listesi ----

type logServiceInfo struct {
	Name    string `json:"name"`
	Replica string `json:"replica,omitempty"` // the container the stream will watch
	Running bool   `json:"running"`
	Via     string `json:"via"` // updater | worker | mysql
}

type logServicesResponse struct {
	Services []logServiceInfo `json:"services"`
	// Status: ok | no_updater | updater_unavailable | updater_outdated | updater_rejected | docker_unavailable | relay_unreachable
	Status  string `json:"status"`
	Node    string `json:"node,omitempty"`
	Relayed bool   `json:"relayed"` // the response is the source node's response to a request forwarded from a node without an update service
	Message string `json:"message,omitempty"`
}

var logStatusMessages = map[string]string{
	"no_updater":          "Bu düğümde canlı log yok: güncelleme servisi bu düğümde kurulu değil.",
	"updater_unavailable": "Güncelleme servisine ulaşılamıyor; canlı loglar şu an gösterilemiyor.",
	"updater_outdated":    "Bu düğümdeki güncelleme servisi canlı log sunmuyor (2.0.4 ve sonrası gerekir).",
	"updater_rejected":    "Güncelleme servisi control-plane'in belirtecini reddetti (UPDATER_API_TOKEN uyuşmuyor).",
	"docker_unavailable":  "Güncelleme servisi Docker'a ulaşamıyor.",
}

// ServicesHandler: GET /api/v1/system/logs/services - the services installed on this node (or on the relayed source node) whose live log can be watched.
func (s *LogStreamer) ServicesHandler(w http.ResponseWriter, r *http.Request) {
	if denyAuditor(w, r) {
		return
	}
	resp := logServicesResponse{Services: []logServiceInfo{}, Node: nodeName(), Relayed: r.Header.Get(patchForwardedHeader) != ""}
	resp.Status = "no_updater"
	if s.hasUpdater() {
		targets, code := s.updaterTargets(r.Context())
		resp.Status = code
		for _, t := range targets {
			resp.Services = append(resp.Services, logServiceInfo{Name: t.Service, Replica: t.Replica, Running: t.Running, Via: "updater"})
		}
	}
	// Special socketless paths, for services the update service does not provide.
	have := map[string]bool{}
	for _, sv := range resp.Services {
		have[sv.Name] = true
	}
	if !have["worker"] && strings.TrimSpace(os.Getenv("WORKER_URL")) != "" {
		resp.Services = append(resp.Services, logServiceInfo{Name: "worker", Running: true, Via: "worker"})
	}
	if !have["restore-mysql"] && strings.TrimSpace(os.Getenv("RESTORE_MYSQL_LOG_DSN")) != "" {
		resp.Services = append(resp.Services, logServiceInfo{Name: "restore-mysql", Running: true, Via: "mysql"})
	}
	resp.Message = logStatusMessages[resp.Status]
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

// updaterTargets is the update service's list; if the error code is not empty the list could not be obtained.
func (s *LogStreamer) updaterTargets(ctx context.Context) ([]updater.LogTarget, string) {
	status, data, err := s.p.do(ctx, http.MethodGet, "/v1/logs", nil, -1, nil)
	switch {
	case errors.Is(err, errUpdaterRejected):
		return nil, "updater_rejected"
	case err != nil:
		log.Printf("[logs] could not reach the update service: %v", err)
		return nil, "updater_unavailable"
	case status == http.StatusNotFound:
		return nil, "updater_outdated" // the update service before 2.0.4 has no /v1/logs
	case status == http.StatusServiceUnavailable:
		return nil, "docker_unavailable"
	case status != http.StatusOK:
		return nil, "updater_unavailable"
	}
	var body struct {
		Services []updater.LogTarget `json:"services"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, "updater_outdated"
	}
	return body.Services, "ok"
}

// ---- stream ----

// logNotice is the stream's status event (SSE "notice"): the UI translates the code; if Final it does not reconnect.
type logNotice struct {
	Code    string `json:"code"` // streaming | dropped | stream_end | not_deployed | not_running | busy | unknown_service | no_updater | ...
	Service string `json:"service,omitempty"`
	Replica string `json:"replica,omitempty"`
	Node    string `json:"node,omitempty"`
	Relayed bool   `json:"relayed,omitempty"`
	Via     string `json:"via,omitempty"`
	Reason  string `json:"reason,omitempty"`
	N       int    `json:"n,omitempty"`
	Final   bool   `json:"final,omitempty"`
}

// finalLogCodes: cases where a retry would not change the result.
var finalLogCodes = map[string]bool{"unknown_service": true, "not_deployed": true, "no_updater": true, "updater_outdated": true, "updater_rejected": true}

func startSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
}

func writeNotice(w http.ResponseWriter, n logNotice) error {
	if !n.Final && finalLogCodes[n.Code] {
		n.Final = true
	}
	b, _ := json.Marshal(n)
	if _, err := fmt.Fprintf(w, "event: notice\ndata: %s\n\n", b); err != nil {
		return err
	}
	return http.NewResponseController(w).Flush()
}

// writeLogLine writes the line as a single SSE "data:" message (line breaks are turned into spaces, secret values are masked).
func writeLogLine(w io.Writer, line string) error {
	line = strings.ReplaceAll(strings.ReplaceAll(line, "\r", ""), "\n", " ")
	_, err := fmt.Fprintf(w, "data: %s\n\n", secrets.RedactString(line))
	return err
}

func isLogService(name string) bool {
	for _, s := range updater.LogServices {
		if s == name {
			return true
		}
	}
	return false
}

// StreamLogsHandler: GET /api/v1/system/logs?service=... - the log of the currently running replica of the selected service (first the last 50 lines, then following).
func (s *LogStreamer) StreamLogsHandler(w http.ResponseWriter, r *http.Request) {
	if denyAuditor(w, r) {
		return
	}
	service := r.URL.Query().Get("service")
	if service == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("service parametresi zorunlu", "service parameter is required"))
		return
	}
	if !logServiceRe.MatchString(service) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz hizmet adı", "invalid service name"))
		return
	}
	if !isLogService(service) {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("bilinmeyen hizmet: canlı günlükler yalnız ürünün hizmetleri için vardır", "unknown service: live logs are available only for the product's services"))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("akış desteklenmiyor", "Streaming unsupported"))
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(logStreamMaxDuration + time.Minute))
	startSSE(w)
	fmt.Fprint(w, "retry: 5000\n\n")
	flusher.Flush()

	base := logNotice{Service: service, Node: nodeName(), Relayed: r.Header.Get(patchForwardedHeader) != ""}
	code := "no_updater"
	if s.hasUpdater() {
		if code = s.streamFromUpdater(w, r, service, base); code == "" {
			return
		}
	}
	// The stream could not be opened from the update service (or it is not on this node): socketless special paths.
	if service == "worker" && s.streamWorkerHTTPLogs(w, r, flusher, base) {
		return
	}
	if service == "restore-mysql" && s.streamRestoreMySQLLogs(w, r, flusher, base) {
		return
	}
	if !finalLogCodes[code] {
		fmt.Fprint(w, "retry: 15000\n\n") // temporary state: the browser retries infrequently
	}
	n := base
	n.Code = code
	_ = writeNotice(w, n)
}

// streamFromUpdater converts the update service's NDJSON stream to SSE. If the stream could not be opened it returns the reason code (empty: the stream ran and ended).
func (s *LogStreamer) streamFromUpdater(w http.ResponseWriter, r *http.Request, service string, base logNotice) string {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, fmt.Sprintf("%s/v1/logs/%s?tail=%d", s.p.base, url.PathEscape(service), logStreamTail), nil)
	if err != nil {
		return "updater_unavailable"
	}
	req.Header.Set(auth.HeaderInternalToken, s.p.token)
	resp, err := s.p.client.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return ""
		}
		log.Printf("[logs] could not reach the update service: %v", err)
		return "updater_unavailable"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var e updaterError
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			log.Printf("[logs] the update service rejected the control-plane's token (UPDATER_API_TOKEN mismatch?)")
			return "updater_rejected"
		case json.Unmarshal(raw, &e) != nil || e.Code == "":
			return "updater_outdated" // before 2.0.4: no path, plain-text 404
		case e.Code == "not_deployed" || e.Code == "not_running" || e.Code == "busy" || e.Code == "unknown_service" || e.Code == "docker_unavailable":
			return e.Code
		default:
			log.Printf("[logs] the update service did not open the stream: %d %s", resp.StatusCode, e.Code)
			return "updater_unavailable"
		}
	}
	rc := http.NewResponseController(w)
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var ev updater.LogEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		var werr error
		switch ev.Type {
		case "start":
			n := base
			n.Code, n.Replica, n.Via = "streaming", ev.Replica, "updater"
			werr = writeNotice(w, n)
		case "line":
			if werr = writeLogLine(w, ev.Line); werr == nil {
				werr = rc.Flush()
			}
		case "dropped":
			n := base
			n.Code, n.N = "dropped", ev.N
			werr = writeNotice(w, n)
		case "ping":
			if _, werr = fmt.Fprint(w, ": ping\n\n"); werr == nil {
				werr = rc.Flush()
			}
		case "end":
			n := base
			n.Code, n.Reason = "stream_end", ev.Reason
			werr = writeNotice(w, n)
		}
		if werr != nil {
			return "" // the browser left
		}
	}
	return ""
}

// streamRestoreMySQLLogs: opens the MySQL 8 error log through performance_schema; only this panel needs no remote Docker socket.
func (s *LogStreamer) streamRestoreMySQLLogs(w http.ResponseWriter, r *http.Request, flusher http.Flusher, base logNotice) bool {
	dsn := strings.TrimSpace(os.Getenv("RESTORE_MYSQL_LOG_DSN"))
	if dsn == "" {
		return false
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return false
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	err = db.PingContext(ctx)
	cancel()
	if err != nil {
		return false
	}

	// Next's development routing may buffer an open SSE response indefinitely: a bounded snapshot is returned, EventSource reconnects after 10 s.
	fmt.Fprint(w, "retry: 10000\n\n")
	rows, err := db.QueryContext(r.Context(), `SELECT CAST(LOGGED AS CHAR), PRIO, ERROR_CODE, SUBSYSTEM, DATA
			FROM performance_schema.error_log ORDER BY LOGGED DESC LIMIT 50`)
	if err != nil {
		fmt.Fprint(w, "data: [BİLGİ] Restore MySQL hata günlüğü sorgulanamadı.\n\n")
		flusher.Flush()
		return true
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var at, priority, code, subsystem, message string
		if err := rows.Scan(&at, &priority, &code, &subsystem, &message); err != nil {
			continue
		}
		lines = append(lines, at+" ["+priority+"] "+code+" "+subsystem+": "+message)
	}
	n := base
	n.Code, n.Via = "streaming", "mysql"
	_ = writeNotice(w, n)
	for i := len(lines) - 1; i >= 0; i-- {
		_ = writeLogLine(w, lines[i])
	}
	flusher.Flush()
	return true
}

// streamWorkerHTTPLogs: the worker's own log stream (without Docker; the worker keeps its own process log).
func (s *LogStreamer) streamWorkerHTTPLogs(w http.ResponseWriter, r *http.Request, flusher http.Flusher, base logNotice) bool {
	workerURL := strings.TrimRight(os.Getenv("WORKER_URL"), "/")
	if workerURL == "" {
		return false
	}
	req, err := http.NewRequestWithContext(r.Context(), "GET", workerURL+"/api/v1/worker/logs?stream=true&tail=50", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Accept", "text/event-stream")
	if tok := auth.GetInternalServiceToken(); tok != "" {
		req.Header.Set(auth.HeaderInternalToken, tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	n := base
	n.Code, n.Via = "streaming", "worker"
	_ = writeNotice(w, n)

	reader := bufio.NewReader(resp.Body)
	for {
		select {
		case <-r.Context().Done():
			return true
		default:
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			return true
		}
		redactedLine := secrets.RedactString(line)
		w.Write([]byte(redactedLine))
		if line == "\n" {
			flusher.Flush()
		}
	}
}
