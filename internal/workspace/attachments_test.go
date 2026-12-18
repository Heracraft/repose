package workspace

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultAttachmentDirResolution(t *testing.T) {
	t.Run("respects absolute XDG_STATE_HOME", func(t *testing.T) {
		xdg := filepath.Join(t.TempDir(), "xdg-state")
		t.Setenv("XDG_STATE_HOME", xdg)
		t.Setenv("HOME", filepath.Join(t.TempDir(), "home"))

		store := NewAttachmentStore("")
		want := filepath.Join(xdg, "repose", "workspace-attachments")
		if store.BaseDir() != want {
			t.Fatalf("BaseDir() = %q, want %q", store.BaseDir(), want)
		}
		if store.legacyDir != filepath.Clean(legacyAttachmentDir) {
			t.Fatalf("legacyDir = %q, want %q", store.legacyDir, legacyAttachmentDir)
		}
	})

	t.Run("defaults to ~/.local/state/repose/workspace-attachments when XDG_STATE_HOME unset or relative", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "home")
		t.Setenv("HOME", home)
		t.Setenv("XDG_STATE_HOME", "")

		store := NewAttachmentStore("")
		want := filepath.Join(home, ".local", "state", "repose", "workspace-attachments")
		if store.BaseDir() != want {
			t.Fatalf("BaseDir() = %q, want %q", store.BaseDir(), want)
		}
		if store.legacyDir != filepath.Clean(legacyAttachmentDir) {
			t.Fatalf("legacyDir = %q, want %q", store.legacyDir, legacyAttachmentDir)
		}

		// Relative XDG_STATE_HOME must be ignored per XDG spec.
		t.Setenv("XDG_STATE_HOME", "relative/state")
		storeRel := NewAttachmentStore("")
		if storeRel.BaseDir() != want {
			t.Fatalf("BaseDir() with relative XDG_STATE_HOME = %q, want %q", storeRel.BaseDir(), want)
		}
	})

	t.Run("falls back to /tmp/repose-paste only when UserHomeDir fails", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", "")
		t.Setenv("HOME", "")

		store := NewAttachmentStore("")
		if store.BaseDir() != filepath.Clean(legacyAttachmentDir) {
			t.Fatalf("BaseDir() = %q, want %q", store.BaseDir(), legacyAttachmentDir)
		}
		if store.legacyDir != "" {
			t.Fatalf("expected empty legacyDir when baseDir is already legacy dir, got %q", store.legacyDir)
		}
	})

	t.Run("explicit AttachmentDir disables legacy fallback", func(t *testing.T) {
		custom := filepath.Join(t.TempDir(), "custom-attachments")
		store := NewAttachmentStore(custom)
		if store.BaseDir() != custom {
			t.Fatalf("BaseDir() = %q, want %q", store.BaseDir(), custom)
		}
		if store.legacyDir != "" {
			t.Fatalf("expected empty legacyDir for explicit baseDir, got %q", store.legacyDir)
		}
	})
}

func TestAttachmentStoreLegacyFallbackAndSecurity(t *testing.T) {
	legacyRoot := filepath.Join(t.TempDir(), "legacy-paste")
	legacyStore := NewAttachmentStore(legacyRoot)

	pngBytes := makeTestPNG(t, 10, 8)
	legacyAtt, err := legacyStore.Save("kanali", "pre-upgrade.png", bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("Save into legacy store: %v", err)
	}

	// Primary dir does not exist yet (simulates fresh upgrade before first upload).
	primaryRoot := filepath.Join(t.TempDir(), "state", "repose", "workspace-attachments")
	store := NewAttachmentStore(primaryRoot)
	store.legacyDir = legacyRoot

	opened, err := store.Open("kanali", legacyAtt.ID)
	if err != nil {
		t.Fatalf("Open legacy attachment before primary dir exists: %v", err)
	}
	if opened.Path != legacyAtt.Path || opened.MIME != "image/png" || !opened.IsImage {
		t.Fatalf("unexpected legacy OpenedAttachment: %+v", opened)
	}

	// ServeAttachment serves legacy PNG with full hardened headers.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, legacyAtt.PreviewURL, nil)
	if err := store.ServeAttachment(rec, req, "kanali", legacyAtt.ID); err != nil {
		t.Fatalf("ServeAttachment legacy: %v", err)
	}
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("legacy ServeAttachment status=%d len=%d, want 200 len=%d", rec.Code, rec.Body.Len(), len(pngBytes))
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "inline;") {
		t.Fatalf("Content-Disposition = %q, want inline;...", got)
	}

	// Resolve returns canonical verified AttachmentRef with dimensions.
	ref, err := store.Resolve("kanali", legacyAtt.ID)
	if err != nil {
		t.Fatalf("Resolve legacy: %v", err)
	}
	if ref.ID != legacyAtt.ID || ref.Width != 10 || ref.Height != 8 || !ref.IsImage {
		t.Fatalf("unexpected resolved legacy ref: %+v", ref)
	}

	// Cross-machine IDOR and path traversal are still refused on legacy fallback.
	if _, err := store.Open("other-machine", legacyAtt.ID); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatalf("expected ErrAttachmentNotFound for cross-machine legacy Open, got %v", err)
	}
	for _, badMachine := range []string{"../etc", "kanali/sub", ""} {
		if _, err := store.Open(badMachine, legacyAtt.ID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected ErrAttachmentNotFound for machine=%q, got %v", badMachine, err)
		}
	}
	for _, badID := range []string{"../etc/passwd", "att-../secret", "att-1234", ""} {
		if _, err := store.Open("kanali", badID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected ErrAttachmentNotFound for id=%q, got %v", badID, err)
		}
	}

	// Symlink file inside legacy dir must be refused.
	secretFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secretFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	symID := "att-abcdef0123456789"
	symPath := filepath.Join(legacyRoot, "kanali", symID+"-leak.txt")
	if err := os.Symlink(secretFile, symPath); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open("kanali", symID); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatalf("expected symlink in legacy dir to be refused, got %v", err)
	}

	// Symlinked primary baseDir must be rejected immediately (never silently fall back).
	symBase := filepath.Join(t.TempDir(), "sym-base")
	if err := os.Symlink(t.TempDir(), symBase); err != nil {
		t.Fatal(err)
	}
	symStore := NewAttachmentStore(symBase)
	symStore.legacyDir = legacyRoot
	if _, err := symStore.Open("kanali", legacyAtt.ID); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatalf("expected symlinked baseDir to refuse legacy fallback, got %v", err)
	}

	// Sweep on primary store MUST NOT touch legacyDir files (read-only fallback).
	oldTime := time.Now().Add(-60 * 24 * time.Hour)
	if err := os.Chtimes(legacyAtt.Path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Sweep(nil, 30*24*time.Hour, 1024); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if _, err := os.Stat(legacyAtt.Path); err != nil {
		t.Fatalf("Sweep must not mutate legacyDir: %v", err)
	}
}

func TestAttachmentStoreBoundedGC(t *testing.T) {
	chtime := func(t *testing.T, p string, age time.Duration) {
		t.Helper()
		ts := time.Now().Add(-age)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatalf("Chtimes(%s): %v", p, err)
		}
	}

	t.Run("pass1 preserves referenced, <30d, and <1h grace; deletes >30d unreferenced and stale temps", func(t *testing.T) {
		store := NewAttachmentStore(t.TempDir())

		attInFlight, err := store.Save("kanali", "inflight.txt", strings.NewReader("in flight upload"))
		if err != nil {
			t.Fatal(err)
		}
		att48hUnref, err := store.Save("kanali", "two-days.txt", strings.NewReader("two days old unreferenced"))
		if err != nil {
			t.Fatal(err)
		}
		att45dRef, err := store.Save("kanali", "old-ref.txt", strings.NewReader("45 days old referenced"))
		if err != nil {
			t.Fatal(err)
		}
		att35dUnref, err := store.Save("kanali", "old-unref.txt", strings.NewReader("35 days old unreferenced"))
		if err != nil {
			t.Fatal(err)
		}

		// Abandoned temp file >1h old + fresh temp file 10m old.
		machineDir := filepath.Dir(attInFlight.Path)
		staleTmp := filepath.Join(machineDir, ".tmp-att-1111111111111111")
		freshTmp := filepath.Join(machineDir, ".tmp-att-2222222222222222")
		if err := os.WriteFile(staleTmp, []byte("abandoned"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(freshTmp, []byte("uploading"), 0o600); err != nil {
			t.Fatal(err)
		}

		chtime(t, attInFlight.Path, 30*time.Minute)
		chtime(t, att48hUnref.Path, 48*time.Hour)
		chtime(t, att45dRef.Path, 45*24*time.Hour)
		chtime(t, att35dUnref.Path, 35*24*time.Hour)
		chtime(t, staleTmp, 2*time.Hour)
		chtime(t, freshTmp, 10*time.Minute)

		refs := map[string]struct{}{
			att45dRef.ID: {},
		}
		removed, err := store.Sweep(refs, 30*24*time.Hour, 512<<20)
		if err != nil {
			t.Fatalf("Sweep: %v", err)
		}
		if removed != 2 {
			t.Fatalf("removed = %d, want 2 (att35dUnref + staleTmp)", removed)
		}

		for _, kept := range []StoredAttachment{attInFlight, att48hUnref, att45dRef} {
			if _, err := store.Open("kanali", kept.ID); err != nil {
				t.Fatalf("expected %s (%s) to survive sweep, got %v", kept.Name, kept.ID, err)
			}
		}
		if _, err := store.Open("kanali", att35dUnref.ID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected att35dUnref to be deleted, got %v", err)
		}
		if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
			t.Fatalf("expected staleTmp to be deleted, stat err=%v", err)
		}
		if _, err := os.Stat(freshTmp); err != nil {
			t.Fatalf("expected freshTmp inside 1h grace window to survive, err=%v", err)
		}
	})

	t.Run("pass2 enforces maxTotalBytes evicting oldest unreferenced before referenced and skipping grace window", func(t *testing.T) {
		store := NewAttachmentStore(t.TempDir())
		chunk := strings.Repeat("x", 1000)

		unrefOldest, err := store.Save("kanali", "unref-oldest.txt", strings.NewReader(chunk))
		if err != nil {
			t.Fatal(err)
		}
		unrefNewer, err := store.Save("kanali", "unref-newer.txt", strings.NewReader(chunk))
		if err != nil {
			t.Fatal(err)
		}
		refOldest, err := store.Save("kanali", "ref-oldest.txt", strings.NewReader(chunk))
		if err != nil {
			t.Fatal(err)
		}
		refNewer, err := store.Save("kanali", "ref-newer.txt", strings.NewReader(chunk))
		if err != nil {
			t.Fatal(err)
		}

		// Notice refOldest (12d) is older than unrefOldest (10d): unreferenced must STILL be evicted first!
		chtime(t, refOldest.Path, 12*24*time.Hour)
		chtime(t, unrefOldest.Path, 10*24*time.Hour)
		chtime(t, unrefNewer.Path, 5*24*time.Hour)
		chtime(t, refNewer.Path, 3*24*time.Hour)

		refs := map[string]struct{}{
			refOldest.ID: {},
			refNewer.ID:  {},
		}

		// 4000 bytes -> cap 2500: evicts both unreferenced (unrefOldest, unrefNewer), keeps both referenced.
		removed, err := store.Sweep(refs, 30*24*time.Hour, 2500)
		if err != nil {
			t.Fatalf("Sweep cap 2500: %v", err)
		}
		if removed != 2 {
			t.Fatalf("removed = %d, want 2", removed)
		}
		if _, err := store.Open("kanali", unrefOldest.ID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected unrefOldest evicted, got %v", err)
		}
		if _, err := store.Open("kanali", unrefNewer.ID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected unrefNewer evicted, got %v", err)
		}
		if _, err := store.Open("kanali", refOldest.ID); err != nil {
			t.Fatalf("expected refOldest kept while unreferenced could satisfy cap: %v", err)
		}
		if _, err := store.Open("kanali", refNewer.ID); err != nil {
			t.Fatalf("expected refNewer kept: %v", err)
		}

		// Add an in-flight unreferenced upload (1500 bytes, inside 1h grace window).
		// Total is now 3500 bytes; cap 1200 must evict refOldest then refNewer, but NEVER the in-flight upload.
		inFlight, err := store.Save("kanali", "inflight-big.txt", strings.NewReader(strings.Repeat("y", 1500)))
		if err != nil {
			t.Fatal(err)
		}
		chtime(t, inFlight.Path, 15*time.Minute)

		removed, err = store.Sweep(refs, 30*24*time.Hour, 1200)
		if err != nil {
			t.Fatalf("Sweep cap 1200: %v", err)
		}
		if removed != 2 {
			t.Fatalf("removed = %d, want 2 (refOldest + refNewer)", removed)
		}
		if _, err := store.Open("kanali", refOldest.ID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected refOldest evicted over cap, got %v", err)
		}
		if _, err := store.Open("kanali", refNewer.ID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected refNewer evicted over cap, got %v", err)
		}
		if _, err := store.Open("kanali", inFlight.ID); err != nil {
			t.Fatalf("expected in-flight upload within 1h grace window to be protected: %v", err)
		}
	})

	t.Run("enforceDirBudget respects referencedIDsFn during Save", func(t *testing.T) {
		store := NewAttachmentStore(t.TempDir())
		store.maxDir = 2500

		chunk := strings.Repeat("z", 1000)
		refAtt, err := store.Save("kanali", "ref.txt", strings.NewReader(chunk))
		if err != nil {
			t.Fatal(err)
		}
		unrefAtt, err := store.Save("kanali", "unref.txt", strings.NewReader(chunk))
		if err != nil {
			t.Fatal(err)
		}
		// Make refAtt older than unrefAtt; referenced callback must still protect refAtt over unrefAtt.
		chtime(t, refAtt.Path, 10*24*time.Hour)
		chtime(t, unrefAtt.Path, 5*24*time.Hour)

		store.SetReferencedIDsFunc(func() map[string]struct{} {
			return map[string]struct{}{refAtt.ID: {}}
		})

		newAtt, err := store.Save("kanali", "newest.txt", strings.NewReader(chunk))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Open("kanali", unrefAtt.ID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected unrefAtt evicted on budget overflow, got %v", err)
		}
		if _, err := store.Open("kanali", refAtt.ID); err != nil {
			t.Fatalf("expected refAtt preserved on budget overflow: %v", err)
		}
		if _, err := store.Open("kanali", newAtt.ID); err != nil {
			t.Fatalf("expected newAtt readable: %v", err)
		}
	})

	t.Run("enforceDirBudget evicts in-grace unreferenced files and rejects when all in-grace files are referenced", func(t *testing.T) {
		store := NewAttachmentStore(t.TempDir())
		store.maxDir = 2500

		chunk := strings.Repeat("b", 1000)
		// All files are freshly created (inside 1h grace window).
		unref1, err := store.Save("kanali", "in-grace-unref1.txt", strings.NewReader(chunk))
		if err != nil {
			t.Fatal(err)
		}
		ref1, err := store.Save("kanali", "in-grace-ref1.txt", strings.NewReader(chunk))
		if err != nil {
			t.Fatal(err)
		}
		chtime(t, unref1.Path, 20*time.Minute)
		chtime(t, ref1.Path, 10*time.Minute)

		refs := map[string]struct{}{ref1.ID: {}}
		store.SetReferencedIDsFunc(func() map[string]struct{} { return refs })

		// Third 1000-byte upload pushes over 2500-byte cap: fallback evicts oldest in-grace unreferenced (unref1).
		ref2, err := store.Save("kanali", "in-grace-ref2.txt", strings.NewReader(chunk))
		if err != nil {
			t.Fatalf("expected Save to evict in-grace unreferenced file and succeed, got %v", err)
		}
		if _, err := store.Open("kanali", unref1.ID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected unref1 evicted by in-grace fallback, got %v", err)
		}
		if _, err := store.Open("kanali", ref1.ID); err != nil {
			t.Fatalf("expected ref1 kept: %v", err)
		}

		// Now both ref1 and ref2 (2000 bytes total) are referenced and inside grace window.
		// A new 1000-byte upload cannot fit within 2500 without deleting referenced in-grace files -> reject cleanly.
		refs[ref2.ID] = struct{}{}
		if _, err := store.Save("kanali", "over-cap.txt", strings.NewReader(chunk)); !errors.Is(err, ErrAttachmentStorageFull) {
			t.Fatalf("expected ErrAttachmentStorageFull when all in-grace files are referenced, got %v", err)
		}

		// Verify existing referenced files survive and no .tmp-* file leaked.
		if _, err := store.Open("kanali", ref1.ID); err != nil {
			t.Fatalf("ref1 missing after rejected upload: %v", err)
		}
		if _, err := store.Open("kanali", ref2.ID); err != nil {
			t.Fatalf("ref2 missing after rejected upload: %v", err)
		}
		entries, err := os.ReadDir(filepath.Dir(ref1.Path))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".tmp-") {
				t.Fatalf("leaked temp file after rejected upload: %s", e.Name())
			}
		}
	})
}

func TestThreadRunnerReferencedAttachmentIDsAcrossMemoryAndDisk(t *testing.T) {
	threadsDir := t.TempDir()
	attDir := t.TempDir()
	repoDir := t.TempDir()
	homeDir := t.TempDir()

	// Seed a cold persisted thread on disk referencing attDisk + attQueued, plus a thread we will delete.
	store := NewThreadStore(threadsDir)
	srv1 := NewServer(Config{
		RepoRoot:      repoDir,
		HomeDir:       homeDir,
		ThreadsDir:    threadsDir,
		AttachmentDir: attDir,
		Demo:          false,
	})
	localMachine := srv1.fleet.LocalSlug()

	attDisk, err := srv1.attachments.Save(localMachine, "disk-turn.txt", strings.NewReader("from cold disk turn"))
	if err != nil {
		t.Fatal(err)
	}
	attQueued, err := srv1.attachments.Save(localMachine, "disk-queued.txt", strings.NewReader("from cold disk queue"))
	if err != nil {
		t.Fatal(err)
	}
	attMem, err := srv1.attachments.Save(localMachine, "mem-turn.txt", strings.NewReader("from live memory turn"))
	if err != nil {
		t.Fatal(err)
	}
	attDeletedThread, err := srv1.attachments.Save(localMachine, "deleted-thread.txt", strings.NewReader("from deleted thread"))
	if err != nil {
		t.Fatal(err)
	}
	attOrphan, err := srv1.attachments.Save(localMachine, "orphan.txt", strings.NewReader("unreferenced orphan"))
	if err != nil {
		t.Fatal(err)
	}
	srv1.Close()

	// Persist two threads directly on disk; do NOT load coldThread into managed memory on srv2.
	coldRec := persistedThreadRecord{
		Version: threadStoreVersion,
		Detail: ThreadDetail{
			ThreadSummary: ThreadSummary{
				ID:        "thr-cold0001",
				Machine:   localMachine,
				Title:     "Cold persisted thread",
				Agent:     AgentClaude,
				Status:    "idle",
				UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			},
			Turns: []Turn{
				{
					ID:          "turn-1",
					Index:       0,
					Prompt:      "inspect image",
					Attachments: []AttachmentRef{attDisk.ToAttachmentRef()},
				},
			},
			Queue: []QueuedMessage{
				{
					ID:          "q-1",
					Text:        "follow up",
					Attachments: []AttachmentRef{attQueued.ToAttachmentRef()},
				},
			},
		},
	}
	delRec := persistedThreadRecord{
		Version: threadStoreVersion,
		Detail: ThreadDetail{
			ThreadSummary: ThreadSummary{
				ID:        "thr-del00001",
				Machine:   localMachine,
				Title:     "Deleted thread",
				Agent:     AgentClaude,
				Status:    "idle",
				UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			},
			Turns: []Turn{
				{
					ID:          "turn-d1",
					Index:       0,
					Prompt:      "gone",
					Attachments: []AttachmentRef{attDeletedThread.ToAttachmentRef()},
				},
			},
		},
	}
	if err := store.SaveThread(coldRec); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveThread(delRec); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex([]ThreadSummary{coldRec.Detail.ThreadSummary, delRec.Detail.ThreadSummary}); err != nil {
		t.Fatal(err)
	}

	// Start a fresh Server (simulating reboot/restart): coldRec is on disk only (not in runner.managed).
	srv2 := NewServer(Config{
		RepoRoot:      repoDir,
		HomeDir:       homeDir,
		ThreadsDir:    threadsDir,
		AttachmentDir: attDir,
		Demo:          false,
	})
	defer srv2.Close()

	// Add an in-memory-only thread referencing attMem, and mark thr-del00001 deleted in memory.
	srv2.runner.mu.Lock()
	srv2.runner.managed[threadKey(localMachine, "thr-mem00001")] = &ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:      "thr-mem00001",
			Machine: localMachine,
			Title:   "In-memory thread",
		},
		Turns: []Turn{
			{
				ID:          "turn-m1",
				Index:       0,
				Prompt:      "live",
				Attachments: []AttachmentRef{attMem.ToAttachmentRef()},
			},
		},
	}
	srv2.runner.deleted[threadKey(localMachine, "thr-del00001")] = true
	srv2.runner.mu.Unlock()

	// Backdate all 5 attachments to 45 days old so only referenced ones survive Sweep.
	old := time.Now().Add(-45 * 24 * time.Hour)
	for _, att := range []StoredAttachment{attDisk, attQueued, attMem, attDeletedThread, attOrphan} {
		if err := os.Chtimes(att.Path, old, old); err != nil {
			t.Fatal(err)
		}
	}

	refs := srv2.runner.ReferencedAttachmentIDs()
	removed, err := srv2.attachments.Sweep(refs, attachmentSweepAge, maxAttachmentDirBytes)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d, want 2 (attDeletedThread + attOrphan)", removed)
	}

	for _, kept := range []StoredAttachment{attDisk, attQueued, attMem} {
		if _, err := srv2.attachments.Open(localMachine, kept.ID); err != nil {
			t.Fatalf("expected referenced attachment %s to survive sweep: %v", kept.Name, err)
		}
	}
	for _, gone := range []StoredAttachment{attDeletedThread, attOrphan} {
		if _, err := srv2.attachments.Open(localMachine, gone.ID); !errors.Is(err, ErrAttachmentNotFound) {
			t.Fatalf("expected unreferenced attachment %s to be deleted, got %v", gone.Name, err)
		}
	}

	// Symlinked thread JSON file must be ignored by CollectReferencedAttachmentIDs.
	outsideTarget := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outsideTarget, []byte(`{"detail":{"turns":[{"attachments":[{"id":"att-00000000000000ff"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideTarget, filepath.Join(threadsDir, "thr-symlink1.json")); err != nil {
		t.Fatal(err)
	}
	scanned := store.CollectReferencedAttachmentIDs(nil)
	if _, leaked := scanned["att-00000000000000ff"]; leaked {
		t.Fatalf("CollectReferencedAttachmentIDs followed symlinked thread JSON")
	}
}

func TestBuildFSRootSetIncludesAttachmentDir(t *testing.T) {
	homeDir := filepath.Join(t.TempDir(), "home")
	repoDir := filepath.Join(t.TempDir(), "repo")
	customAttDir := filepath.Join(t.TempDir(), "custom-xdg-state", "repose", "workspace-attachments")
	for _, d := range []string{homeDir, repoDir, customAttDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	srv := NewServer(Config{
		RepoRoot:      repoDir,
		HomeDir:       homeDir,
		ThreadsDir:    t.TempDir(),
		AttachmentDir: customAttDir,
		Demo:          false,
	})
	defer srv.Close()

	localMachine := srv.fleet.LocalSlug()
	saved, err := srv.attachments.Save(localMachine, "custom-xdg.png", bytes.NewReader(makeTestPNG(t, 4, 4)))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	roots := srv.buildFSRootSet(nil)
	if !roots.containsLogical(saved.Path) {
		t.Fatalf("expected buildFSRootSet to include attachment dir %q (file %q)", customAttDir, saved.Path)
	}
	resolved, err := srv.resolveFSPath(saved.Path, "", nil, roots, true)
	if err != nil {
		t.Fatalf("resolveFSPath(%q) failed: %v", saved.Path, err)
	}
	if resolved.realPath == "" || !resolved.info.Mode().IsRegular() {
		t.Fatalf("unexpected resolved FS path: %+v", resolved)
	}
}

func TestAttachmentImmutableHeadersETagAndIndexWarmAfterRestart(t *testing.T) {
	attDir := t.TempDir()
	pngBytes := makeTestPNG(t, 12, 8)

	store1 := NewAttachmentStore(attDir)
	saved, err := store1.Save("kanali", "shot.png", bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Fresh store simulates a daemon restart with an empty in-memory index.
	store2 := NewAttachmentStore(attDir)
	idxKey := attachmentIndexKey("kanali", saved.ID)

	store2.mu.RLock()
	_, preIndexed := store2.index[idxKey]
	store2.mu.RUnlock()
	if preIndexed {
		t.Fatalf("expected cold store index to be empty before Open")
	}

	// First ServeAttachment falls back to disk and warms s.index with dimensions.
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/machines/kanali/attachments/"+saved.ID, nil)
	if err := store2.ServeAttachment(rec1, req1, "kanali", saved.ID); err != nil {
		t.Fatalf("ServeAttachment first GET: %v", err)
	}
	if rec1.Code != http.StatusOK {
		t.Fatalf("first GET status = %d, want 200", rec1.Code)
	}
	wantCC := "private, max-age=31536000, immutable"
	if got := rec1.Header().Get("Cache-Control"); got != wantCC {
		t.Fatalf("Cache-Control = %q, want %q", got, wantCC)
	}
	wantETag := `"` + saved.ID + `"`
	if got := rec1.Header().Get("ETag"); got != wantETag {
		t.Fatalf("ETag = %q, want %q", got, wantETag)
	}
	if !bytes.Equal(rec1.Body.Bytes(), pngBytes) {
		t.Fatalf("first GET body length = %d, want %d", rec1.Body.Len(), len(pngBytes))
	}

	store2.mu.RLock()
	warmed, postIndexed := store2.index[idxKey]
	store2.mu.RUnlock()
	if !postIndexed {
		t.Fatalf("expected Open disk fallback to populate s.index[%q]", idxKey)
	}
	if warmed.Width != 12 || warmed.Height != 8 || !warmed.IsImage || warmed.MIME != "image/png" {
		t.Fatalf("unexpected warmed index entry: %+v", warmed)
	}

	// Conditional GET with matching ETag returns 304 Not Modified without body.
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/api/v1/machines/kanali/attachments/"+saved.ID, nil)
	req304.Header.Set("If-None-Match", wantETag)
	if err := store2.ServeAttachment(rec304, req304, "kanali", saved.ID); err != nil {
		t.Fatalf("ServeAttachment conditional GET: %v", err)
	}
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("conditional GET status = %d, want 304", rec304.Code)
	}
	if rec304.Body.Len() != 0 {
		t.Fatalf("conditional 304 returned non-empty body (%d bytes)", rec304.Body.Len())
	}
	if got := rec304.Header().Get("ETag"); got != wantETag {
		t.Fatalf("304 ETag = %q, want %q", got, wantETag)
	}
	if got := rec304.Header().Get("Cache-Control"); got != wantCC {
		t.Fatalf("304 Cache-Control = %q, want %q", got, wantCC)
	}
}
