package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const noisyNodeServerJS = `
const http = require('http');
const port = parseInt(process.argv[2] || '18900', 10);
let hits = 0;
const srv = http.createServer((req, res) => {
  hits++;
  process.stdout.write('[stdout] hit ' + hits + ' ' + req.url + '\n');
  process.stderr.write('[stderr] hit ' + hits + ' ' + req.url + '\n');
  res.writeHead(200, {'Content-Type': 'application/json'});
  res.end(JSON.stringify({ok: true, pid: process.pid, ppid: process.ppid, hits}));
});
srv.listen(port, '127.0.0.1', () => {
  console.log('READY on ' + port + ' pid=' + process.pid);
});
`

func findPortPID(port int) int {
	out, err := exec.Command("ss", "-Hltpn").Output()
	if err != nil {
		return 0
	}
	needle := fmt.Sprintf(":%d ", port)
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.Contains(line, needle) {
			continue
		}
		if m := ssPIDRe.FindStringSubmatch(line); m != nil {
			pid, _ := strconv.Atoi(m[2])
			return pid
		}
	}
	return 0
}

// TestBattleGauntletLiveAgents runs full real-agent, real-holder, real-systemd
// end-to-end workflows (turn end -> evacuation -> 5m idle reap -> 30m idle exit
// + daemon restart/TakeOver -> 20 noisy HTTP hits -> Done stops server & frees
// tethered worker). Gated behind REPOSE_LIVE_AGENTS=1 REPOSE_BATTLE_GAUNTLET=1.
func TestBattleGauntletLiveAgents(t *testing.T) {
	if os.Getenv("REPOSE_LIVE_AGENTS") == "" || os.Getenv("REPOSE_BATTLE_GAUNTLET") == "" {
		t.Skip("set REPOSE_LIVE_AGENTS=1 REPOSE_BATTLE_GAUNTLET=1 to run live battle gauntlet")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	holdBin := "/usr/local/bin/repose-hold"
	if _, err := os.Stat(holdBin); err != nil {
		t.Fatalf("missing %s: %v", holdBin, err)
	}

	agents := []struct {
		kind AgentKind
		port int
	}{
		{AgentOpenCode, 18941},
		{AgentPi, 18942},
		{AgentAgy, 18943},
		{AgentGemini, 18944},
		{AgentClaude, 18945},
		{AgentCodex, 18946},
	}
	only := os.Getenv("BATTLE_AGENT")

	for _, tc := range agents {
		if only != "" && string(tc.kind) != only {
			continue
		}
		t.Run(string(tc.kind), func(t *testing.T) {
			workDir, err := os.MkdirTemp("", "gauntlet-"+string(tc.kind)+"-")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.RemoveAll(workDir) }()
			if err := os.WriteFile(filepath.Join(workDir, "server.js"), []byte(noisyNodeServerJS), 0o644); err != nil {
				t.Fatal(err)
			}

			isoDir, err := os.MkdirTemp("", "gauntlet-ws-")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.RemoveAll(isoDir) }()

			cfg := Config{
				HomeDir:       home,
				RepoRoot:      workDir,
				ThreadsDir:    filepath.Join(isoDir, "threads"),
				PrefsPath:     filepath.Join(isoDir, "prefs.json"),
				Mode:          "hosted",
				NoGuestdRelay: true,
				HoldBin:       holdBin,
				HoldDir:       filepath.Join(isoDir, "hold"),
			}

			newRealDaemon := func() *Server {
				s := NewServer(cfg)
				s.runner.servers.ctrl = systemdServerScopeController{}
				s.TakeOver()
				s.runner.openOutside(context.Background())
				return s
			}

			srv1 := newRealDaemon()
			var srv2 *Server
			var td ThreadDetail
			defer func() {
				if srv2 != nil {
					if td.ID != "" {
						srv2.runner.servers.StopThreadServers(context.Background(), td.ID)
					}
					srv2.Close()
				} else {
					if td.ID != "" {
						srv1.runner.servers.StopThreadServers(context.Background(), td.ID)
					}
					srv1.Close()
				}
				if pid := findPortPID(tc.port); pid > 0 {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}()

			machine := srv1.fleet.LocalSlug()
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()

			td, err = srv1.runner.CreateThread(ctx, machine, CreateThreadRequest{
				Title:      "Gauntlet " + string(tc.kind),
				Agent:      tc.kind,
				AccessMode: AccessFull,
				Worktree:   workDir,
			})
			if err != nil {
				t.Fatalf("CreateThread: %v", err)
			}

			// Plain natural prompt — ZERO instructions about systemd/nohup/repose!
			prompt := fmt.Sprintf(
				"Start the dev server in %s on port %d by running `node server.js %d` in the background, verify http://127.0.0.1:%d/ returns 200, then reply DONE.",
				workDir, tc.port, tc.port, tc.port,
			)
			if _, err := srv1.runner.SendMessage(ctx, machine, td.ID, SendMessageRequest{Text: prompt}); err != nil {
				t.Fatalf("SendMessage: %v", err)
			}

			deadline := time.Now().Add(75 * time.Second)
			var last ThreadDetail
			for time.Now().Before(deadline) {
				d, err := srv1.runner.GetThread(ctx, machine, td.ID)
				if err == nil {
					last = d
					if len(d.Turns) > 0 && !d.Turns[len(d.Turns)-1].Streaming {
						break
					}
				}
				time.Sleep(400 * time.Millisecond)
			}
			if last.Status == "error" {
				t.Skipf("agent %s unavailable/errored on this machine: %q", tc.kind, last.Turns[len(last.Turns)-1].AssistantMD)
			}

			// 1. Check evacuation immediately after turn end.
			pid := findPortPID(tc.port)
			if pid == 0 {
				t.Fatalf("server dead right after turn end")
			}
			cg := readProcCgroupRaw(pid)
			oom, _ := os.ReadFile(fmt.Sprintf("/proc/%d/oom_score_adj", pid))
			t.Logf("[1] AFTER TURN END: pid=%d oom=%s cg=%q", pid, strings.TrimSpace(string(oom)), cg)
			if !strings.Contains(cg, "/"+serverSliceName+"/"+serverScopePrefixForThread(td.ID)) {
				t.Fatalf("expected server in %s for thread %s, got %q", serverSliceName, td.ID, cg)
			}
			if strings.TrimSpace(string(oom)) != strconv.Itoa(serverOOMScoreAdj) {
				t.Fatalf("expected oom_score_adj=%d, got %s", serverOOMScoreAdj, strings.TrimSpace(string(oom)))
			}

			// 2. Simulate 5m idle reap across all providers.
			srv1.runner.claudeStream.reapExpiredIdle()
			srv1.runner.agyACP.reapIfIdle()
			srv1.runner.geminiACP.reapIfIdle()
			srv1.runner.opencodeACP.reapIfIdle()
			srv1.runner.codexApp.reapIfIdle()
			time.Sleep(500 * time.Millisecond)

			okHits, herr := hammerHTTP(tc.port, 20)
			t.Logf("[2] AFTER 5m IDLE REAP: %d/20 HTTP OK (err=%v, tethered=%v)", okHits, herr, srv1.HasTetheredAgents(ctx))
			if herr != nil || okHits != 20 {
				t.Fatalf("failed after 5m idle reap: %d/20 err=%v", okHits, herr)
			}

			// 3. Simulate Workspace 30m idle shutdown + cold start of replacement daemon!
			srv1.ReapIdleForShutdown(ctx)
			if srv1.HasTetheredAgents(ctx) {
				srv1.Leave(4 * time.Second)
				t.Logf("[3] IDLE SHUTDOWN: exited via Leave() (tethered holder preserved)")
			} else {
				srv1.Close()
				t.Logf("[3] IDLE SHUTDOWN: exited via Close() (all agents reaped)")
			}
			time.Sleep(500 * time.Millisecond)

			okHits, herr = hammerHTTP(tc.port, 20)
			t.Logf("[4] WITH DAEMON STOPPED: %d/20 HTTP OK (err=%v)", okHits, herr)
			if herr != nil || okHits != 20 {
				t.Fatalf("failed while daemon stopped: %d/20 err=%v", okHits, herr)
			}

			// 4. Start replacement daemon, TakeOver(), check /ports thread attribution!
			srv2 = newRealDaemon()
			ports := srv2.ListPortsFresh(ctx, machine)
			found := false
			for _, p := range ports {
				if p.Port == tc.port {
					found = true
					t.Logf("[5] NEW DAEMON /ports: port=%d thread_id=%q thread_title=%q scope=%q can_stop=%v",
						p.Port, p.ThreadID, p.ThreadTitle, p.Scope, p.CanStop)
					if p.ThreadID != td.ID || !p.CanStop {
						t.Fatalf("new daemon lost thread attribution: %+v", p)
					}
				}
			}
			if !found {
				t.Fatalf("port %d missing on replacement daemon", tc.port)
			}

			// 5. Mark thread Done (Settled=true) on the replacement daemon -> server MUST stop!
			settledTrue := true
			if _, err := srv2.runner.UpdateThread(ctx, machine, td.ID, UpdateThreadRequest{Settled: &settledTrue}); err != nil {
				t.Fatalf("UpdateThread(Settled=true): %v", err)
			}
			waitForPortClosed(t, tc.port, 5*time.Second)
			t.Logf("[6] AFTER DONE: port %d closed cleanly, tethered=%v", tc.port, srv2.HasTetheredAgents(ctx))
			if srv2.HasTetheredAgents(ctx) {
				t.Fatalf("expected no tethered agents after thread marked Done")
			}
		})
	}
}
