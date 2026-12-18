// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Command qubesight-updater is the in-app patch engine: a small service that verifies signed patch packages and
// applies them to the running stack without taking the UI or API down (see internal/updater).
//
//	qubesight-updater serve                    run the HTTP service (default; used by the compose "updater" service)
//	qubesight-updater apply [flags] FILE       verify and apply a package from the command line (break-glass / CI)
//	qubesight-updater rollback [flags]         return to the release before the last patch (break-glass)
//	qubesight-updater handover [flags]         internal: recreate the updater service from a helper container
//	qubesight-updater status                   print the installed release and the services as JSON
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/qubesight/control-plane/internal/dnsfanout"
	"github.com/qubesight/control-plane/internal/patch"
	"github.com/qubesight/control-plane/internal/updater"
)

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

type settings struct {
	listen, stateDir, stackDir, project, gatewayAdmin string
	token                                             string // what the control plane presents to this service
	gatewayToken                                      string // what this service presents to the gateway's admin listener
	maxUpload                                         int64
	group                                             string
}

func loadSettings() settings {
	cwd, _ := os.Getwd()
	s := settings{
		listen:       envOr("UPDATER_LISTEN", ":9090"),
		stateDir:     envOr("UPDATER_STATE_DIR", "/var/lib/qubesight-updater"),
		stackDir:     envOr("QUBESIGHT_STACK_DIR", cwd),
		project:      envOr("COMPOSE_PROJECT_NAME", "qubesight"),
		gatewayAdmin: envOr("GATEWAY_ADMIN_URL", "http://gateway:9091"),
		token:        updater.TokenFromEnv(),
		gatewayToken: updater.GatewayTokenFromEnv(),
		group:        envOr("UPDATER_CONSUMER_GROUP", "qubesight-enrichment-group-v2"),
		maxUpload:    8 << 30,
	}
	if v, err := strconv.ParseInt(os.Getenv("UPDATER_MAX_UPLOAD_BYTES"), 10, 64); err == nil && v > 0 {
		s.maxUpload = v
	}
	return s
}

func buildEngine(ctx context.Context, s settings) (*updater.Engine, *updater.CLI, error) {
	st, err := updater.OpenStore(s.stateDir)
	if err != nil {
		return nil, nil, fmt.Errorf("state directory %s: %w", s.stateDir, err)
	}
	trust := patch.DefaultTrustStore()
	trustDir := envOr("PATCH_TRUST_DIR", st.TrustDir())
	if err := patch.LoadTrustDir(trust, trustDir); err != nil {
		return nil, nil, fmt.Errorf("trust directory: %w", err)
	}
	// Databases and the broker that run outside this compose project (installed separately) are observed by container name:
	// UPDATER_EXTERNAL_INFRA=clickhouse=NAME,redpanda=NAME,metadata-db=NAME
	external, err := updater.ParseExternalInfra(os.Getenv("UPDATER_EXTERNAL_INFRA"))
	if err != nil {
		return nil, nil, fmt.Errorf("UPDATER_EXTERNAL_INFRA: %w", err)
	}
	cli := &updater.CLI{R: updater.ExecRunner{}, Project: s.project, StackDir: s.stackDir}
	gw := &updater.FileGateway{StateFile: st.UpstreamsFile(), AdminURL: s.gatewayAdmin, Token: s.gatewayToken}
	eng := updater.NewEngine(ctx, updater.Config{
		StackDir: s.stackDir, Project: s.project, ConsumerGroup: s.group, ExternalInfra: external,
		Limits: patch.Limits{MaxPackageBytes: s.maxUpload},
	}, st, cli, gw, trust)
	eng.TrustDir = trustDir
	return eng, cli, nil
}

func main() {
	// The update service is on a single network (ops_private); even if a network is added, the gateway/control-plane names should still resolve consistently (internal/dnsfanout).
	dnsfanout.Install()
	cmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		serve(args)
	case "apply":
		apply(args)
	case "rollback":
		rollback(args)
	case "handover":
		handover(args)
	case "status":
		status()
	case "version":
		fmt.Println(updater.Version)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (serve | apply | rollback | handover | status | version)\n", cmd)
		os.Exit(2)
	}
}

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	_ = fs.Parse(args)
	s := loadSettings()
	if s.token == "" {
		log.Fatal("[updater] UPDATER_API_TOKEN is required: the control plane authenticates to the updater with it")
	}
	if s.gatewayToken == "" {
		log.Fatal("[updater] GATEWAY_ADMIN_TOKEN is required: the updater reads the front door's routing state with it")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	eng, _, err := buildEngine(ctx, s)
	if err != nil {
		log.Fatalf("[updater] %v", err)
	}
	cleanTmp(eng.Store.TmpDir())
	// 2.0.140: the live install directory carries a "do not delete" marker (also for installs made by older versions).
	if err := updater.EnsureInstallReadme(s.stackDir); err != nil {
		log.Printf("[updater] install directory marker: %v", err)
	}
	eng.Recover()

	// Resumable uploads live on the state volume; partial ones nobody continued for an hour are removed by the sweeper.
	uploads, err := updater.OpenUploads(eng.Store.UploadsDir(), s.maxUpload)
	if err != nil {
		log.Fatalf("[updater] upload directory: %v", err)
	}
	go uploads.Run(ctx)
	// Vector watch: restarts Vector when it did not load the configuration the control plane wrote (internal/updater/vectorwatch.go).
	if envOr("UPDATER_VECTOR_WATCH", "on") != "off" {
		eng.VectorWatch = &updater.VectorWatch{Docker: eng.Docker, Busy: eng.Busy}
		go eng.VectorWatch.Run(ctx)
	}
	// Redpanda usage report: keeps the broker's daily report to the vendor switched off on installations made before 2.0.141 (internal/updater/broker_report.go).
	if envOr("UPDATER_BROKER_REPORT_WATCH", "on") != "off" {
		eng.BrokerReport = eng.NewBrokerReportWatch()
		go eng.BrokerReport.Run(ctx)
	}
	// Companion watch: moves a running assistant onto the control-plane image .env configures (internal/updater/companions.go).
	if envOr("UPDATER_COMPANION_WATCH", "on") != "off" {
		go eng.RunCompanionWatch(ctx)
	}
	// Install tuning (2.0.140): records this node's tuned limits in its install profile when a pre-2.0.140 record has none (internal/updater/install_tuning.go).
	if envOr("UPDATER_RECORD_TUNING", "on") != "off" {
		go (&updater.TuningRecorder{Docker: eng.Docker, EnvFile: eng.Cfg.EnvFile}).Run(ctx)
	}
	srv := &updater.Server{Eng: eng, Token: s.token, MaxUpload: s.maxUpload, Log: log.Default(), Uploads: uploads}
	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 120 * time.Second}
	ln, err := net.Listen("tcp", s.listen)
	if err != nil {
		log.Fatalf("[updater] listen %s: %v", s.listen, err)
	}
	log.Printf("[updater] %s listening on %s (project %s, stack %s, state %s)", updater.Version, s.listen, s.project, s.stackDir, s.stateDir)
	errc := make(chan error, 1)
	go func() { errc <- httpSrv.Serve(ln) }()
	select {
	case <-ctx.Done():
	case err := <-errc:
		log.Printf("[updater] server stopped: %v", err)
	}
	shutdown, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	_ = httpSrv.Shutdown(shutdown)
	log.Printf("[updater] stopped; an active run stays journaled and resumes on the next start")
}

func cleanTmp(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

func apply(args []string) {
	fs := flag.NewFlagSet("apply", flag.ExitOnError)
	operator := fs.String("operator", "cli", "operator name recorded in the audit trail")
	want := fs.String("sha256", "", "expected SHA-256 of the whole package file (as published by the vendor)")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: qubesight-updater apply [--operator NAME] [--sha256 HEX] FILE")
		os.Exit(2)
	}
	s := loadSettings()
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	eng, _, err := buildEngine(ctx, s)
	if err != nil {
		log.Fatalf("%v", err)
	}
	f, err := os.Open(fs.Arg(0))
	if err != nil {
		log.Fatalf("%v", err)
	}
	defer f.Close()
	rec, err := eng.Stage(ctx, f, filepath.Base(fs.Arg(0)), *operator, *want)
	if err != nil {
		fmt.Fprintf(os.Stderr, "REFUSED: %v\n", err)
		os.Exit(2)
	}
	fmt.Printf("verified: %s %s (signed by key %s, package sha256 %s)\n", rec.ID, rec.Verification.Manifest.Version, rec.Verification.SignerKeyID, rec.Verification.PackageSHA256)
	if !rec.Compatible {
		fmt.Fprintf(os.Stderr, "REFUSED: %s\n", rec.CompatError)
		os.Exit(2)
	}
	run, err := eng.Start(ctx, rec.ID, *operator)
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not start: %v\n", err)
		os.Exit(1)
	}
	follow(ctx, eng, run.ID)
}

func rollback(args []string) {
	fs := flag.NewFlagSet("rollback", flag.ExitOnError)
	operator := fs.String("operator", "cli", "operator name recorded in the audit trail")
	_ = fs.Parse(args)
	s := loadSettings()
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	eng, _, err := buildEngine(ctx, s)
	if err != nil {
		log.Fatalf("%v", err)
	}
	run, err := eng.Rollback(ctx, *operator)
	if err != nil {
		fmt.Fprintf(os.Stderr, "REFUSED: %v\n", err)
		os.Exit(2)
	}
	follow(ctx, eng, run.ID)
}

// follow prints a run's journal until it finishes and exits non-zero unless it succeeded.
func follow(ctx context.Context, eng *updater.Engine, id string) {
	after := 0
	for {
		evs, _ := eng.Store.Events(id, after, 0)
		for _, e := range evs {
			fmt.Printf("%s [%s] %s\n", e.Time, e.Level, e.Message)
			after = e.Seq
		}
		cur, _ := eng.GetRun(id)
		if cur != nil && cur.Terminal() {
			evs, _ = eng.Store.Events(id, after, 0)
			for _, e := range evs {
				fmt.Printf("%s [%s] %s\n", e.Time, e.Level, e.Message)
			}
			fmt.Printf("result: %s\n", cur.State)
			if cur.State != updater.RunSucceeded {
				os.Exit(1)
			}
			return
		}
		select {
		case <-ctx.Done():
			fmt.Fprintln(os.Stderr, "interrupted; the run stays journaled and resumes when the updater service starts")
			os.Exit(130)
		case <-time.After(time.Second):
		}
	}
}

func handover(args []string) {
	fs := flag.NewFlagSet("handover", flag.ExitOnError)
	project := fs.String("project", "qubesight", "compose project")
	dir := fs.String("stack-dir", "", "compose project directory")
	service := fs.String("service", "updater", "service to recreate")
	_ = fs.Parse(args)
	if *dir == "" || *service != "updater" {
		log.Fatal("handover needs --stack-dir and only recreates the updater service")
	}
	time.Sleep(2 * time.Second) // let the old updater finish its response and journal write
	cli := &updater.CLI{R: updater.ExecRunner{}, Project: *project, StackDir: *dir}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := cli.Recreate(ctx, *service, nil); err != nil {
		log.Fatalf("handover failed: %v", err)
	}
	log.Printf("handover: %s recreated", *service)
}

func status() {
	s := loadSettings()
	eng, _, err := buildEngine(context.Background(), s)
	if err != nil {
		log.Fatal(err)
	}
	out, _ := json.MarshalIndent(eng.State(context.Background()), "", "  ")
	fmt.Println(string(out))
}
