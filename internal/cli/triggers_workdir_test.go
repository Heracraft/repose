//go:build !desktopd

package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/testguest"
)

func TestTriggerGuestDirUsesCheckoutWhenSet(t *testing.T) {
	cases := []struct {
		slug, checkout, workdir, want string
	}{
		{"e2e-todo", "todo", "", "~/todo"},
		{"e2e-todo", "todo", "checkout", "~/todo"},
		{"e2e-todo", "todo", "worktree-1", "~/todo-worktree-1"},
		{"e2e-todo", "", "", "~/e2e-todo"},
		{"e2e-todo", "", "checkout", "~/e2e-todo"},
		{"e2e-todo", "", "worktree-1", "~/e2e-todo-worktree-1"},
		{"e2e-todo", "todo", "~/custom", "~/custom"},
		{"e2e-todo", "todo", "/srv/app", "/srv/app"},
	}
	for _, tc := range cases {
		if got := triggerGuestDir(tc.slug, tc.checkout, tc.workdir); got != tc.want {
			t.Errorf("triggerGuestDir(%q, %q, %q) = %q, want %q", tc.slug, tc.checkout, tc.workdir, got, tc.want)
		}
	}
}

func TestTriggerPromptUsesCheckoutDirectory(t *testing.T) {
	guestHome := t.TempDir()
	privPath, pub := cachedClientKey(t)
	guest, err := testguest.New(guestHome, pub)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(guest.Close)

	host, port, _ := strings.Cut(guest.Addr, ":")
	target := sshTarget{Args: []string{
		"-p", port,
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "IdentitiesOnly=yes",
		"-o", "BatchMode=yes",
		"-i", privPath,
		"guest@" + host,
	}}
	e := &Env{TargetFor: func(string) sshTarget { return target }}
	ctx := context.Background()

	// 1. project.Checkout set to "todo" while slug is "e2e-todo": checkout + worktree-1.
	co := "todo"
	proj := &Project{Slug: "e2e-todo", Checkout: &co}
	if err := triggerPrompt(ctx, e, proj, "checkout", ".repose/triggers/nightly.md", "run nightly"); err != nil {
		t.Fatalf("write checkout prompt: %v", err)
	}
	gotPath := filepath.Join(guestHome, "todo", ".repose", "triggers", "nightly.md")
	if b, err := os.ReadFile(gotPath); err != nil || string(b) != "run nightly" {
		t.Fatalf("checkout prompt at %s: %q (%v)", gotPath, b, err)
	}
	if _, err := os.Stat(filepath.Join(guestHome, "e2e-todo")); !os.IsNotExist(err) {
		t.Fatalf("empty ~/e2e-todo was created: %v", err)
	}
	// Verify --prompt-file check finds the file in ~/todo.
	if err := triggerPrompt(ctx, e, proj, "checkout", ".repose/triggers/nightly.md", ""); err != nil {
		t.Fatalf("check checkout prompt: %v", err)
	}

	if err := triggerPrompt(ctx, e, proj, "worktree-1", ".repose/triggers/wt.md", "run wt"); err != nil {
		t.Fatalf("write worktree-1 prompt: %v", err)
	}
	wtPath := filepath.Join(guestHome, "todo-worktree-1", ".repose", "triggers", "wt.md")
	if b, err := os.ReadFile(wtPath); err != nil || string(b) != "run wt" {
		t.Fatalf("worktree-1 prompt at %s: %q (%v)", wtPath, b, err)
	}

	// 2. project.Checkout is nil on the API, but ~/.repose/checkout on the guest names "todo".
	if err := os.MkdirAll(filepath.Join(guestHome, ".repose"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(guestHome, ".repose", "checkout"), []byte("todo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	projNil := &Project{Slug: "e2e-todo"}
	if err := triggerPrompt(ctx, e, projNil, "checkout", ".repose/triggers/from-guest.md", "guest checkout"); err != nil {
		t.Fatalf("write prompt with nil project.Checkout: %v", err)
	}
	guestCoPath := filepath.Join(guestHome, "todo", ".repose", "triggers", "from-guest.md")
	if b, err := os.ReadFile(guestCoPath); err != nil || string(b) != "guest checkout" {
		t.Fatalf("guest checkout prompt at %s: %q (%v)", guestCoPath, b, err)
	}

	// 3. Fallback to slug when neither project.Checkout nor ~/.repose/checkout is set.
	if err := os.Remove(filepath.Join(guestHome, ".repose", "checkout")); err != nil {
		t.Fatal(err)
	}
	if err := triggerPrompt(ctx, e, projNil, "checkout", ".repose/triggers/fallback.md", "slug fallback"); err != nil {
		t.Fatalf("write fallback prompt: %v", err)
	}
	fallbackPath := filepath.Join(guestHome, "e2e-todo", ".repose", "triggers", "fallback.md")
	if b, err := os.ReadFile(fallbackPath); err != nil || string(b) != "slug fallback" {
		t.Fatalf("fallback prompt at %s: %q (%v)", fallbackPath, b, err)
	}
}
