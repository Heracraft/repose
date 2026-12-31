package workspace_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/layer"
	"github.com/heracraft/repose/internal/layer/updater"
	"github.com/heracraft/repose/internal/workspace"
)

type execSelfcheckSys struct{}

func (execSelfcheckSys) Ctl(time.Duration, ...string) error { return nil }
func (execSelfcheckSys) Show(...string) (map[string]updater.UnitState, error) {
	return map[string]updater.UnitState{}, nil
}
func (execSelfcheckSys) Health(time.Duration) (updater.Health, error) { return updater.Health{}, nil }
func (execSelfcheckSys) AgentPIDs() []int                             { return nil }
func (execSelfcheckSys) StrayPIDs() []int                             { return nil }
func (execSelfcheckSys) StopAgents(time.Duration) error               { return nil }
func (execSelfcheckSys) Signal(int, syscall.Signal) error             { return nil }
func (execSelfcheckSys) CanHandOver() bool                            { return true }
func (execSelfcheckSys) Selfcheck(limit time.Duration, argv ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func buildTinyVersionBinary(t *testing.T, outPath, versionLine string) {
	t.Helper()
	srcDir := t.TempDir()
	src := fmt.Sprintf("package main\nimport \"fmt\"\nfunc main() { fmt.Println(%q) }\n", versionLine)
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", outPath, filepath.Join(srcDir, "main.go"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile tiny binary: %v\n%s", err, string(out))
	}
}

// Stress 5 (End-to-end live model unlock):
// Reproduces the exact user bug where claude 2.1.332 hides claude-opus-5-6
// (min_claude_code_version 2.1.350), then applies a signed claude 2.1.358 pack
// live through updater.Serve(OpAgentApply) -> POST /api/v1/internal/agent-reloaded
// -> SSE agents.updated fires -> GET /api/v1/agents immediately unlocks
// claude-opus-5-6 with ZERO VM restart and ZERO manual refresh.
func TestLiveAgentPackUnlocksClaudeModelEndToEnd(t *testing.T) {
	// 1. Set up fake guest filesystem + updater.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))

	base, err := os.MkdirTemp("", "ws-live-pack-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })

	root := filepath.Join(base, "root")
	lower := filepath.Join(base, "lower")
	rw := filepath.Join(base, "rw", ".layer")
	run := filepath.Join(base, "run")
	proc := filepath.Join(base, "proc")
	home := filepath.Join(base, "home")
	sockPath := filepath.Join(base, "ws.sock")
	for _, d := range []string{
		filepath.Join(root, "usr/local/libexec/repose/agents"),
		filepath.Join(lower, "usr/local/share/repose"),
		filepath.Join(home, ".claude", "cache", "model-catalog"),
		rw, run, proc,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(lower, "usr/local/share/repose/versions.json"),
		[]byte(`{"claude-code":{"version":"2.1.300"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Write real cached Claude model catalog with Opus 5.6 requiring >= 2.1.350.
	catalogJSON := `{"catalog":{"config":{
		"models":[
			{"id":"claude-sonnet-4-6","name":"Sonnet 4.6","section":"main"},
			{"id":"claude-opus-5-6","name":"Opus 5.6","section":"main","min_claude_code_version":"2.1.350"}
		]
	}}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", "cache", "model-catalog", "default-cc.json"), []byte(catalogJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	u := &updater.Updater{
		Root:            root,
		Lower:           lower,
		RW:              rw,
		Store:           rw,
		Run:             run,
		Proc:            proc,
		Arch:            "amd64",
		Keys:            []string{pubPEM},
		Now:             time.Now,
		Sys:             execSelfcheckSys{},
		Free:            func() int64 { return 10 << 30 },
		WorkspaceSocket: sockPath,
	}

	applyPack := func(ver string) {
		t.Helper()
		src := t.TempDir()
		buildTinyVersionBinary(t, filepath.Join(src, "claude"), ver+" (Claude Code)")
		rel, err := layer.BuildAgentRelease(src, t.TempDir(), layer.AgentManifest{
			Agent:      "claude",
			Version:    ver,
			Arch:       "amd64",
			Entrypoint: "claude",
			Selfcheck:  []string{"--version"},
		}, priv)
		if err != nil {
			t.Fatalf("BuildAgentRelease(%s): %v", ver, err)
		}
		var pack bytes.Buffer
		if err := rel.WritePack(&pack, nil); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(pack.Bytes())
		q := layer.Request{
			Op:      layer.OpAgentApply,
			Agent:   "claude",
			Attempt: "att-" + strings.ReplaceAll(ver, ".", "-"),
			Version: ver,
			Size:    int64(pack.Len()),
			SHA:     hex.EncodeToString(sum[:]),
		}
		hdr, _ := json.Marshal(q)
		var in, out bytes.Buffer
		in.Write(hdr)
		in.WriteByte('\n')
		in.Write(pack.Bytes())
		if err := u.Serve("test", &in, &out); err != nil {
			t.Fatalf("Serve(%s): %v", ver, err)
		}
		var a layer.Answer
		if err := json.Unmarshal(out.Bytes(), &a); err != nil || !a.OK {
			t.Fatalf("OpAgentApply(%s) failed: ans=%+v err=%v", ver, a, err)
		}
	}

	// Start with claude 2.1.332 active in .layer/agents/claude/current/claude.
	applyPack("2.1.332")

	// Point PATH to a symlink directory whose `claude` points to .layer/agents/claude/current/claude
	// (a real native ELF binary so installedCLIVersion resolves EvalSymlinks + isNativeBinary!).
	binDir := filepath.Join(base, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(rw, "agents/claude/current/claude"), filepath.Join(binDir, "claude")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	// 2. Boot a real workspace.Server listening on Unix socket sockPath.
	srv := workspace.NewServer(workspace.Config{
		HomeDir:       home,
		RepoRoot:      home,
		SocketPath:    sockPath,
		ThreadsDir:    filepath.Join(base, "ws-threads"),
		NoGuestdRelay: true,
	})
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	httpSrv := &http.Server{Handler: srv.Handler()}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() {
		_ = httpSrv.Close()
		srv.Close()
	})

	unixClient := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}

	// Discover the local machine slug from GET /api/v1/fleet.
	fleetResp, err := unixClient.Get("http://workspace/api/v1/fleet")
	if err != nil {
		t.Fatalf("GET /api/v1/fleet: %v", err)
	}
	var fleetBody struct {
		LocalSlug string `json:"local_slug"`
		Machines  []struct {
			Slug string `json:"slug"`
		} `json:"machines"`
	}
	if err := json.NewDecoder(fleetResp.Body).Decode(&fleetBody); err != nil {
		t.Fatalf("decode fleet: %v", err)
	}
	_ = fleetResp.Body.Close()
	slug := fleetBody.LocalSlug
	if slug == "" && len(fleetBody.Machines) > 0 {
		slug = fleetBody.Machines[0].Slug
	}
	if slug == "" {
		t.Fatalf("no local machine slug in fleet response: %+v", fleetBody)
	}

	getClaudeModels := func() []string {
		t.Helper()
		resp, err := unixClient.Get("http://workspace/api/v1/machines/" + slug + "/agents")
		if err != nil {
			t.Fatalf("GET /api/v1/machines/%s/agents: %v", slug, err)
		}
		defer func() { _ = resp.Body.Close() }()
		var body struct {
			Agents []workspace.AgentOption `json:"agents"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode agents: %v", err)
		}
		for _, a := range body.Agents {
			if a.Kind == workspace.AgentClaude {
				ids := make([]string, 0, len(a.Models))
				for _, m := range a.Models {
					ids = append(ids, m.ID)
				}
				return ids
			}
		}
		t.Fatalf("claude missing from /api/v1/agents: %+v", body.Agents)
		return nil
	}

	// Verify BEFORE live update: claude 2.1.332 MUST hide claude-opus-5-6!
	before := getClaudeModels()
	for _, id := range before {
		if id == "claude-opus-5-6" {
			t.Fatalf("claude-opus-5-6 should be gated on 2.1.332, got %v", before)
		}
	}

	// 3. Subscribe to real SSE stream /api/v1/events/stream BEFORE applying the pack.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, "http://workspace/api/v1/events/stream", nil)
	sseResp, err := unixClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /api/v1/events/stream: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()

	gotAgentsUpdated := make(chan struct{}, 1)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			if strings.Contains(sc.Text(), "event: agents.updated") {
				select {
				case gotAgentsUpdated <- struct{}{}:
				default:
				}
				return
			}
		}
	}()

	// 4. Apply signed claude 2.1.358 pack LIVE!
	t0 := time.Now()
	applyPack("2.1.358")

	select {
	case <-gotAgentsUpdated:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SSE event: agents.updated after live pack apply")
	}
	sseLatency := time.Since(t0)

	// 5. Immediately query /api/v1/agents -> claude-opus-5-6 MUST now be unlocked!
	after := getClaudeModels()
	foundOpus := false
	for _, id := range after {
		if id == "claude-opus-5-6" {
			foundOpus = true
		}
	}
	if !foundOpus {
		t.Fatalf("claude-opus-5-6 NOT unlocked after live 2.1.358 pack! models=%v", after)
	}
	t.Logf("STRESS-5 (end-to-end live model unlock): before=%v -> apply 2.1.358 -> SSE agents.updated in %s -> after=%v (ZERO VM restart!)",
		before, sseLatency.Round(time.Millisecond), after)
}
