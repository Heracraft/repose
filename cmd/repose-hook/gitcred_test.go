package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/connectors"
)

func TestGitCredentialMultiOrgRepoTokens(t *testing.T) {
	dir := t.TempDir()
	cdir := filepath.Join(dir, "github")
	if err := os.MkdirAll(cdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cdir, connectors.TokenFile), []byte("tok-primary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cdir, connectors.GitHubRepositoriesFile), []byte("teKsafari/izma\nHeracraft/repose-internal\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cdir, connectors.GitHubRepoTokensFile), []byte(`{"teksafari/izma":"tok-teksafari","heracraft/repose-internal":"tok-heracraft"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPOSE_CONNECTORS_DIR", dir)

	cases := []struct {
		path string
		want string
	}{
		{"teKsafari/izma.git", "password=tok-teksafari"},
		{"Heracraft/repose-internal.git", "password=tok-heracraft"},
		{"OtherOrg/secret.git", ""},
	}
	for _, tc := range cases {
		var out, errBuf bytes.Buffer
		in := strings.NewReader("protocol=https\nhost=github.com\npath=" + tc.path + "\n\n")
		rc := gitCredential([]string{"github", "get"}, in, &out, &errBuf)
		if rc != 0 {
			t.Fatalf("rc=%d for %s", rc, tc.path)
		}
		if tc.want == "" {
			if out.Len() != 0 {
				t.Fatalf("expected no credential for %s, got %q", tc.path, out.String())
			}
		} else if !strings.Contains(out.String(), tc.want) {
			t.Fatalf("for %s got %q, want %q", tc.path, out.String(), tc.want)
		}
	}
}
