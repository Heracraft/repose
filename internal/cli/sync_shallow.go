//go:build !desktopd

package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// Tip-first shallow sync and background history unshallow (DECISIONS I-2084).
// When the laptop must upload a repository whose pack is at least
// tipFirstThresholdKiB into a guest with no commits yet, and a shallow pack
// containing HEAD (and up to tipFirstMaxTrackCommits of unpushed commits
// above origin/<branch>) is meaningfully smaller than the full pack, the
// foreground sync sends the shallow pack first so the user lands in their
// machine fast. A detached background process then uploads the remaining
// historical objects (resumably) and removes .git/shallow without touching
// the guest's working tree, index, or HEAD.

var (
	// tipFirstThresholdKiB is the minimum local git pack size (KiB) before
	// tip-first shallow upload is considered. Matches hybridThresholdKiB.
	tipFirstThresholdKiB int64 = 4 * 1024
	// tipFirstMaxRatioNum/Den skips tip-first when the shallow pack is
	// already >= 70% of the full pack size (for example, a single huge
	// commit of binaries where tip-first saves little).
	tipFirstMaxRatioNum int64 = 7
	tipFirstMaxRatioDen int64 = 10
	// tipFirstMaxTrackCommits bounds how many unpushed commits above
	// origin/<branch> are included in the foreground shallow tip so
	// origin/<branch> and `git status` ahead counts work immediately.
	tipFirstMaxTrackCommits = 50
)

type shallowPlan struct {
	info         stageFileInfo
	graft        string
	includeTrack bool
}

// historyUploadReq carries everything the detached background history
// uploader needs to unshallow a guest checkout.
type historyUploadReq struct {
	Target   sshTarget
	RepoDir  string
	Slug     string
	Checkout string
	Head     string
	Branch   string
	Track    string
}

// startHistoryUpload starts the detached background history upload for req.
// Tests replace it to observe or run the upload in-process.
var startHistoryUpload = spawnHistoryUpload

// chooseShallowGraft selects the commit to graft for a shallow first sync.
// When track (origin/<branch>) is an ancestor of head within
// tipFirstMaxTrackCommits AND has parents of its own, grafting at track
// includes origin/<branch> and all unpushed commits in the foreground tip.
// Otherwise it falls back to grafting at head. ok is false if head itself
// is a root commit (no parents to omit).
func chooseShallowGraft(localRepoDir, head, track string) (graft string, includeTrack bool, ok bool) {
	if head == "" {
		return "", false, false
	}
	hasParents := func(c string) bool {
		out, err := gitCmd(localRepoDir, "rev-list", "--parents", "-n", "1", c)
		return err == nil && len(strings.Fields(strings.TrimSpace(out))) >= 2
	}
	if track != "" && track != head && hasParents(track) {
		if _, err := gitCmd(localRepoDir, "merge-base", "--is-ancestor", track, head); err == nil {
			out, err := gitCmd(localRepoDir, "rev-list", "--count", track+".."+head)
			if err == nil {
				n, perr := strconv.Atoi(strings.TrimSpace(out))
				if perr == nil && n <= tipFirstMaxTrackCommits {
					return track, true, true
				}
			}
		}
	}
	if !hasParents(head) {
		return "", false, false
	}
	return head, track == head, true
}

// maybePlanTipFirst builds a shallow tip pack when the local repository
// pack is large enough and the tip is meaningfully smaller than the full
// pack. If grafting at origin/<branch> pulls in too many bytes (for
// example, a large deleted asset in unpushed commits), it retries grafted
// at head alone. On false, the caller builds a normal full bundle.
func maybePlanTipFirst(localRepoDir, slug, checkout, head, track string, superCommits int) (shallowPlan, bool) {
	if superCommits <= 1 {
		return shallowPlan{}, false
	}
	packKiB := gitPackKiB(localRepoDir)
	if packKiB < tipFirstThresholdKiB {
		return shallowPlan{}, false
	}
	graft, includeTrack, ok := chooseShallowGraft(localRepoDir, head, track)
	if !ok {
		return shallowPlan{}, false
	}
	fullBytes := packKiB * 1024
	tryGraft := func(g string, incTrack bool) (shallowPlan, bool) {
		info, err := buildShallowPack(localRepoDir, slug, checkout, head, g)
		if err != nil || info.size <= 0 {
			return shallowPlan{}, false
		}
		if info.size*tipFirstMaxRatioDen >= fullBytes*tipFirstMaxRatioNum {
			removeStagedFile(info)
			return shallowPlan{}, false
		}
		timingf("sync tip-first active: shallow=%dB full~=%dB graft=%s", info.size, fullBytes, g[:min(12, len(g))])
		return shallowPlan{info: info, graft: g, includeTrack: incTrack}, true
	}
	if sp, ok := tryGraft(graft, includeTrack); ok {
		return sp, true
	}
	if graft != head {
		if sp, ok := tryGraft(head, false); ok {
			return sp, true
		}
	}
	timingf("sync tip-first skipped: shallow >= 70%% of full~=%dB", fullBytes)
	return shallowPlan{}, false
}

func buildShallowPack(localRepoDir, slug, checkout, head, graft string) (stageFileInfo, error) {
	scope := "shallow-" + shortStageKey(localRepoDir, slug, checkout)
	key := shortStageKey("shallow", localRepoDir, slug, checkout, head, graft)
	return prepareStagedFile(scope, key, func(tmpPath string) error {
		sf, err := writeTempShallowFile([]string{graft})
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(sf) }()
		return packShallowObjects(localRepoDir, sf, []string{head}, tmpPath)
	})
}

func writeTempShallowFile(commits []string) (string, error) {
	f, err := os.CreateTemp("", "repose-shallow-*")
	if err != nil {
		return "", err
	}
	name := f.Name()
	for _, c := range commits {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if _, err := fmt.Fprintln(f, c); err != nil {
			_ = f.Close()
			_ = os.Remove(name)
			return "", err
		}
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

// packShallowObjects writes a pack containing every object reachable from
// tips under shallowFile into dstPath without mutating localRepoDir.
func packShallowObjects(localRepoDir, shallowFile string, tips []string, dstPath string) error {
	revArgs := append([]string{"-C", localRepoDir, "--shallow-file", shallowFile, "rev-list", "--objects"}, tips...)
	revCmd := exec.Command("git", revArgs...)
	revOut, err := revCmd.StdoutPipe()
	if err != nil {
		return err
	}
	var revErr bytes.Buffer
	revCmd.Stderr = &revErr

	packCmd := exec.Command("git", "-C", localRepoDir, "--shallow-file", shallowFile, "pack-objects", "--stdout", "-q")
	packCmd.Stdin = revOut
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	packCmd.Stdout = dst
	var packErr bytes.Buffer
	packCmd.Stderr = &packErr

	if err := revCmd.Start(); err != nil {
		return err
	}
	if err := packCmd.Start(); err != nil {
		_ = revCmd.Process.Kill()
		_ = revCmd.Wait()
		return err
	}
	pErr := packCmd.Wait()
	rErr := revCmd.Wait()
	if rErr != nil {
		return fmt.Errorf("git rev-list: %v (%s)", rErr, strings.TrimSpace(revErr.String()))
	}
	if pErr != nil {
		return fmt.Errorf("git pack-objects: %v (%s)", pErr, strings.TrimSpace(packErr.String()))
	}
	return dst.Sync()
}

// buildHistoryPack builds (or reuses from the stage cache) a pack of every
// object reachable from wantRefs that is NOT already in the shallow tip
// bounded by guestShallows. Returns hasMissing=false when nothing is missing.
func buildHistoryPack(localRepoDir, slug, checkout string, guestShallows, wantRefs []string) (info stageFileInfo, hasMissing bool, err error) {
	sortedShallows := append([]string(nil), guestShallows...)
	sort.Strings(sortedShallows)
	sortedWants := append([]string(nil), wantRefs...)
	sort.Strings(sortedWants)
	keyParts := append([]string{"history", slug, checkout}, sortedShallows...)
	keyParts = append(keyParts, "--")
	keyParts = append(keyParts, sortedWants...)
	key := shortStageKey(keyParts...)

	var emptyPack bool
	scope := "history-" + shortStageKey(localRepoDir, slug, checkout)
	info, err = prepareStagedFile(scope, key, func(tmpPath string) error {
		sf, err := writeTempShallowFile(sortedShallows)
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(sf) }()

		// Objects the guest is guaranteed to hold: only the shallow graft
		// commits themselves and their trees/blobs under the shallow file.
		// Never include older refs (like a deferred origin/<branch> track)
		// here, because under the shallow file they would walk un-grafted
		// ancestor history the guest does not have yet.
		haveOut, err := gitCmd(localRepoDir, append([]string{"--shallow-file", sf, "rev-list", "--objects"}, sortedShallows...)...)
		if err != nil {
			return err
		}
		have := map[string]struct{}{}
		for _, l := range strings.Split(haveOut, "\n") {
			if oid, _, _ := strings.Cut(l, " "); len(oid) >= 40 {
				have[oid] = struct{}{}
			}
		}

		// Stream all full-history objects, filtering out what is in have,
		// directly into git pack-objects.
		allCmd := exec.Command("git", append([]string{"-C", localRepoDir, "rev-list", "--objects"}, sortedWants...)...)
		allOut, err := allCmd.StdoutPipe()
		if err != nil {
			return err
		}
		var allErr bytes.Buffer
		allCmd.Stderr = &allErr

		packCmd := exec.Command("git", "-C", localRepoDir, "pack-objects", "--stdout", "-q")
		packIn, err := packCmd.StdinPipe()
		if err != nil {
			return err
		}
		dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		defer func() { _ = dst.Close() }()
		packCmd.Stdout = dst
		var packErr bytes.Buffer
		packCmd.Stderr = &packErr

		if err := allCmd.Start(); err != nil {
			return err
		}
		if err := packCmd.Start(); err != nil {
			_ = allCmd.Process.Kill()
			_ = allCmd.Wait()
			return err
		}

		missingCount := 0
		sc := bufio.NewScanner(allOut)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		var writeErr error
		for sc.Scan() {
			line := sc.Text()
			oid, _, _ := strings.Cut(line, " ")
			if len(oid) < 40 {
				continue
			}
			if _, ok := have[oid]; ok {
				continue
			}
			missingCount++
			if _, werr := io.WriteString(packIn, line+"\n"); werr != nil {
				writeErr = werr
				break
			}
		}
		scanErr := sc.Err()
		_ = packIn.Close()
		pErr := packCmd.Wait()
		aErr := allCmd.Wait()
		if writeErr != nil {
			return writeErr
		}
		if scanErr != nil {
			return scanErr
		}
		if aErr != nil {
			return fmt.Errorf("git rev-list: %v (%s)", aErr, strings.TrimSpace(allErr.String()))
		}
		if pErr != nil {
			return fmt.Errorf("git pack-objects: %v (%s)", pErr, strings.TrimSpace(packErr.String()))
		}
		if missingCount == 0 {
			emptyPack = true
		}
		return dst.Sync()
	})
	if err != nil {
		return stageFileInfo{}, false, err
	}
	if emptyPack {
		removeStagedFile(info)
		return stageFileInfo{}, false, nil
	}
	return info, true, nil
}

// uploadMissingHistory uploads the remaining history pack to a shallow
// guest checkout and removes .git/shallow once every parent exists,
// without touching the working tree, index, or HEAD. Safe to run in the
// background while the user or an agent commits on the guest.
func uploadMissingHistory(ctx context.Context, req historyUploadReq) error {
	if req.RepoDir == "" || req.Checkout == "" || req.Head == "" {
		return nil
	}
	stageDir, err := uploadStageDir()
	if err != nil {
		return err
	}
	lockPath := filepath.Join(stageDir, "history-"+shortStageKey(req.Slug, req.Checkout)+".lock")
	unlock, ok, err := tryLockFile(lockPath)
	if err != nil || !ok {
		// Another background uploader is already running for this checkout.
		return err
	}
	defer unlock()

	// Check whether the guest is still shallow.
	shallows, err := readGuestShallow(ctx, req.Target, req.Checkout)
	if err != nil || len(shallows) == 0 {
		return err
	}
	knownShallows, err := commitsKnownLocally(req.RepoDir, shallows)
	if err != nil || len(knownShallows) == 0 {
		return err
	}

	wantRefs := append([]string(nil), knownShallows...)
	if req.Track != "" {
		if kt, err := commitsKnownLocally(req.RepoDir, []string{req.Track}); err == nil && len(kt) == 1 {
			wantRefs = append(wantRefs, req.Track)
		}
	}
	wantRefs = dedupeStrings(wantRefs)

	info, hasMissing, err := buildHistoryPack(req.RepoDir, req.Slug, req.Checkout, knownShallows, wantRefs)
	if err != nil {
		return err
	}

	var readyRel string
	if hasMissing {
		readyRel, err = uploadStagedFile(ctx, req.Target, req.Checkout, guestHistoryUploadDir, info, -1, nil)
		if err != nil {
			return err
		}
	}

	script := unshallowGuestScript(req.Checkout, readyRel, req.Branch, req.Track)
	if _, err := runUploadSSH(ctx, req.Target, script, nil); err != nil {
		return err
	}
	if hasMissing {
		removeStagedFile(info)
	}
	return nil
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func readGuestShallow(ctx context.Context, t sshTarget, checkout string) ([]string, error) {
	script := fmt.Sprintf("set -e\ncd %s\n[ -f .git/shallow ] || { echo '#whole'; exit 0; }\ncat .git/shallow\n", homeShell(checkout))
	out, err := runUploadSSH(ctx, t, script, nil)
	if err != nil {
		return nil, err
	}
	var res []string
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(l)
		if l == "#whole" {
			return nil, nil
		}
		if len(l) >= 40 {
			res = append(res, l)
		}
	}
	return res, nil
}

// unshallowGuestScript indexes the uploaded history pack and removes
// entries from .git/shallow whose parents are now present in the object
// store. Runs under .git/repose-history.lock and never touches the
// working tree, index, or HEAD.
func unshallowGuestScript(checkout, readyRel, branch, track string) string {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "set -e\ncd %s\nexec 8>.git/repose-history.lock\nflock -w 30 8 || true\n", homeShell(checkout))
	if readyRel != "" {
		_, _ = fmt.Fprintf(&b, "repose_hpack=%s\ntrap 'rm -f \"$repose_hpack\"' EXIT\n", shQuote(readyRel))
		b.WriteString("[ -f .git/shallow ] || exit 0\n")
		b.WriteString("if [ -f \"$repose_hpack\" ]; then git index-pack --stdin --fix-thin < \"$repose_hpack\" >/dev/null; fi\n")
	} else {
		b.WriteString("[ -f .git/shallow ] || exit 0\n")
	}
	b.WriteString(`repose_stmp=$(mktemp)
while IFS= read -r repose_c; do
  [ -z "$repose_c" ] && continue
  repose_miss=
  for repose_p in $(git cat-file -p "$repose_c" 2>/dev/null | awk '/^parent /{print $2}'); do
    git cat-file -e "$repose_p" 2>/dev/null || repose_miss=yes
  done
  [ -n "$repose_miss" ] && printf '%s\n' "$repose_c" >> "$repose_stmp"
done < .git/shallow
if [ -s "$repose_stmp" ]; then
  mv "$repose_stmp" .git/shallow
else
  rm -f "$repose_stmp" .git/shallow
fi
`)
	if track != "" && branch != "" {
		ref := shQuote("refs/remotes/origin/" + branch)
		_, _ = fmt.Fprintf(&b, "if git cat-file -e %s 2>/dev/null; then\n", shQuote(track+"^{commit}"))
		_, _ = fmt.Fprintf(&b, "  if ! cur=$(git rev-parse -q --verify %[1]s) || git merge-base --is-ancestor \"$cur\" %[2]s; then git update-ref %[1]s %[2]s; fi\n", ref, shQuote(track))
		_, _ = fmt.Fprintf(&b, "  git branch -q --set-upstream-to=%s %s >/dev/null 2>&1 || true\nfi\n", shQuote("origin/"+branch), shQuote(branch))
	}
	return b.String()
}

func newSyncHistoryCmd() *cobra.Command {
	var sshArgs []string
	var repoDir, slug, checkout, head, branch, track string
	cmd := &cobra.Command{
		Use:    "sync-history",
		Short:  "Upload remaining git history to a shallow machine checkout in the background",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(sshArgs) == 0 || repoDir == "" || checkout == "" || head == "" {
				return errors.New("sync-history requires --ssh-arg, --repo, --checkout and --head")
			}
			// Best-effort background job: never print noise if the machine
			// stopped or the network went away.
			_ = uploadMissingHistory(cmd.Context(), historyUploadReq{
				Target:   sshTarget{Args: sshArgs},
				RepoDir:  repoDir,
				Slug:     slug,
				Checkout: checkout,
				Head:     head,
				Branch:   branch,
				Track:    track,
			})
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&sshArgs, "ssh-arg", nil, "SSH target argument")
	cmd.Flags().StringVar(&repoDir, "repo", "", "Local repository root")
	cmd.Flags().StringVar(&slug, "slug", "", "Project slug")
	cmd.Flags().StringVar(&checkout, "checkout", "", "Machine checkout path")
	cmd.Flags().StringVar(&head, "head", "", "Local HEAD commit")
	cmd.Flags().StringVar(&branch, "branch", "", "Local branch name")
	cmd.Flags().StringVar(&track, "track", "", "Local origin/<branch> commit")
	return cmd
}
