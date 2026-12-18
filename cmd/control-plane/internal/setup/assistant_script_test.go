// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The assistant start script of docker-compose.yml (single server, Docker and Podman) and of its copy in the setup stack, run for real with a fake llama-server:
// the context size comes from .assistant-context (only 4096, 8192, 16384 or 32768 reach the command line), a change restarts the server, a server that cannot start with a
// larger context falls back to 4096 instead of looping, and the state line carries ctx, ctxwant, memlimit and wrapper=4. The cluster node's copy has the same tests
// in ee/clusternode (render_assistant_test.go).

func composeAssistantScript(t *testing.T, rel, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", rel))
	if err != nil {
		t.Skipf("%s: %v", rel, err)
	}
	var doc struct {
		Services map[string]map[string]any `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	cmd, _ := doc.Services["assistant"]["command"].([]any)
	if len(cmd) != 1 {
		t.Fatalf("%s: the assistant command is not one script: %v", rel, cmd)
	}
	sc := strings.ReplaceAll(cmd[0].(string), "$$", "$")
	sc = strings.ReplaceAll(sc, "/var/lib/qubesight/models", dir)
	mi := filepath.Join(dir, "meminfo")
	_ = os.WriteFile(mi, []byte("MemTotal:       32000000 kB\n"), 0o644)
	sc = strings.ReplaceAll(sc, "/sys/fs/cgroup/memory.max", filepath.Join(dir, "cg2"))
	sc = strings.ReplaceAll(sc, "/sys/fs/cgroup/memory/memory.limit_in_bytes", filepath.Join(dir, "cg1"))
	sc = strings.ReplaceAll(sc, "/proc/meminfo", mi)
	return strings.ReplaceAll(sc, "/app/embed/llama-server", filepath.Join(dir, "fake-llama"))
}

type scriptRig struct {
	t   *testing.T
	dir string
	out *strings.Builder
}

func newScriptRig(t *testing.T, rel, stubBody string) (*scriptRig, string) {
	t.Helper()
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "fake-llama"), []byte("#!/bin/sh\necho \"$@\" >> "+filepath.Join(dir, "starts")+"\n"+stubBody+"\n"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "model.gguf"), []byte("m1"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, ".assistant-key"), []byte("k"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, ".model-generation"), []byte("g1\n"), 0o644)
	return &scriptRig{t: t, dir: dir, out: &strings.Builder{}}, composeAssistantScript(t, rel, dir)
}

func (r *scriptRig) start(sc string, env ...string) (*exec.Cmd, chan error) {
	cmd := exec.Command("sh", "-c", sc)
	cmd.Env = append(os.Environ(), append([]string{"ASSISTANT_POLL_SECONDS=1"}, env...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout, cmd.Stderr = r.out, r.out
	if err := cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	r.t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	return cmd, done
}

func (r *scriptRig) lines() []string {
	b, _ := os.ReadFile(filepath.Join(r.dir, "starts"))
	if strings.TrimSpace(string(b)) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (r *scriptRig) state() string {
	b, _ := os.ReadFile(filepath.Join(r.dir, ".assistant-node"))
	return strings.TrimSpace(string(b))
}

func (r *scriptRig) wait(what string, ok func() bool) {
	r.t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.t.Fatalf("timed out waiting for %s (starts=%q state=%q)\n%s", what, r.lines(), r.state(), r.out.String())
}

func ctxArg(line string) string {
	f := strings.Fields(line)
	for i := 0; i+1 < len(f); i++ {
		if f[i] == "-c" {
			return f[i+1]
		}
	}
	return ""
}

var assistantScriptSources = []string{"docker-compose.yml", "cmd/control-plane/internal/setup/stack/docker-compose.yml"}

func TestComposeAssistantScriptValidatesTheContextSize(t *testing.T) {
	for _, rel := range assistantScriptSources {
		for _, c := range []struct {
			name, file string
			write      bool
			want       string
		}{
			{"no file", "", false, "4096"}, {"empty", "", true, "4096"}, {"8192", "8192\n", true, "8192"}, {"16384", "16384\n", true, "16384"},
			{"32768 no newline", "32768", true, "32768"}, {"blanks", " 16384 \r\n", true, "16384"}, {"65536", "65536\n", true, "4096"}, {"word", "large\n", true, "4096"},
			{"two numbers", "16384 8192\n", true, "4096"}, {"flag injection", "-c 1\n", true, "4096"}, {"command injection", "16384; touch pwned\n", true, "4096"},
			{"substitution", "$(touch pwned)\n", true, "4096"}, {"long junk", strings.Repeat("1", 400), true, "4096"},
		} {
			t.Run(filepath.Base(filepath.Dir(rel))+"/"+c.name, func(t *testing.T) {
				r, sc := newScriptRig(t, rel, "exec sleep 300")
				if c.write {
					_ = os.WriteFile(filepath.Join(r.dir, ".assistant-context"), []byte(c.file), 0o644)
				}
				r.start(sc)
				r.wait("first start", func() bool { return len(r.lines()) == 1 })
				if got := ctxArg(r.lines()[0]); got != c.want {
					t.Fatalf("-c = %q want %q", got, c.want)
				}
				if _, err := os.Stat(filepath.Join(r.dir, "pwned")); err == nil {
					t.Fatal("the file content was executed")
				}
				if st := r.state(); !strings.Contains(st, " ctx="+c.want+" ctxwant="+c.want+" memlimit=") || !strings.HasSuffix(st, " wrapper=4") {
					t.Fatalf("state line: %q", st)
				}
			})
		}
	}
}

func TestComposeAssistantScriptRestartsOnAContextChangeAndFallsBack(t *testing.T) {
	for _, rel := range assistantScriptSources {
		t.Run(filepath.Base(filepath.Dir(rel)), func(t *testing.T) {
			// A server that cannot start with anything but 4096 (what a too small memory limit does to a larger context).
			r, sc := newScriptRig(t, rel, `[ "$(echo "$@" | sed 's/.* -c \([0-9]*\) .*/\1/')" = 4096 ] && exec sleep 300; exit 137`)
			_ = os.WriteFile(filepath.Join(r.dir, ".assistant-context"), []byte("16384\n"), 0o644)
			_, done := r.start(sc)
			r.wait("fallback to 4096", func() bool {
				l := r.lines()
				return len(l) == 2 && ctxArg(l[0]) == "16384" && ctxArg(l[1]) == "4096" && strings.Contains(r.state(), " ctx=4096 ctxwant=16384 ")
			})
			select {
			case err := <-done:
				t.Fatalf("the script must go on, it exited: %v", err)
			case <-time.After(2500 * time.Millisecond):
			}
			if len(r.lines()) != 2 {
				t.Fatalf("no restart loop: %q", r.lines())
			}
			_ = os.Remove(filepath.Join(r.dir, ".assistant-context")) // the value 4096 is what the server runs: the change to "no file" restarts nothing visible, but the script must not loop either
			time.Sleep(2500 * time.Millisecond)
			if n := len(r.lines()); n > 3 {
				t.Fatalf("loop after the file was removed: %q", r.lines())
			}
		})
		t.Run(filepath.Base(filepath.Dir(rel))+"/restart on change", func(t *testing.T) {
			r, sc := newScriptRig(t, rel, "exec sleep 300")
			r.start(sc)
			r.wait("start at 4096", func() bool { return len(r.lines()) == 1 })
			_ = os.WriteFile(filepath.Join(r.dir, ".assistant-context"), []byte("16384\n"), 0o644)
			r.wait("restart at 16384", func() bool {
				l := r.lines()
				return len(l) == 2 && ctxArg(l[1]) == "16384" && strings.Contains(r.state(), " ctx=16384 ")
			})
		})
	}
}

func TestComposeAssistantScriptReportsTheMemoryLimit(t *testing.T) {
	for _, rel := range assistantScriptSources {
		for _, c := range []struct{ v2, v1, want string }{{"8589934592\n", "", "8589934592"}, {"max\n", "", "0"}, {"", "6442450944\n", "6442450944"}, {"99999999999999\n", "", "0"}, {"", "", "0"}} {
			r, sc := newScriptRig(t, rel, "exec sleep 300")
			if c.v2 != "" {
				_ = os.WriteFile(filepath.Join(r.dir, "cg2"), []byte(c.v2), 0o644)
			}
			if c.v1 != "" {
				_ = os.WriteFile(filepath.Join(r.dir, "cg1"), []byte(c.v1), 0o644)
			}
			r.start(sc)
			r.wait("running", func() bool { return strings.HasPrefix(r.state(), "state=running") })
			if !strings.Contains(r.state(), " memlimit="+c.want+" ") {
				t.Fatalf("%s %+v: %q", rel, c, r.state())
			}
		}
	}
}

// ---- wrapper 4: deaths at any time step the applied context down ----

// dieAt makes the fake server die by SIGKILL (exit status 137) when started with the given context sizes, and run on otherwise.
func dieAt(sizes ...string) string {
	var pats []string
	for _, s := range sizes {
		pats = append(pats, `*" -c `+s+` "*`)
	}
	return `case " $* " in ` + strings.Join(pats, "|") + `) kill -9 $$ ;; esac; exec sleep 300`
}

// runUntilExit starts the script and waits until it ends (a server that died outside the first-start window ends the script with the server's status; the container
// runtime restarts it, which is what the next call stands for).
func (r *scriptRig) runUntilExit(sc string, env ...string) {
	r.t.Helper()
	_, done := r.start(sc, append([]string{"ASSISTANT_CTX_FAST_SECONDS=0"}, env...)...)
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		r.t.Fatalf("the script did not end (starts=%q)\n%s", r.lines(), r.out.String())
	}
}

func (r *scriptRig) put(name, content string) {
	_ = os.WriteFile(filepath.Join(r.dir, name), []byte(content), 0o644)
}

func (r *scriptRig) ctxs() []string {
	var out []string
	for _, l := range r.lines() {
		out = append(out, ctxArg(l))
	}
	return out
}

func eqs(a []string, b ...string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

func TestComposeAssistantScriptStepsTheContextDownAfterTwoKills(t *testing.T) {
	for _, rel := range assistantScriptSources {
		t.Run(filepath.Base(filepath.Dir(rel)), func(t *testing.T) {
			r, sc := newScriptRig(t, rel, dieAt("16384"))
			r.put(".assistant-context", "16384\n")
			r.put("cg2", "6442450944\n")
			r.runUntilExit(sc) // death 1: the container would restart, the script exits
			r.runUntilExit(sc) // death 2
			if !eqs(r.ctxs(), "16384", "16384") {
				t.Fatalf("two starts at 16384 expected: %v", r.ctxs())
			}
			if b, _ := os.ReadFile(filepath.Join(r.dir, ".assistant-deaths")); strings.Count(string(b), " 16384 137 6442450944 g1") != 2 {
				t.Fatalf("death record: %q", b)
			}
			_, done := r.start(sc, "ASSISTANT_CTX_FAST_SECONDS=0") // the third start
			r.wait("the stepped-down start", func() bool { return len(r.lines()) == 3 })
			select {
			case err := <-done:
				t.Fatalf("a server at 8192 stays up, the script ended: %v", err)
			default:
			}
			if !eqs(r.ctxs(), "16384", "16384", "8192") {
				t.Fatalf("the third start must be at 8192: %v", r.ctxs())
			}
			st := r.state()
			if !strings.Contains(st, " ctx=8192 ctxwant=16384 memlimit=6442450944 reason=oom stepat=") || !strings.HasSuffix(st, " wrapper=4") {
				t.Fatalf("state line: %q", st)
			}
			if b, _ := os.ReadFile(filepath.Join(r.dir, ".assistant-stepdown")); !strings.HasPrefix(string(b), "16384 8192 6442450944 g1 ") {
				t.Fatalf("step-down file: %q", b)
			}
			if !strings.Contains(r.out.String(), "killed 2 times at context 16384") {
				t.Fatalf("the log must say why:\n%s", r.out.String())
			}
		})
	}
}

func TestComposeAssistantScriptStaysSteppedDownUntilSomethingChanges(t *testing.T) {
	for _, rel := range assistantScriptSources {
		t.Run(filepath.Base(filepath.Dir(rel)), func(t *testing.T) {
			r, sc := newScriptRig(t, rel, dieAt("16384", "32768"))
			r.put(".assistant-context", "16384\n")
			r.put("cg2", "6442450944\n")
			r.runUntilExit(sc)
			r.runUntilExit(sc)
			cmd, _ := r.start(sc, "ASSISTANT_CTX_FAST_SECONDS=0") // the third start steps down and writes the step-down file
			r.wait("start at 8192", func() bool { return len(r.lines()) == 3 })
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			time.Sleep(500 * time.Millisecond)
			// The deaths are now older than 30 minutes: the step-down still holds (it is not a time window).
			old := time.Now().Unix() - 7200
			r.put(".assistant-deaths", strings.ReplaceAll("T 16384 137 6442450944 g1\nT 16384 137 6442450944 g1\n", "T", strconv.FormatInt(old, 10)))
			cmd, _ = r.start(sc, "ASSISTANT_CTX_FAST_SECONDS=0")
			r.wait("start at 8192 again", func() bool { return len(r.lines()) == 4 })
			if !eqs(r.ctxs(), "16384", "16384", "8192", "8192") || !strings.Contains(r.state(), "reason=oom") {
				t.Fatalf("%v %q", r.ctxs(), r.state())
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			time.Sleep(500 * time.Millisecond)
			// 1. the asked context changes: the asked value is tried as asked (32768 here, which dies too, that is fine)
			r.put(".assistant-context", "32768\n")
			r.runUntilExit(sc)
			if got := r.ctxs(); got[len(got)-1] != "32768" || strings.Contains(r.state(), "reason=oom") {
				t.Fatalf("a new asked value must be tried as asked: %v %q", got, r.state())
			}
			if _, err := os.Stat(filepath.Join(r.dir, ".assistant-stepdown")); err == nil {
				t.Fatal("the step-down file must be gone after the asked value changed")
			}
		})
	}
}

func TestComposeAssistantScriptRetriesTheAskedContextAfterTheLimitOrTheModelChanged(t *testing.T) {
	for _, rel := range assistantScriptSources {
		for _, change := range []string{"memory limit", "model generation"} {
			t.Run(filepath.Base(filepath.Dir(rel))+"/"+change, func(t *testing.T) {
				r, sc := newScriptRig(t, rel, dieAt("16384"))
				r.put(".assistant-context", "16384\n")
				r.put("cg2", "6442450944\n")
				r.runUntilExit(sc)
				r.runUntilExit(sc)
				if change == "memory limit" {
					r.put("cg2", "12884901888\n")
				} else {
					r.put(".model-generation", "g2\n")
				}
				_, _ = r.start(sc, "ASSISTANT_CTX_FAST_SECONDS=0")
				r.wait("a fresh try", func() bool { return len(r.lines()) == 3 })
				if got := r.ctxs(); got[2] != "16384" {
					t.Fatalf("after a change of the %s the asked context is tried again: %v", change, got)
				}
				if strings.Contains(r.state(), "reason=oom") {
					t.Fatalf("no step-down must be reported: %q", r.state())
				}
			})
		}
	}
}

func TestComposeAssistantScriptDoesNotStepDownWithoutTwoKillsInThirtyMinutes(t *testing.T) {
	for _, rel := range assistantScriptSources {
		t.Run(filepath.Base(filepath.Dir(rel)), func(t *testing.T) {
			// one kill only
			r, sc := newScriptRig(t, rel, dieAt("16384"))
			r.put(".assistant-context", "16384\n")
			r.runUntilExit(sc)
			_, _ = r.start(sc, "ASSISTANT_CTX_FAST_SECONDS=0")
			r.wait("second start", func() bool { return len(r.lines()) == 2 })
			if !eqs(r.ctxs(), "16384", "16384") {
				t.Fatalf("one kill must not step down: %v", r.ctxs())
			}
			// two kills, but the first is older than 30 minutes
			r2, sc2 := newScriptRig(t, rel, dieAt("16384"))
			r2.put(".assistant-context", "16384\n")
			r2.put(".assistant-deaths", strconv.FormatInt(time.Now().Unix()-3600, 10)+" 16384 137 0 g1\n")
			r2.runUntilExit(sc2)
			_, _ = r2.start(sc2, "ASSISTANT_CTX_FAST_SECONDS=0")
			r2.wait("second start", func() bool { return len(r2.lines()) == 2 })
			if !eqs(r2.ctxs(), "16384", "16384") {
				t.Fatalf("an old kill must not count: %v", r2.ctxs())
			}
			// two exits that are not kills (status 1)
			r3, sc3 := newScriptRig(t, rel, `case " $* " in *" -c 16384 "*) exit 1 ;; esac; exec sleep 300`)
			r3.put(".assistant-context", "16384\n")
			r3.runUntilExit(sc3)
			r3.runUntilExit(sc3)
			_, _ = r3.start(sc3, "ASSISTANT_CTX_FAST_SECONDS=0")
			r3.wait("third start", func() bool { return len(r3.lines()) == 3 })
			if !eqs(r3.ctxs(), "16384", "16384", "16384") {
				t.Fatalf("an ordinary failure is not an out-of-memory kill: %v", r3.ctxs())
			}
		})
	}
}

func TestComposeAssistantScriptStepsDownLevelByLevelAndStopsAt4096(t *testing.T) {
	for _, rel := range assistantScriptSources {
		t.Run(filepath.Base(filepath.Dir(rel)), func(t *testing.T) {
			r, sc := newScriptRig(t, rel, dieAt("32768", "16384", "8192", "4096"))
			r.put(".assistant-context", "32768\n")
			var want []string
			for _, c := range []string{"32768", "32768", "16384", "16384", "8192", "8192", "4096", "4096", "4096"} {
				r.runUntilExit(sc)
				want = append(want, c)
				if !eqs(r.ctxs(), want...) {
					t.Fatalf("step %d: %v want %v", len(want), r.ctxs(), want)
				}
			}
			// at 4096 nothing is stepped any more: the script keeps exiting for the runtime's own backoff
			if !strings.Contains(r.state(), " ctx=4096 ctxwant=32768 ") || !strings.Contains(r.state(), "reason=oom") {
				t.Fatalf("%q", r.state())
			}
		})
	}
}

func TestComposeAssistantScriptIgnoresAForgedStepDownFile(t *testing.T) {
	for _, rel := range assistantScriptSources {
		t.Run(filepath.Base(filepath.Dir(rel)), func(t *testing.T) {
			r, sc := newScriptRig(t, rel, "exec sleep 300")
			r.put(".assistant-context", "16384\n")
			r.put(".assistant-stepdown", "16384 8192;touch\\ pwned 0 g1 1\n")
			r.start(sc)
			r.wait("start", func() bool { return len(r.lines()) == 1 })
			if got := r.ctxs()[0]; got != "16384" {
				t.Fatalf("a step-down file that does not name this limit and generation is ignored: %q", got)
			}
			if _, err := os.Stat(filepath.Join(r.dir, "pwned")); err == nil {
				t.Fatal("file content executed")
			}
			r2, sc2 := newScriptRig(t, rel, "exec sleep 300")
			r2.put(".assistant-context", "16384\n")
			r2.put(".assistant-stepdown", "16384 99999 0 g1 1\n")
			r2.start(sc2)
			r2.wait("start", func() bool { return len(r2.lines()) == 1 })
			if got := r2.ctxs()[0]; got != "16384" {
				t.Fatalf("an applied value outside the list is ignored: %q", got)
			}
		})
	}
}
