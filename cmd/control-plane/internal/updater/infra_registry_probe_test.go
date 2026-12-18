// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// The registry question of the image sources ("can this server pull the image?") on Docker and on Podman (2.0.141 AWS test, defect D5): Podman's compatibility API has no
// /distribution endpoint, so the answer "no" came out on every Podman host and every row whose image is not on the host said "no image".

// engineSocket serves a fake engine on a unix socket and points DOCKER_HOST at it.
func engineSocket(t *testing.T, h http.Handler) {
	t.Helper()
	dir, err := os.MkdirTemp("", "qs-sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("no unix socket here: %v", err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	t.Setenv("DOCKER_HOST", "unix://"+sock)
}

const probeRef = "docker.io/library/alpine@sha256:" + "69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc"

func TestRegistryProbeDockerAnswersYesOrNo(t *testing.T) {
	engineSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "Docker/29.1.3 (linux)")
		if strings.HasSuffix(r.URL.Path, "/json") && strings.Contains(r.URL.Path, "69447917") {
			w.Write([]byte(`{"Descriptor":{}}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"message":"Get \"https://registry-1.docker.io/v2/\": dial tcp: lookup registry-1.docker.io: no such host"}`))
	}))
	if got := daemonRegistryProbe(context.Background(), probeRef); got != registryYes {
		t.Fatalf("docker resolved the reference: %v", got)
	}
	if got := daemonRegistryProbe(context.Background(), "docker.io/library/nothing:1"); got != registryNo {
		t.Fatalf("docker could not reach the registry: %v", got)
	}
}

// Podman: the endpoint is missing. The engine cannot be asked, which is not "no".
func TestRegistryProbePodmanCannotBeAskedAndThatIsNotNo(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"server header": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Server", "Libpod/5.4.0 (linux)")
			http.NotFound(w, r)
		},
		"version components": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/version" {
				w.Write([]byte(`{"Platform":{"Name":"linux/amd64/rocky-9.6"},"Components":[{"Name":"Podman Engine","Version":"5.4.0"}]}`))
				return
			}
			http.NotFound(w, r) // plain "404 page not found", no server header
		},
	} {
		t.Run(name, func(t *testing.T) {
			engineSocket(t, h)
			if got := daemonRegistryProbe(context.Background(), probeRef); got != registryUnknown {
				t.Fatalf("a Podman engine must answer 'unknown', got %v", got)
			}
			if !registryReachable(context.Background(), probeRef) {
				t.Fatal("unknown is not 'unreachable': the MinIO build decision must not say no on Podman")
			}
		})
	}
	// a Docker daemon whose endpoint says 404 (manifest unknown) is a real no
	engineSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "Docker/29.1.3 (linux)")
		if r.URL.Path == "/version" {
			w.Write([]byte(`{"Platform":{"Name":"Docker Engine - Community"},"Components":[{"Name":"Engine"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"message":"manifest unknown"}`))
	}))
	if got := daemonRegistryProbe(context.Background(), probeRef); got != registryNo {
		t.Fatalf("docker said manifest unknown: %v", got)
	}
}

func TestRegistryProbeWithoutAnEngineSocketIsNo(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix:///nonexistent/qs-test.sock")
	if got := daemonRegistryProbe(context.Background(), probeRef); got != registryNo {
		t.Fatalf("no socket: %v", got)
	}
}

func stubRegistry(t *testing.T, a registryAnswer) {
	t.Helper()
	old := registryProbe
	registryProbe = func(context.Context, string) registryAnswer { return a }
	t.Cleanup(func() { registryProbe = old })
}

// the source decision of an image that is neither on the host nor in an archive
func TestImgProbeSourceFollowsTheRegistryAnswer(t *testing.T) {
	for _, c := range []struct {
		ans       registryAnswer
		src       string
		unchecked bool
	}{{registryYes, "pull", false}, {registryUnknown, "pull", true}, {registryNo, "missing", false}} {
		h := newIdentityHarness(t, nil)
		os.Remove(h.archive) // no archive, not on the host
		stubRegistry(t, c.ans)
		s, err := h.eng.imgProbe(context.Background(), h.ref)
		if err != nil || s.Source != c.src || s.PullUnchecked != c.unchecked {
			t.Fatalf("answer %v: source %q unchecked %v err %v", c.ans, s.Source, s.PullUnchecked, err)
		}
	}
}

type pullFailing struct {
	*helperSim
	pulls []string
}

func (p *pullFailing) PullImage(ctx context.Context, ref string) error {
	p.pulls = append(p.pulls, ref)
	return errors.New("pull access denied")
}

// the helpers row on a Podman host that does not hold the alpine image: it is runnable (not "no image"), the step tries the pull, and when that fails it stops before any
// container is touched and says that the engine could not be asked beforehand
func TestInfraHelpers_OnPodmanTheMissingAlpineImageIsAPullNotNoImage(t *testing.T) {
	h, eng := helpersEngine(t, true)
	h.fakeDocker.mu.Lock()
	id := h.fakeDocker.images[infraupg.InitHelperRef]
	delete(h.fakeDocker.images, infraupg.InitHelperRef)
	delete(h.fakeDocker.known, id)
	h.fakeDocker.mu.Unlock()

	stubRegistry(t, registryNo) // an offline host (or an engine that answered no)
	v, _ := eng.InfraPreview(context.Background(), helpersReq())
	row := rowOf(t, v.Overview, infraupg.SvcHelpers)
	if row.Runnable || !hasBlock(row.Blocks, "no_image") {
		t.Fatalf("offline: the row must say no image: %+v", row)
	}

	stubRegistry(t, registryUnknown) // Podman
	v, _ = eng.InfraPreview(context.Background(), helpersReq())
	row = rowOf(t, v.Overview, infraupg.SvcHelpers)
	if !row.Runnable || hasBlock(row.Blocks, "no_image") || row.Image != "pull" {
		t.Fatalf("podman: the row must be runnable with a pull source: %+v", row)
	}
	pf := &pullFailing{helperSim: h}
	eng.Docker = pf
	run := startSuite(t, eng, helpersReq())
	if run.State != "failed" || len(pf.pulls) != 1 {
		t.Fatalf("the pull must be attempted once and its failure stops the step: state=%s pulls=%v err=%s", run.State, pf.pulls, run.ErrorEN)
	}
	if !strings.Contains(run.ErrorEN, "cannot say beforehand whether the registry is reachable") || !strings.Contains(run.ErrorEN, "--stage-infra-images") {
		t.Fatalf("the text must say the engine could not be asked and what to do: %s", run.ErrorEN)
	}
	if got := h.file(t, infraComposeFile); got != helpersOldCompose {
		t.Fatalf("nothing may change when the image could not be delivered:\n%s", got)
	}
	for _, o := range h.opLog() {
		if strings.HasPrefix(o, "recreate ") {
			t.Fatalf("no container may be touched: %s", o)
		}
	}
}

func hasBlock(bs []infraupg.BlockView, code string) bool {
	for _, b := range bs {
		if b.Code == code {
			return true
		}
	}
	return false
}
