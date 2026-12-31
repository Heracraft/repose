//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// run lists the .env files while the probe is in flight: the sync asks
// for them once, only after the probe, and writes what it gets.
func TestSyncTakesEnvFilesAfterTheProbe(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	if err := os.WriteFile(filepath.Join(f.local, ".gitignore"), []byte(".env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "add", ".gitignore")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "ignore env")
	if err := os.WriteFile(filepath.Join(f.local, ".env"), []byte("A=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{
		BeforeApply: func(map[string]string) error {
			if calls != 0 {
				t.Error("EnvLater was called before the probe finished")
			}
			return nil
		},
		EnvLater: func() []envFile {
			calls++
			envs, err := buildEnvCarry(f.local)
			if err != nil {
				t.Fatal(err)
			}
			return envs
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || s.EnvFiles != 1 {
		t.Fatalf("EnvLater calls = %d, env files = %d; want 1 and 1", calls, s.EnvFiles)
	}
	if b, _ := os.ReadFile(filepath.Join(f.guestRepo(), ".env")); string(b) != "A=1\n" {
		t.Errorf("guest .env = %q", b)
	}
}

// A guest carried by the previous release has a paths-only env-paths
// file: the probe reads each line as a path, says nothing, and rewrites
// it with mtimes.
func TestEnvPathsCheckReadsTheOldShape(t *testing.T) {
	t.Parallel()
	home, repo := t.TempDir(), t.TempDir()
	for _, rel := range []string{".env", "apps/my app/.env"} {
		p := filepath.Join(repo, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("A=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(filepath.Join(home, ".repose"), 0o700)
	if err := os.WriteFile(filepath.Join(home, ".repose", "env-paths"), []byte(".env\napps/my app/.env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-e", "-c", envPathsCheck)
	cmd.Dir = repo
	cmd.Env = append(filterTestEnv(os.Environ(), "HOME"), "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil || len(out) != 0 {
		t.Fatalf("check: %v %q", err, out)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".repose", "env-paths"))
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[1], " apps/my app/.env") || strings.HasPrefix(lines[0], ".") {
		t.Errorf("rewritten env-paths = %q", b)
	}
}

// I-197 against the local sshd harness: gitignored .env files at any
// depth travel with mode 0600, dependency directories and oversize files
// do not, a guest copy newer than the laptop's is kept and named, and an
// unchanged set is not sent again.
func TestSyncCarriesEnvFiles(t *testing.T) {
	t.Parallel()
	f := newSyncFixture(t)
	write := func(rel, body string, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(f.local, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", ".env\n.env.*\n!.env.example\n.envrc\nnode_modules/\n", 0o644)
	write(".env.example", "API_URL=\n", 0o644)
	mustRun(t, f.local, "git", "add", ".gitignore", ".env.example")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "ignore env")
	write(".env", "API_URL=https://laptop\n", 0o644)
	write(".env.local", "SECRET=1\n", 0o644)
	write("apps/web/.env", "WEB=1\n", 0o644)
	write("node_modules/pkg/.env", "DEP=1\n", 0o644)
	write("apps/big/.env", strings.Repeat("x", envFileCap+1), 0o644)
	write("apps/web/.envrc", "not an env file by name\n", 0o644)

	sync := func() *SyncSummary {
		t.Helper()
		envs, err := buildEnvCarry(f.local)
		if err != nil {
			t.Fatal(err)
		}
		s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{RemoteURL: "github.com/a/b", Env: envs})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := sync()
	if s.EnvFiles != 3 || !strings.Contains(s.String(), ", 3 env files") {
		t.Fatalf("summary = %q (%+v)", s.String(), s)
	}
	for rel, want := range map[string]string{".env": "API_URL=https://laptop\n", ".env.local": "SECRET=1\n", "apps/web/.env": "WEB=1\n"} {
		p := filepath.Join(f.guestRepo(), rel)
		b, err := os.ReadFile(p)
		if err != nil || string(b) != want {
			t.Errorf("%s = %q %v", rel, b, err)
			continue
		}
		if info, _ := os.Stat(p); info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", rel, info.Mode().Perm())
		}
	}
	for _, rel := range []string{"node_modules/pkg/.env", "apps/big/.env", "apps/web/.envrc"} {
		if fileExists(filepath.Join(f.guestRepo(), rel)) {
			t.Errorf("%s travelled", rel)
		}
	}
	ls, _ := exec.Command("ls", "-l", filepath.Join(f.guestRepo(), "apps", "web", ".env"), filepath.Join(f.guestRepo(), ".env")).CombinedOutput()
	t.Logf("guest ls -l:\n%s", ls)

	// Unchanged: nothing sent, no count.
	if s := sync(); s.EnvFiles != 0 || len(s.EnvKept) != 0 {
		t.Fatalf("unchanged sync = %+v", s)
	}

	// The guest edits apps/web/.env after the laptop's copy; the laptop
	// then changes .env. The guest's newer file is kept and named once.
	guestWeb := filepath.Join(f.guestRepo(), "apps", "web", ".env")
	if err := os.WriteFile(guestWeb, []byte("WEB=guest\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	_ = os.Chtimes(guestWeb, future, future)
	write(".env", "API_URL=https://laptop2\n", 0o644)
	s = sync()
	if len(s.EnvKept) != 1 || s.EnvKept[0] != "apps/web/.env" {
		t.Fatalf("kept = %v", s.EnvKept)
	}
	if w := strings.Join(s.Warnings(), "\n"); !strings.Contains(w, "Kept the machine's apps/web/.env") {
		t.Errorf("warnings = %q", w)
	}
	if b, _ := os.ReadFile(guestWeb); string(b) != "WEB=guest\n" {
		t.Errorf("guest's newer file overwritten: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(f.guestRepo(), ".env")); string(b) != "API_URL=https://laptop2\n" {
		t.Errorf("laptop's newer .env did not arrive: %q", b)
	}
	if s := sync(); len(s.EnvKept) != 0 {
		t.Errorf("kept named again on an unchanged run: %v", s.EnvKept)
	}

	// Deleted in the guest while the laptop is unchanged: the marker
	// alone must not stop it coming back.
	if err := os.Remove(filepath.Join(f.guestRepo(), ".env.local")); err != nil {
		t.Fatal(err)
	}
	if s := sync(); s.EnvFiles == 0 {
		t.Errorf("after a guest deletion, no env file was written")
	}
	if b, _ := os.ReadFile(filepath.Join(f.guestRepo(), ".env.local")); string(b) != "SECRET=1\n" {
		t.Errorf("deleted .env.local not restored: %q", b)
	}

	// Edited in the guest while the laptop's copy did not change: kept,
	// and named once (the §6 row "one line"), not on every run after.
	guestLocal := filepath.Join(f.guestRepo(), ".env.local")
	if err := os.WriteFile(guestLocal, []byte("SECRET=guest\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Hour)
	_ = os.Chtimes(guestLocal, later, later)
	s = sync()
	if len(s.EnvKept) != 1 || s.EnvKept[0] != ".env.local" || s.EnvFiles != 0 {
		t.Fatalf("a guest edit with the laptop unchanged: kept %v, written %d; want .env.local named, nothing written", s.EnvKept, s.EnvFiles)
	}
	if b, _ := os.ReadFile(guestLocal); string(b) != "SECRET=guest\n" {
		t.Errorf("the guest's edit was overwritten: %q", b)
	}
	if s := sync(); len(s.EnvKept) != 0 {
		t.Errorf("named again on the next unchanged run: %v", s.EnvKept)
	}
}

func TestScanEnvCloudKeysAllConnectors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		group string
		vars  []string
	}{
		{"aws", []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"}},
		{"cloudflare", []string{"CLOUDFLARE_API_TOKEN", "CLOUDFLARE_API_KEY", "CF_API_TOKEN", "CF_API_KEY"}},
		{"github", []string{"GITHUB_TOKEN", "GH_TOKEN", "GITHUB_PAT"}},
		{"gcp", []string{"GOOGLE_APPLICATION_CREDENTIALS", "GCP_SERVICE_ACCOUNT_KEY", "GOOGLE_CLOUD_KEYFILE_JSON"}},
		{"azure", []string{"AZURE_CLIENT_SECRET", "ARM_CLIENT_SECRET"}},
		{"grafana", []string{"GRAFANA_SERVICE_ACCOUNT_TOKEN", "GRAFANA_API_KEY"}},
		{"coolify", []string{"COOLIFY_API_TOKEN", "COOLIFY_TOKEN"}},
	}
	const secretVal = "super-secret-live-credential-987654"
	for _, tc := range cases {
		for _, v := range tc.vars {
			t.Run(tc.group+"/"+v, func(t *testing.T) {
				got := scanEnvCloudKeys([]envFile{{Rel: ".env", Body: []byte(v + "=" + secretVal + "\n")}})
				want := "Warning: .env has cloud keys (" + v + "). Use `repose connectors` instead of copying them into the machine, or disable .env copy with `repose secrets choose --off env`."
				if got != want {
					t.Fatalf("got  %q\nwant %q", got, want)
				}
				if strings.Contains(got, secretVal) {
					t.Fatalf("warning leaked secret value: %q", got)
				}
			})
		}
	}
}

func TestScanEnvCloudKeysValuePrefixes(t *testing.T) {
	t.Parallel()
	for _, pfx := range []string{"ghp_", "github_pat_", "gho_", "ghs_", "glsa_"} {
		val := pfx + "abc1234567890xyz"
		got := scanEnvCloudKeys([]envFile{{Rel: ".env", Body: []byte("CUSTOM_TOKEN=" + val + "\n")}})
		if !strings.Contains(got, "CUSTOM_TOKEN") {
			t.Errorf("prefix %q did not match: %q", pfx, got)
		}
		if strings.Contains(got, val) || strings.Contains(got, pfx) {
			t.Errorf("warning leaked token value/prefix %q: %q", pfx, got)
		}
		// Bare prefix with no token body is ignored.
		if bare := scanEnvCloudKeys([]envFile{{Rel: ".env", Body: []byte("CUSTOM_TOKEN=" + pfx + "\n")}}); bare != "" {
			t.Errorf("bare prefix %q matched unexpectedly: %q", pfx, bare)
		}
	}
}

func TestScanEnvCloudKeysExclusionsAndPlaceholders(t *testing.T) {
	t.Parallel()
	body := strings.Join([]string{
		"AWS_REGION=us-east-1",
		"AWS_ENDPOINT_URL=http://127.0.0.1:9228/aws",
		"CLOUDFLARE_ACCOUNT_ID=0123456789abcdef",
		"AZURE_TENANT_ID=11111111-2222-3333-4444-555555555555",
		"AZURE_CLIENT_ID=aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		"GRAFANA_URL=https://grafana.example.com",
		"COOLIFY_URL=https://coolify.example.com",
		"NEXT_PUBLIC_GITHUB_TOKEN=ghp_publicnotsecret123",
		"VITE_CLOUDFLARE_API_TOKEN=glsa_publicnotsecret123",
		"DATABASE_URL=postgres://localhost/app",
		"AWS_ACCESS_KEY_ID=",
		"AWS_SECRET_ACCESS_KEY=   ",
		"AWS_SESSION_TOKEN=repose-connector-placeholder",
		"CLOUDFLARE_API_TOKEN=changeme",
		"CF_API_TOKEN=your_cloudflare_token",
		"GITHUB_TOKEN=xxx",
		"GH_TOKEN=xxxxxxx",
		"AZURE_CLIENT_SECRET=<paste-secret-here>",
		"COOLIFY_API_TOKEN=${COOLIFY_API_TOKEN}",
		"",
	}, "\n")
	if got := scanEnvCloudKeys([]envFile{{Rel: ".env", Body: []byte(body)}}); got != "" {
		t.Fatalf("expected no warning, got %q", got)
	}
}

func TestScanEnvCloudKeysSkipsExampleFiles(t *testing.T) {
	t.Parallel()
	realKey := []byte("AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY\n")
	files := []envFile{
		{Rel: ".env.example", Body: realKey},
		{Rel: ".env.sample", Body: realKey},
		{Rel: ".env.template", Body: realKey},
		{Rel: ".env.dist", Body: realKey},
		{Rel: "apps/api/.env.local.example", Body: realKey},
	}
	if got := scanEnvCloudKeys(files); got != "" {
		t.Fatalf("example/template files should be skipped, got %q", got)
	}
}

func TestScanEnvCloudKeysMalformedSilent(t *testing.T) {
	t.Parallel()
	malformed := []byte("NOT_A_VALID_LINE_WITH_SECRET_VALUE\nAWS_SECRET_ACCESS_KEY=\"unclosed-secret-value\n")
	if got := scanEnvCloudKeys([]envFile{{Rel: ".env", Body: malformed}}); got != "" {
		t.Fatalf("malformed .env should be ignored silently, got %q", got)
	}
	// A sibling valid .env still warns without leaking malformed content.
	got := scanEnvCloudKeys([]envFile{
		{Rel: ".env", Body: malformed},
		{Rel: "apps/api/.env", Body: []byte("COOLIFY_API_TOKEN=live-coolify-token-123\n")},
	})
	want := "Warning: apps/api/.env has cloud keys (COOLIFY_API_TOKEN). Use `repose connectors` instead of copying them into the machine, or disable .env copy with `repose secrets choose --off env`."
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if strings.Contains(got, "unclosed-secret-value") || strings.Contains(got, "live-coolify-token-123") {
		t.Fatalf("warning leaked secret content: %q", got)
	}
}

func TestScanEnvCloudKeysMultiFileAndCap(t *testing.T) {
	t.Parallel()
	files := []envFile{
		{Rel: ".env", Body: []byte("AWS_ACCESS_KEY_ID=AKIA1234567890\nAWS_SECRET_ACCESS_KEY=secret1\nCLOUDFLARE_API_TOKEN=cfsecret1\n")},
		{Rel: "apps/api/.env", Body: []byte("AWS_SECRET_ACCESS_KEY=secret2\nGITHUB_TOKEN=ghp_live123456\nAZURE_CLIENT_SECRET=azsecret1\nCOOLIFY_API_TOKEN=coolsecret1\n")},
	}
	got := scanEnvCloudKeys(files)
	want := "Warning: .env and apps/api/.env have cloud keys (AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, CLOUDFLARE_API_TOKEN, GITHUB_TOKEN and 2 more). Use `repose connectors` instead of copying them into the machine, or disable .env copy with `repose secrets choose --off env`."
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	for _, secret := range []string{"AKIA1234567890", "secret1", "cfsecret1", "secret2", "ghp_live123456", "azsecret1", "coolsecret1"} {
		if strings.Contains(got, secret) {
			t.Errorf("warning leaked %q: %q", secret, got)
		}
	}
}

func TestScanEnvCloudKeysRepeatSuppressionViaCarryNoter(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const projectID = "proj-env-warn"

	run := func(files []envFile) string {
		var out, errOut bytes.Buffer
		e := &Env{Dir: dir, Out: &out, ErrOut: &errOut}
		noted := newCarryNoter(e.Dir, projectID)
		if w := scanEnvCloudKeys(files); w != "" {
			noted.warn(e, w)
		}
		noted.print(e, nil, nil, false, nil)
		return errOut.String()
	}

	files1 := []envFile{{Rel: ".env", Body: []byte("AWS_SECRET_ACCESS_KEY=live-secret-1\n")}}
	first := run(files1)
	if !strings.Contains(first, "Warning: .env has cloud keys (AWS_SECRET_ACCESS_KEY).") {
		t.Fatalf("first run did not warn: %q", first)
	}
	// Second run with the same findings is suppressed.
	if second := run(files1); second != "" {
		t.Fatalf("second run repeated warning: %q", second)
	}
	// Third run with a new finding set warns again.
	files2 := []envFile{{Rel: ".env", Body: []byte("AWS_SECRET_ACCESS_KEY=live-secret-1\nCLOUDFLARE_API_TOKEN=live-cf-2\n")}}
	third := run(files2)
	if !strings.Contains(third, "Warning: .env has cloud keys (AWS_SECRET_ACCESS_KEY, CLOUDFLARE_API_TOKEN).") {
		t.Fatalf("third run with changed findings did not warn: %q", third)
	}
}
