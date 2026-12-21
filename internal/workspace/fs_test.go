package workspace

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func newTestFSServer(t *testing.T) (*Server, string, string, string, *bytes.Buffer) {
	t.Helper()
	base := t.TempDir()
	homeDir := filepath.Join(base, "home")
	repoDir := filepath.Join(homeDir, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srv := NewServer(Config{
		HomeDir:       homeDir,
		RepoRoot:      repoDir,
		AttachmentDir: filepath.Join(base, "paste"),
		PrefsPath:     filepath.Join(base, "prefs.json"),
		TriggersPath:  filepath.Join(base, "triggers.json"),
		ThreadsDir:    filepath.Join(base, "threads"),
		Logger:        logger,
	})
	t.Cleanup(srv.Close)
	return srv, srv.fleet.LocalSlug(), homeDir, repoDir, &logBuf
}

func makeTestFSPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 32, G: 112, B: 240, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeTestGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, w, h), color.Palette{color.Black, color.White})
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

func makeMinimalWebP(w, h int) []byte {
	// Minimal VP8X WebP header (30 bytes).
	b := make([]byte, 30)
	copy(b[0:4], "RIFF")
	copy(b[8:12], "WEBP")
	copy(b[12:16], "VP8X")
	wm := w - 1
	hm := h - 1
	b[24] = byte(wm)
	b[25] = byte(wm >> 8)
	b[26] = byte(wm >> 16)
	b[27] = byte(hm)
	b[28] = byte(hm >> 8)
	b[29] = byte(hm >> 16)
	return b
}

func mustWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func doFSReq(t *testing.T, srv *Server, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestFSDirectoryListingSortingHiddenPaginationAndETag(t *testing.T) {
	srv, slug, homeDir, repoDir, _ := newTestFSServer(t)

	// Create mixed directories, files, hidden files, images, and sensitive files.
	if err := os.MkdirAll(filepath.Join(repoDir, "zeta-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "Alpha-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(repoDir, "README.md"), []byte("# Hello\n"))
	mustWriteFile(t, filepath.Join(repoDir, "app.go"), []byte("package main\n"))
	mustWriteFile(t, filepath.Join(repoDir, "shot1.png"), makeTestFSPNG(t, 12, 8))
	mustWriteFile(t, filepath.Join(repoDir, "icon.svg"), []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>"))
	mustWriteFile(t, filepath.Join(repoDir, ".gitignore"), []byte("node_modules/\n"))
	mustWriteFile(t, filepath.Join(repoDir, ".env"), []byte("SECRET=123\n"))
	mustWriteFile(t, filepath.Join(repoDir, ".env.example"), []byte("SECRET=example\n"))
	mustWriteFile(t, filepath.Join(repoDir, "cert.pem"), []byte("dummy"))

	// Default path resolves to repoRoot, hides dotfiles.
	rec := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs", slug), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("expected Cache-Control private, no-cache, got %q", cc)
	}
	var resp FsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode json: %v", err)
	}
	if resp.Kind != FsKindDir {
		t.Fatalf("expected kind dir, got %q", resp.Kind)
	}
	if resp.DisplayPath != "~/repo" {
		t.Fatalf("expected display_path ~/repo, got %q", resp.DisplayPath)
	}
	if resp.ParentPath != homeDir {
		t.Fatalf("expected parent_path %q, got %q", homeDir, resp.ParentPath)
	}
	if len(resp.Breadcrumbs) != 2 || resp.Breadcrumbs[0].Name != "~" || resp.Breadcrumbs[1].Name != "repo" {
		t.Fatalf("unexpected breadcrumbs: %+v", resp.Breadcrumbs)
	}
	if resp.HasImages != 2 {
		t.Fatalf("expected has_images=2 (png+svg), got %d", resp.HasImages)
	}
	// Expected order: Alpha-dir, zeta-dir, app.go, cert.pem (blocked), icon.svg, README.md, shot1.png
	wantNames := []string{"Alpha-dir", "zeta-dir", "app.go", "cert.pem", "icon.svg", "README.md", "shot1.png"}
	if resp.TotalEntries != len(wantNames) || len(resp.Entries) != len(wantNames) {
		t.Fatalf("expected %d entries, got total=%d len=%d (%+v)", len(wantNames), resp.TotalEntries, len(resp.Entries), resp.Entries)
	}
	for i, want := range wantNames {
		if resp.Entries[i].Name != want {
			t.Fatalf("entry[%d] = %q, want %q", i, resp.Entries[i].Name, want)
		}
	}
	// Verify cert.pem is marked blocked with no raw_url or leaked size.
	certEntry := resp.Entries[3]
	if !certEntry.Blocked || certEntry.RawURL != "" || certEntry.SizeBytes != 0 {
		t.Fatalf("expected cert.pem blocked with empty raw_url and 0 size, got %+v", certEntry)
	}

	// ETag / If-None-Match -> 304 Not Modified.
	etag := rec.Header().Get("ETag")
	if etag == "" || etag != resp.ETag {
		t.Fatalf("expected matching ETag header %q and body %q", etag, resp.ETag)
	}
	rec304 := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs", slug), map[string]string{
		"If-None-Match": etag,
	})
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 on matching If-None-Match, got %d", rec304.Code)
	}

	// show_hidden=true reveals .gitignore and .env.example (not blocked) and flags .env as blocked.
	recHidden := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs?show_hidden=true", slug), nil)
	if recHidden.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recHidden.Code)
	}
	if recHidden.Header().Get("ETag") == etag {
		t.Fatalf("expected different ETag when show_hidden=true")
	}
	var respHidden FsResponse
	if err := json.Unmarshal(recHidden.Body.Bytes(), &respHidden); err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]FsEntry)
	for _, e := range respHidden.Entries {
		byName[e.Name] = e
	}
	if e, ok := byName[".gitignore"]; !ok || e.Blocked {
		t.Fatalf("expected .gitignore visible and unblocked, got %+v", e)
	}
	if e, ok := byName[".env.example"]; !ok || e.Blocked {
		t.Fatalf("expected .env.example visible and unblocked, got %+v", e)
	}
	if e, ok := byName[".env"]; !ok || !e.Blocked || e.RawURL != "" {
		t.Fatalf("expected .env blocked with no raw_url, got %+v", e)
	}

	// Pagination: offset=1, limit=2.
	recPage := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs?offset=1&limit=2", slug), nil)
	if recPage.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recPage.Code)
	}
	var respPage FsResponse
	if err := json.Unmarshal(recPage.Body.Bytes(), &respPage); err != nil {
		t.Fatal(err)
	}
	if respPage.TotalEntries != len(wantNames) || len(respPage.Entries) != 2 {
		t.Fatalf("expected total=%d len=2, got total=%d len=%d", len(wantNames), respPage.TotalEntries, len(respPage.Entries))
	}
	if respPage.Entries[0].Name != "zeta-dir" || respPage.Entries[1].Name != "app.go" {
		t.Fatalf("unexpected page entries: %+v", respPage.Entries)
	}
	if respPage.HasImages != 2 {
		t.Fatalf("expected has_images=2 preserved across pagination, got %d", respPage.HasImages)
	}

	// Home root has empty parent_path and single ~ breadcrumb.
	recHome := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs?path=~", slug), nil)
	if recHome.Code != http.StatusOK {
		t.Fatalf("expected 200 for ~, got %d: %s", recHome.Code, recHome.Body.String())
	}
	var respHome FsResponse
	_ = json.Unmarshal(recHome.Body.Bytes(), &respHome)
	if respHome.ParentPath != "" {
		t.Fatalf("expected empty parent_path at ~, got %q", respHome.ParentPath)
	}
	if respHome.DisplayPath != "~" || len(respHome.Breadcrumbs) != 1 || respHome.Breadcrumbs[0].Name != "~" {
		t.Fatalf("unexpected home response: display=%q crumbs=%+v", respHome.DisplayPath, respHome.Breadcrumbs)
	}

	// /tmp root has empty parent_path and /tmp breadcrumb.
	recTmp := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs?path=/tmp", slug), nil)
	if recTmp.Code != http.StatusOK {
		t.Fatalf("expected 200 for /tmp, got %d: %s", recTmp.Code, recTmp.Body.String())
	}
	var respTmp FsResponse
	_ = json.Unmarshal(recTmp.Body.Bytes(), &respTmp)
	if respTmp.ParentPath != "" || len(respTmp.Breadcrumbs) != 1 || respTmp.Breadcrumbs[0].Name != "/tmp" {
		t.Fatalf("unexpected /tmp response: parent=%q crumbs=%+v", respTmp.ParentPath, respTmp.Breadcrumbs)
	}
}

func TestFSFileClassificationDimensionsTruncationAndSiblings(t *testing.T) {
	srv, slug, _, repoDir, _ := newTestFSServer(t)

	mustWriteFile(t, filepath.Join(repoDir, "code.go"), []byte("package main\n\nfunc main() {}\n"))
	mustWriteFile(t, filepath.Join(repoDir, "doc.md"), []byte("---\ntitle: Spec\n---\n# Heading\n"))
	mustWriteFile(t, filepath.Join(repoDir, "photo.png"), makeTestFSPNG(t, 64, 48))
	mustWriteFile(t, filepath.Join(repoDir, "photo.jpg"), makeTestJPEG(t, 32, 24))
	mustWriteFile(t, filepath.Join(repoDir, "anim.gif"), makeTestGIF(t, 16, 10))
	mustWriteFile(t, filepath.Join(repoDir, "pic.webp"), makeMinimalWebP(120, 90))
	mustWriteFile(t, filepath.Join(repoDir, "diagram.svg"), []byte("<svg viewBox=\"0 0 10 10\"></svg>"))
	mustWriteFile(t, filepath.Join(repoDir, "page.html"), []byte("<!doctype html><html><body>hi</body></html>"))
	mustWriteFile(t, filepath.Join(repoDir, "real.pdf"), []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n"))
	mustWriteFile(t, filepath.Join(repoDir, "fake.pdf"), []byte("<html><script>alert(1)</script></html>"))
	mustWriteFile(t, filepath.Join(repoDir, "clip.mp3"), []byte("ID3\x03\x00\x00\x00\x00\x00\x00"))
	mustWriteFile(t, filepath.Join(repoDir, "movie.mp4"), []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'})
	mustWriteFile(t, filepath.Join(repoDir, "blob.bin"), []byte{0x00, 0x01, 0x02, 0xff, 0xfe, 0x00})

	// Oversized text (> 1 MiB) with multi-byte UTF-8 rune spanning the 1 MiB boundary.
	bigText := bytes.Repeat([]byte("a"), fsMaxTextBytes-1)
	bigText = append(bigText, []byte("é world\n")...)
	mustWriteFile(t, filepath.Join(repoDir, "large.txt"), bigText)

	fetch := func(rel string) FsResponse {
		t.Helper()
		rec := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs?path=%s", slug, url.QueryEscape(rel)), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d: %s", rel, rec.Code, rec.Body.String())
		}
		var out FsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: decode: %v", rel, err)
		}
		return out
	}

	if r := fetch("code.go"); r.Kind != FsKindText || r.LineCount != 3 || !strings.Contains(r.Content, "func main()") {
		t.Fatalf("unexpected code.go: %+v", r)
	}
	if r := fetch("doc.md"); r.Kind != FsKindMarkdown || r.LineCount != 4 || !strings.Contains(r.Content, "# Heading") {
		t.Fatalf("unexpected doc.md: %+v", r)
	}
	if r := fetch("photo.png"); r.Kind != FsKindImage || r.Width != 64 || r.Height != 48 || r.MIME != "image/png" {
		t.Fatalf("unexpected photo.png: %+v", r)
	} else {
		// Verify siblings include all 5 image/svg files in repoDir.
		if len(r.Siblings) != 5 {
			t.Fatalf("expected 5 image/svg siblings, got %d: %+v", len(r.Siblings), r.Siblings)
		}
		if r.RawURL == "" || !strings.Contains(r.RawURL, "/fs/raw?path=") {
			t.Fatalf("expected raw_url on photo.png, got %q", r.RawURL)
		}
	}
	if r := fetch("photo.jpg"); r.Kind != FsKindImage || r.Width != 32 || r.Height != 24 || r.MIME != "image/jpeg" {
		t.Fatalf("unexpected photo.jpg: %+v", r)
	}
	if r := fetch("anim.gif"); r.Kind != FsKindImage || r.Width != 16 || r.Height != 10 || r.MIME != "image/gif" {
		t.Fatalf("unexpected anim.gif: %+v", r)
	}
	if r := fetch("pic.webp"); r.Kind != FsKindImage || r.Width != 120 || r.Height != 90 || r.MIME != "image/webp" {
		t.Fatalf("unexpected pic.webp: %+v", r)
	}
	if r := fetch("diagram.svg"); r.Kind != FsKindSVG || !strings.Contains(r.Content, "<svg") || len(r.Siblings) != 5 {
		t.Fatalf("unexpected diagram.svg: %+v", r)
	}
	if r := fetch("page.html"); r.Kind != FsKindHTML || !strings.Contains(r.Content, "<!doctype html>") {
		t.Fatalf("unexpected page.html: %+v", r)
	}
	if r := fetch("real.pdf"); r.Kind != FsKindPDF || r.MIME != "application/pdf" || r.Content != "" {
		t.Fatalf("unexpected real.pdf: %+v", r)
	}
	if r := fetch("fake.pdf"); r.Kind == FsKindPDF {
		t.Fatalf("spoofed fake.pdf without %%PDF- magic must NOT be classified as pdf: %+v", r)
	}
	if r := fetch("clip.mp3"); r.Kind != FsKindAudio || r.MIME != "audio/mpeg" {
		t.Fatalf("unexpected clip.mp3: %+v", r)
	}
	if r := fetch("movie.mp4"); r.Kind != FsKindVideo || r.MIME != "video/mp4" {
		t.Fatalf("unexpected movie.mp4: %+v", r)
	}
	if r := fetch("blob.bin"); r.Kind != FsKindBinary || r.Content != "" {
		t.Fatalf("unexpected blob.bin: %+v", r)
	}
	if r := fetch("large.txt"); r.Kind != FsKindText || !r.Truncated || len(r.Content) > fsMaxTextBytes || len(r.Content) < fsMaxTextBytes-3 {
		t.Fatalf("expected truncated 1 MiB text, got truncated=%v len=%d", r.Truncated, len(r.Content))
	}

	// Verify sibling list cap at 100 when a directory contains 120 images.
	galDir := filepath.Join(repoDir, "many-shots")
	smallPNG := makeTestFSPNG(t, 2, 2)
	for i := 0; i < 120; i++ {
		mustWriteFile(t, filepath.Join(galDir, fmt.Sprintf("shot-%03d.png", i)), smallPNG)
	}
	rGal := fetch("many-shots/shot-060.png")
	if len(rGal.Siblings) != fsMaxImageSiblings {
		t.Fatalf("expected siblings capped at %d, got %d", fsMaxImageSiblings, len(rGal.Siblings))
	}
	foundCurrent := false
	for _, s := range rGal.Siblings {
		if s.Name == "shot-060.png" {
			foundCurrent = true
			break
		}
	}
	if !foundCurrent {
		t.Fatalf("expected current image shot-060.png within windowed siblings")
	}
}

func TestFSGitStatusDetection(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not installed")
	}
	srv, slug, _, repoDir, _ := newTestFSServer(t)

	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	gitRun("init", "-b", "main")
	mustWriteFile(t, filepath.Join(repoDir, "clean.go"), []byte("package a\n"))
	mustWriteFile(t, filepath.Join(repoDir, "mod.go"), []byte("package a\n"))
	gitRun("add", "clean.go", "mod.go")
	gitRun("commit", "-m", "init")

	// Modify mod.go, stage added.go, create untracked.go.
	mustWriteFile(t, filepath.Join(repoDir, "mod.go"), []byte("package a\n// edited\n"))
	mustWriteFile(t, filepath.Join(repoDir, "added.go"), []byte("package a\n// new\n"))
	gitRun("add", "added.go")
	mustWriteFile(t, filepath.Join(repoDir, "untracked.go"), []byte("package a\n// untracked\n"))

	cases := []struct {
		file string
		want string
	}{
		{"clean.go", ""},
		{"mod.go", "M"},
		{"added.go", "A"},
		{"untracked.go", "U"},
	}
	for _, tc := range cases {
		rec := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs?path=%s", slug, url.QueryEscape(tc.file)), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", tc.file, rec.Code, rec.Body.String())
		}
		var resp FsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.GitStatus != tc.want {
			t.Errorf("%s: git_status = %q, want %q", tc.file, resp.GitStatus, tc.want)
		}
		if resp.GitRelPath != tc.file {
			t.Errorf("%s: git_rel_path = %q, want %q", tc.file, resp.GitRelPath, tc.file)
		}
		if resp.GitWorktree == "" {
			t.Errorf("%s: expected non-empty git_worktree", tc.file)
		}
	}
}

func TestFSSecuritySymlinksFIFOSensitiveDenylistAndZeroPathLogging(t *testing.T) {
	srv, slug, homeDir, repoDir, logBuf := newTestFSServer(t)

	// Symlink escapes.
	escapeEtc := filepath.Join(repoDir, "escape")
	if err := os.Symlink("/etc/passwd", escapeEtc); err != nil {
		t.Fatal(err)
	}
	escapeSec := filepath.Join(repoDir, "sec")
	if err := os.Symlink("/run/repose/secrets/FOO", escapeSec); err != nil {
		t.Fatal(err)
	}
	etcDirLink := filepath.Join(repoDir, "etcdir")
	if err := os.Symlink("/etc", etcDirLink); err != nil {
		t.Fatal(err)
	}

	// FIFO (named pipe) — must be rejected without hanging.
	fifoPath := filepath.Join(repoDir, "named.pipe")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	// Sensitive files & dirs (both existing and missing).
	sensitivePaths := []string{
		filepath.Join(homeDir, ".ssh", "id_ed25519"),
		filepath.Join(homeDir, ".ssh", "config"),
		filepath.Join(homeDir, ".gnupg", "secring.gpg"),
		filepath.Join(homeDir, ".aws", "credentials"),
		filepath.Join(homeDir, ".kube", "config"),
		filepath.Join(homeDir, ".azure", "accessTokens.json"),
		filepath.Join(homeDir, ".gcloud", "credentials.db"),
		filepath.Join(homeDir, ".password-store", "prod.gpg"),
		filepath.Join(homeDir, ".config", "gh", "hosts.yml"),
		filepath.Join(homeDir, ".config", "gcloud", "application_default_credentials.json"),
		filepath.Join(homeDir, ".config", "op", "config"),
		filepath.Join(homeDir, ".config", "sops", "age", "keys.txt"),
		filepath.Join(homeDir, ".repose", "project.json"),
		filepath.Join(homeDir, ".config", "repose", "tokens.json"),
		filepath.Join(homeDir, ".docker", "config.json"),
		filepath.Join(homeDir, ".claude", ".credentials.json"),
		filepath.Join(homeDir, ".claude.json"),
		filepath.Join(homeDir, ".codex", "auth.json"),
		filepath.Join(homeDir, ".local", "share", "opencode", "auth.json"),
		filepath.Join(homeDir, ".gemini", "oauth_creds.json"),
		filepath.Join(repoDir, "logto-m2m-secret"),
		filepath.Join(repoDir, ".env"),
		filepath.Join(repoDir, ".env.local"),
		filepath.Join(repoDir, ".env.production"),
		filepath.Join(homeDir, ".netrc"),
		filepath.Join(homeDir, "_netrc"),
		filepath.Join(homeDir, ".npmrc"),
		filepath.Join(homeDir, ".pypirc"),
		filepath.Join(homeDir, ".pgpass"),
		filepath.Join(homeDir, ".my.cnf"),
		filepath.Join(homeDir, ".git-credentials"),
		filepath.Join(repoDir, ".htpasswd"),
		filepath.Join(homeDir, ".bash_history"),
		filepath.Join(homeDir, ".zsh_history"),
		filepath.Join(repoDir, "credentials"),
		filepath.Join(repoDir, "credentials.json"),
		filepath.Join(repoDir, "auth.json"),
		filepath.Join(repoDir, "master.key"),
		filepath.Join(repoDir, "vault.key"),
		filepath.Join(repoDir, "id_rsa"),
		filepath.Join(repoDir, "id_ed25519"),
		filepath.Join(repoDir, "id_ed25519_sk"),
		filepath.Join(repoDir, "id_ecdsa-prod"),
		filepath.Join(repoDir, "cert.pem"),
		filepath.Join(repoDir, "server.key"),
		filepath.Join(repoDir, "bundle.p12"),
		filepath.Join(repoDir, "bundle.pfx"),
		filepath.Join(repoDir, "putty.ppk"),
		filepath.Join(repoDir, "store.jks"),
		filepath.Join(repoDir, "app.keystore"),
		filepath.Join(repoDir, "vault.kdbx"),
		filepath.Join(repoDir, "corp.ovpn"),
		filepath.Join(repoDir, "backup.age"),
		filepath.Join(repoDir, "service-account-prod.json"),
		filepath.Join(repoDir, "aws_secret_access_key.txt"),
	}
	for _, p := range sensitivePaths {
		mustWriteFile(t, p, []byte("super-secret-value"))
	}

	// Renamed private keys caught by content sniff.
	mustWriteFile(t, filepath.Join(repoDir, "notes.txt"), []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nabcdef\n-----END OPENSSH PRIVATE KEY-----\n"))
	mustWriteFile(t, filepath.Join(repoDir, "age-note.txt"), []byte("# comment\nAGE-SECRET-KEY-1QQQQQQQQQQQQ\n"))

	// Symlink inside repo pointing to a sensitive file.
	linkToEnv := filepath.Join(repoDir, "innocent.txt")
	if err := os.Symlink(filepath.Join(repoDir, ".env"), linkToEnv); err != nil {
		t.Fatal(err)
	}

	// Allowed exceptions.
	allowedFiles := []string{
		filepath.Join(repoDir, ".env.example"),
		filepath.Join(repoDir, ".env.sample"),
		filepath.Join(repoDir, ".env.template"),
		filepath.Join(repoDir, ".env.dist"),
		filepath.Join(repoDir, "id_ed25519.pub"),
		filepath.Join(repoDir, "id_rsa.pub"),
		filepath.Join(repoDir, "id_ed25519_sk.pub"),
		filepath.Join(repoDir, "secret_tenant_canary_file.txt"),
	}
	for _, p := range allowedFiles {
		mustWriteFile(t, p, []byte("public-safe-content\n"))
	}

	type errPayload struct {
		Error       string         `json:"error"`
		Code        string         `json:"code"`
		DisplayPath string         `json:"display_path"`
		ParentPath  string         `json:"parent_path"`
		Breadcrumbs []FsBreadcrumb `json:"breadcrumbs"`
	}

	assertErrCode := func(endpoint, rawPath string, wantStatus int, wantCode string) errPayload {
		t.Helper()
		rec := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/%s?path=%s", slug, endpoint, url.QueryEscape(rawPath)), nil)
		if rec.Code != wantStatus {
			t.Errorf("%s path=%q: status = %d, want %d (body: %s)", endpoint, rawPath, rec.Code, wantStatus, rec.Body.String())
			return errPayload{}
		}
		var body errPayload
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Errorf("%s path=%q: non-JSON error body %q", endpoint, rawPath, rec.Body.String())
			return errPayload{}
		}
		if body.Code != wantCode {
			t.Errorf("%s path=%q: code = %q, want %q", endpoint, rawPath, body.Code, wantCode)
		}
		return body
	}

	// Hard-denied & outside-roots checks (including symlink escapes and ancestor symlink escapes).
	outsideCases := []string{
		"/etc/passwd",
		"/etc/does-not-exist",
		"/run/repose/secrets/FOO",
		"/proc/self/environ",
		"/sys/kernel/hostname",
		"/dev/null",
		"/var/log/syslog",
		"/root/.bashrc",
		escapeEtc,
		escapeSec,
		filepath.Join(etcDirLink, "nonexistent"),
		"../../../../../../../../etc/passwd",
	}
	for _, p := range outsideCases {
		res := assertErrCode("fs", p, http.StatusForbidden, "outside_allowed_roots")
		if res.DisplayPath != "" || len(res.Breadcrumbs) != 0 || res.ParentPath != "" {
			t.Errorf("outside_allowed_roots path=%q leaked breadcrumb metadata: %+v", p, res)
		}
		assertErrCode("fs/raw", p, http.StatusForbidden, "outside_allowed_roots")
	}

	// Sensitive denylist checks (both /fs and /fs/raw).
	for _, p := range append(sensitivePaths,
		filepath.Join(repoDir, "notes.txt"),
		filepath.Join(repoDir, "age-note.txt"),
		linkToEnv,
		filepath.Join(repoDir, ".env.nonexistent"), // non-leaking 403 even when missing
		filepath.Join(homeDir, ".ssh", "missing_key"),
	) {
		assertErrCode("fs", p, http.StatusForbidden, "sensitive_file_blocked")
		assertErrCode("fs/raw", p, http.StatusForbidden, "sensitive_file_blocked")
	}

	// Verify 403 sensitive_file_blocked inside allowed roots includes ~-shortened display_path & breadcrumbs.
	envErr := assertErrCode("fs", filepath.Join(repoDir, ".env"), http.StatusForbidden, "sensitive_file_blocked")
	if envErr.DisplayPath != "~/repo/.env" {
		t.Errorf("sensitive .env display_path = %q, want %q", envErr.DisplayPath, "~/repo/.env")
	}
	if envErr.ParentPath != repoDir {
		t.Errorf("sensitive .env parent_path = %q, want %q", envErr.ParentPath, repoDir)
	}
	if len(envErr.Breadcrumbs) != 3 || envErr.Breadcrumbs[0].Name != "~" || envErr.Breadcrumbs[2].Name != ".env" {
		t.Errorf("sensitive .env breadcrumbs = %+v, want [~ repo .env]", envErr.Breadcrumbs)
	}
	// Parent of ~/.ssh/id_ed25519 is ~/.ssh (sensitive), so parent_path must stay empty.
	sshErr := assertErrCode("fs", filepath.Join(homeDir, ".ssh", "id_ed25519"), http.StatusForbidden, "sensitive_file_blocked")
	if sshErr.ParentPath != "" {
		t.Errorf("sensitive ~/.ssh/id_ed25519 parent_path = %q, want empty", sshErr.ParentPath)
	}

	// FIFO rejected without blocking on both endpoints.
	assertErrCode("fs", fifoPath, http.StatusBadRequest, "unsupported_file_type")
	assertErrCode("fs/raw", fifoPath, http.StatusBadRequest, "unsupported_file_type")

	// Control chars / NUL rejected.
	assertErrCode("fs", "bad\x00path", http.StatusBadRequest, "invalid_path")
	assertErrCode("fs/raw", "bad\npath", http.StatusBadRequest, "invalid_path")

	// Missing normal file inside allowed root -> 404 not_found with ~-shortened display_path & breadcrumbs.
	missingErr := assertErrCode("fs", filepath.Join(repoDir, "missing-canary-file.txt"), http.StatusNotFound, "not_found")
	if missingErr.DisplayPath != "~/repo/missing-canary-file.txt" {
		t.Errorf("404 display_path = %q, want %q", missingErr.DisplayPath, "~/repo/missing-canary-file.txt")
	}
	if missingErr.ParentPath != repoDir {
		t.Errorf("404 parent_path = %q, want %q", missingErr.ParentPath, repoDir)
	}
	if len(missingErr.Breadcrumbs) != 3 || missingErr.Breadcrumbs[2].Name != "missing-canary-file.txt" {
		t.Errorf("404 breadcrumbs = %+v, want [~ repo missing-canary-file.txt]", missingErr.Breadcrumbs)
	}
	assertErrCode("fs/raw", filepath.Join(repoDir, "missing-canary-file.txt"), http.StatusNotFound, "not_found")

	// Allowed exceptions succeed on both /fs and /fs/raw.
	for _, p := range allowedFiles {
		rec := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs?path=%s", slug, url.QueryEscape(p)), nil)
		if rec.Code != http.StatusOK {
			t.Errorf("allowed file %q on /fs: got %d (%s)", p, rec.Code, rec.Body.String())
		}
		recRaw := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=%s", slug, url.QueryEscape(p)), nil)
		if recRaw.Code != http.StatusOK {
			t.Errorf("allowed file %q on /fs/raw: got %d (%s)", p, recRaw.Code, recRaw.Body.String())
		}
	}

	// Privacy invariant (OBSERVABILITY.md): zero tenant paths or filenames in logs.
	logged := logBuf.String()
	for _, needle := range []string{
		"secret_tenant_canary_file.txt",
		"missing-canary-file.txt",
		"super-secret-value",
		"notes.txt",
		"id_ed25519",
		homeDir,
	} {
		if strings.Contains(logged, needle) {
			t.Fatalf("tenant path/secret %q leaked into server logs:\n%s", needle, logged)
		}
	}
}

func TestFSRawHeadersMagicSniffRangeETagAndSizeCap(t *testing.T) {
	srv, slug, _, repoDir, _ := newTestFSServer(t)

	realPNG := makeTestFSPNG(t, 20, 15)
	mustWriteFile(t, filepath.Join(repoDir, "shot.png"), realPNG)
	mustWriteFile(t, filepath.Join(repoDir, "evil.png"), []byte("<html><script>alert(1)</script></html>"))
	mustWriteFile(t, filepath.Join(repoDir, "page.html"), []byte("<html><body>hello</body></html>"))
	mustWriteFile(t, filepath.Join(repoDir, "vector.svg"), []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"><script>alert(1)</script></svg>"))
	mustWriteFile(t, filepath.Join(repoDir, "range.bin"), []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"))

	// Create a >50 MiB sparse file to test 413 without wasting disk space.
	hugePath := filepath.Join(repoDir, "huge.bin")
	hf, err := os.Create(hugePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := hf.Truncate(fsMaxRawBytes + 1); err != nil {
		_ = hf.Close()
		t.Fatal(err)
	}
	_ = hf.Close()

	// 1. Verified PNG -> inline + img-src CSP + nosniff + ETag.
	recPNG := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=shot.png", slug), nil)
	if recPNG.Code != http.StatusOK {
		t.Fatalf("shot.png: status %d", recPNG.Code)
	}
	if ct := recPNG.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("shot.png Content-Type = %q, want image/png", ct)
	}
	if cd := recPNG.Header().Get("Content-Disposition"); cd != `inline; filename="shot.png"` {
		t.Errorf("shot.png Content-Disposition = %q", cd)
	}
	if csp := recPNG.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; img-src 'self'" {
		t.Errorf("shot.png CSP = %q", csp)
	}
	if xcto := recPNG.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Errorf("shot.png nosniff = %q", xcto)
	}
	if cc := recPNG.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Errorf("shot.png Cache-Control = %q", cc)
	}
	if !bytes.Equal(recPNG.Body.Bytes(), realPNG) {
		t.Errorf("shot.png body mismatch")
	}

	// 1b. Verified PNG with ?download=1 -> attachment + sandbox CSP.
	recPNGDl := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=shot.png&download=1", slug), nil)
	if cd := recPNGDl.Header().Get("Content-Disposition"); cd != `attachment; filename="shot.png"` {
		t.Errorf("shot.png download=1 Content-Disposition = %q", cd)
	}
	if csp := recPNGDl.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; sandbox" {
		t.Errorf("shot.png download=1 CSP = %q", csp)
	}

	// 1c. If-None-Match on /fs/raw -> 304 Not Modified.
	rawETag := recPNG.Header().Get("ETag")
	if rawETag == "" {
		t.Fatalf("expected non-empty ETag on /fs/raw")
	}
	rec304 := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=shot.png", slug), map[string]string{
		"If-None-Match": rawETag,
	})
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 on /fs/raw If-None-Match, got %d", rec304.Code)
	}

	// 2. Fake .png containing HTML -> attachment + sandbox CSP + nosniff (NEVER inline!).
	recFake := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=evil.png", slug), nil)
	if recFake.Code != http.StatusOK {
		t.Fatalf("evil.png: status %d", recFake.Code)
	}
	if cd := recFake.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") {
		t.Errorf("evil.png MUST be served as attachment, got %q", cd)
	}
	if csp := recFake.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; sandbox" {
		t.Errorf("evil.png CSP = %q, want sandbox", csp)
	}
	if xcto := recFake.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Errorf("evil.png nosniff = %q", xcto)
	}

	// 3. HTML and SVG -> attachment + sandbox CSP + nosniff.
	for _, f := range []string{"page.html", "vector.svg"} {
		rec := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=%s", slug, f), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", f, rec.Code)
		}
		if cd := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") {
			t.Errorf("%s Content-Disposition = %q, want attachment", f, cd)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; sandbox" {
			t.Errorf("%s CSP = %q, want sandbox", f, csp)
		}
		if xcto := rec.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
			t.Errorf("%s nosniff = %q", f, xcto)
		}
	}

	// 4. HTTP Range -> 206 Partial Content.
	recRange := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=range.bin", slug), map[string]string{
		"Range": "bytes=0-9",
	})
	if recRange.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", recRange.Code)
	}
	if got := recRange.Body.String(); got != "0123456789" {
		t.Fatalf("Range body = %q, want 0123456789", got)
	}
	if ar := recRange.Header().Get("Accept-Ranges"); ar != "bytes" {
		t.Errorf("Accept-Ranges = %q, want bytes", ar)
	}
	if cr := recRange.Header().Get("Content-Range"); cr != "bytes 0-9/36" {
		t.Errorf("Content-Range = %q, want bytes 0-9/36", cr)
	}

	// 5. Oversized (>50 MiB) -> 413 JSON {code: "file_too_large"}.
	recHuge := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=huge.bin", slug), nil)
	if recHuge.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >50 MiB file, got %d: %s", recHuge.Code, recHuge.Body.String())
	}
	var hugeErr map[string]string
	if err := json.Unmarshal(recHuge.Body.Bytes(), &hugeErr); err != nil || hugeErr["code"] != "file_too_large" {
		t.Fatalf("expected file_too_large JSON error, got %q", recHuge.Body.String())
	}

	// 6. Missing path param or directory on /fs/raw -> 400.
	recEmpty := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw", slug), nil)
	if recEmpty.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty path on /fs/raw, got %d", recEmpty.Code)
	}
	recDir := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=.", slug), nil)
	if recDir.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for dir on /fs/raw, got %d", recDir.Code)
	}
}

func TestFSRawConditionalETagAndCrossPrefixMatch(t *testing.T) {
	srv, slug, _, repoDir, _ := newTestFSServer(t)

	imgPath := filepath.Join(repoDir, "shot.png")
	png1 := makeTestFSPNG(t, 8, 8)
	if err := os.WriteFile(imgPath, png1, 0o644); err != nil {
		t.Fatal(err)
	}

	// Fetch /fs metadata to obtain the "fs-..." ETag.
	metaRec := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs?path=shot.png", slug), nil)
	if metaRec.Code != http.StatusOK {
		t.Fatalf("/fs status = %d", metaRec.Code)
	}
	fsETag := metaRec.Header().Get("ETag")
	if fsETag == "" {
		t.Fatal("expected non-empty /fs ETag")
	}

	// Fetch /fs/raw to obtain the "raw-..." ETag.
	rawRec := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=shot.png", slug), nil)
	if rawRec.Code != http.StatusOK {
		t.Fatalf("/fs/raw status = %d", rawRec.Code)
	}
	rawETag := rawRec.Header().Get("ETag")
	if rawETag == "" {
		t.Fatal("expected non-empty /fs/raw ETag")
	}

	// Conditional /fs/raw with matching raw ETag returns 304 Not Modified.
	notModRaw := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=shot.png", slug), map[string]string{
		"If-None-Match": rawETag,
	})
	if notModRaw.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching raw ETag, got %d", notModRaw.Code)
	}

	// Conditional /fs/raw with matching /fs ETag prefix also returns 304 Not Modified.
	notModFS := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=shot.png", slug), map[string]string{
		"If-None-Match": fsETag,
	})
	if notModFS.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching fs ETag, got %d", notModFS.Code)
	}

	// Overwrite shot.png with a different size/mtime -> conditional request returns 200 with new bytes and ETag.
	png2 := makeTestFSPNG(t, 24, 24)
	if err := os.WriteFile(imgPath, png2, 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(imgPath, future, future)

	updatedRec := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=shot.png", slug), map[string]string{
		"If-None-Match": rawETag,
	})
	if updatedRec.Code != http.StatusOK {
		t.Fatalf("expected 200 after overwrite, got %d", updatedRec.Code)
	}
	if updatedRec.Header().Get("ETag") == rawETag {
		t.Fatalf("expected new ETag after overwrite, still got %q", rawETag)
	}
	if !bytes.Equal(updatedRec.Body.Bytes(), png2) {
		t.Fatalf("expected updated PNG bytes (%d bytes), got %d bytes", len(png2), updatedRec.Body.Len())
	}
}

func TestFSRawFastPathSkipsWorktreeDiscoveryAndKeepsSecurityInvariants(t *testing.T) {
	srv, slug, homeDir, repoDir, _ := newTestFSServer(t)

	// Absolute image inside $HOME serves cleanly without populating worktreesCache.
	homeImg := filepath.Join(homeDir, "fast-shot.png")
	png := makeTestFSPNG(t, 6, 6)
	if err := os.WriteFile(homeImg, png, 0o644); err != nil {
		t.Fatal(err)
	}

	// Ensure worktreesCache starts empty.
	srv.runner.worktreesCache.Forget(srv.repoRootPath())
	rec := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=%s", slug, url.QueryEscape(homeImg)), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("fast-path /fs/raw status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), png) {
		t.Fatalf("fast-path body mismatch: got %d bytes, want %d", rec.Body.Len(), len(png))
	}

	// Verify worktreesCache was never populated by the fast-path absolute request.
	srv.runner.worktreesCache.mu.Lock()
	_, cachedAfterAbs := srv.runner.worktreesCache.entries[srv.repoRootPath()]
	srv.runner.worktreesCache.mu.Unlock()
	if cachedAfterAbs {
		t.Fatalf("expected fast-path absolute /fs/raw to skip DiscoverWorktrees completely")
	}

	// Symlink escaping outside allowed roots must still be rejected with 403 outside_allowed_roots.
	escapeLink := filepath.Join(repoDir, "escape.png")
	if err := os.Symlink("/etc/hosts", escapeLink); err != nil {
		t.Fatal(err)
	}
	recEsc := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=%s", slug, url.QueryEscape(escapeLink)), nil)
	if recEsc.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for escaping symlink on fast path, got %d", recEsc.Code)
	}
	if !strings.Contains(recEsc.Body.String(), "outside_allowed_roots") {
		t.Fatalf("expected outside_allowed_roots error, got %s", recEsc.Body.String())
	}

	// Explicit worktree parameter uses the runner's cached worktrees coalescer.
	repoImg := filepath.Join(repoDir, "wt-shot.png")
	if err := os.WriteFile(repoImg, png, 0o644); err != nil {
		t.Fatal(err)
	}
	recWT := doFSReq(t, srv, fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=wt-shot.png&worktree=%s", slug, url.QueryEscape(repoDir)), nil)
	if recWT.Code != http.StatusOK {
		t.Fatalf("explicit worktree /fs/raw status = %d, body = %s", recWT.Code, recWT.Body.String())
	}
	srv.runner.worktreesCache.mu.Lock()
	_, cachedAfterWT := srv.runner.worktreesCache.entries[srv.repoRootPath()]
	srv.runner.worktreesCache.mu.Unlock()
	if !cachedAfterWT {
		t.Fatalf("expected explicit worktree /fs/raw to populate runner.worktreesCache")
	}
}
