//go:build !desktopd

package cli

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxSyncFileBytes = 100 << 20 // 100 MB, 07-cli.md §5.5d "skip files over 100 MB with a warning"

// SyncOptions configures the sync step of `repose run` (07-cli.md §5.5).
type SyncOptions struct {
	StashRemote   bool
	DiscardRemote bool
	Exclude       []string
	// NoRemote is a project created with --name in a directory that has no
	// git remote: there are no remote-tracking refs to carry and no
	// origin to point at. The commits travel the same way as for every
	// other project (I-150).
	NoRemote bool
	// RemoteURL is the project's normalised remote ("github.com/a/b"); the
	// guest gets an `origin` pointing at it when it has none, the way
	// guestd's SetupProject names it (I-107), so an agent can push.
	RemoteURL string
	// BeforeApply runs between the probe and the apply with the guest's
	// carry markers: `run` sends the tool logins and the carry there, so
	// the checkout lands in a guest whose git already knows the user
	// (I-150) and the carry skips what the guest already has (I-195..
	// I-197) without a round trip of its own.
	BeforeApply func(markers map[string]string) error
	// Carry, when set, is called after BeforeApply with the same markers
	// and returns the tool logins and the carry, built and not sent: the
	// apply's ssh runs them first, so `run` spends one round trip on the
	// sync's writes, not two (DECISIONS I-224). A first sync that clones
	// in the guest (I-203) sends them on their own before the clone,
	// which needs gh's login in place. Their outcome is in the summary.
	Carry func(markers map[string]string) (*credCarry, error)
	// Probe, when set, returns the probe's reply in place of running it:
	// `run` started it before the api answered (I-223). When it failed,
	// the probe runs again here.
	Probe func() ([]byte, error)
	// Env is the laptop's gitignored .env files (I-197), written after the
	// checkout in the apply's own ssh, unless the guest's marker says it
	// has exactly these.
	Env []envFile
	// FirstOnly is `repose run`'s sync (DECISIONS I-367): the checkout is
	// synced only into a guest that has no commit yet. A guest with one
	// is left alone, whatever the laptop has, and only the logins and
	// the carry go; the summary says whether the laptop had work to
	// send, for the line that names `repose sync`.
	FirstOnly bool
	// EnvLater, when set, is called after the probe for the .env files in
	// place of Env: `run` lists them (a walk of every ignored file) while
	// the probe's ssh is in flight rather than before it.
	EnvLater func() []envFile
	// EnvOff: config.toml leaves the .env files on the laptop (DECISIONS
	// I-422). None is written, and a guest copy an earlier carry wrote is
	// removed while it is byte for byte the laptop's file.
	EnvOff bool
	// Choose, when set, is asked on the overlap refusal and returns the
	// key the user pressed at the menu (DECISIONS I-1100). nil is every
	// run that has nobody to ask: no terminal, --json, a flag that
	// already decided, or `repose run`'s first-only sync.
	Choose func(*dirtyTreeError) (overlapChoice, error)
	// KeepLaptop and KeepMachine are the overlapping paths the user chose
	// at the menu, as the refusal listed them. The apply stashes the
	// machine's copy of exactly these, under its own name, and for
	// KeepMachine puts it back once the sync has written everything. The
	// guard still refuses an overlap that is in neither list, so nothing
	// the user did not see is stashed (DECISIONS I-1100).
	KeepLaptop  []string
	KeepMachine []string
	// Progress, when set, receives phase relabels (Copying logins -> Syncing
	// when checkout data travels) and upload byte progress (DECISIONS I-2084).
	Progress *progress
}

// reusable makes the callbacks `run` builds safe to call a second time,
// which the overlap menu does when the user picks a key and the sync
// runs again (DECISIONS I-1100). Each of them reads a channel the
// laptop's work was sent down once (the .env walk, the git and Claude
// carry), so a second call would wait forever. The answer is the same
// either way: the first attempt refused before the carry ran, so the
// second has to send exactly what the first built. The markers of a
// later call are the probe's again, which is cached with it.
func (o SyncOptions) reusable() SyncOptions {
	if f := o.Probe; f != nil {
		var once sync.Once
		var b []byte
		var err error
		o.Probe = func() ([]byte, error) {
			once.Do(func() { b, err = f() })
			return b, err
		}
	}
	if f := o.EnvLater; f != nil {
		var once sync.Once
		var envs []envFile
		o.EnvLater = func() []envFile {
			once.Do(func() { envs = f() })
			return envs
		}
	}
	if f := o.BeforeApply; f != nil {
		var once sync.Once
		var err error
		o.BeforeApply = func(m map[string]string) error {
			once.Do(func() { err = f(m) })
			return err
		}
	}
	if f := o.Carry; f != nil {
		var once sync.Once
		var c *credCarry
		var err error
		o.Carry = func(m map[string]string) (*credCarry, error) {
			once.Do(func() { c, err = f(m) })
			return c, err
		}
	}
	return o
}

// pick is the overlapping paths this apply may stash for the user's
// choice, and whether the machine's copy goes back afterwards.
func (o SyncOptions) pick() (paths []string, keepMachine bool) {
	if len(o.KeepMachine) > 0 {
		return o.KeepMachine, true
	}
	return o.KeepLaptop, false
}

func (o SyncOptions) envFiles() []envFile {
	if o.EnvLater != nil {
		return o.EnvLater()
	}
	return o.Env
}

// SyncSummary is what step 5e prints.
type SyncSummary struct {
	Modified  int
	Untracked int
	Commits   int // commits the laptop sent that the machine did not have
	Detached  bool
	// Merged: the guest's branch had commits the laptop does not, and the
	// laptop's commit was merged into it (I-574).
	Merged bool
	// GuestKept counts the guest's own changes (files dirty or untracked
	// there) that the sync left in place: none of them is a path the sync
	// writes (I-573).
	GuestKept int
	// StashedLastSync: the guest still held the previous sync's changes
	// and nothing else, and they were stashed ("repose run: last sync")
	// before this sync's were laid down (I-210).
	StashedLastSync bool
	// StashedFiles and StashRef: --stash-machine or --discard-machine moved
	// the machine's changes to that many files to its git stash, as the
	// stash commit StashRef (DECISIONS I-618).
	StashedFiles int
	StashRef     string
	// StashedCopy and CopyStashRef: the overlap menu's `l` moved the
	// machine's copy of that many of the overlapping files to its git
	// stash, as the stash commit CopyStashRef (DECISIONS I-1100).
	StashedCopy  int
	CopyStashRef string
	// KeptCopy: the menu's `m` kept the machine's copy of that many
	// overlapping files and synced the rest (DECISIONS I-1100).
	KeptCopy   int
	Branch     string
	Head       string
	SkippedBig []string
	// SkippedDirs are dependency and cache directories left behind
	// (defaultSkipDirs); SkippedCap counts files past maxUntrackedBytes.
	SkippedDirs []string
	SkippedCap  int
	// EnvFiles counts the .env files written; EnvKept names the ones the
	// guest kept because its copy was newer (I-197).
	EnvFiles int
	EnvKept  []string
	// EnvRemoved counts the copies removed under EnvOff; EnvLeft names
	// the ones left because they differ from the laptop's.
	EnvRemoved int
	EnvLeft    []string
	// ClonedFrom is the host the guest cloned from on a first sync
	// (I-203); CloneFailed is why it could not, when it tried.
	ClonedFrom  string
	CloneFailed string
	// SubCloneFailed is "<path>\t<why>" for each submodule the guest
	// tried to fetch from GitHub and could not (I-712).
	SubCloneFailed []string
	// Took is how long the sync took, probe to apply; the summary line
	// ends with it (I-715).
	Took time.Duration
	// Unchanged: the guest already had exactly this sync's result, and
	// only the carry (if anything) was sent (I-224).
	Unchanged bool
	// GuestAhead: the guest changed since the last sync (GuestFiles
	// uncommitted files, or commits when 0) and the laptop had nothing new
	// to send, so the checkout was left alone and only the carry went
	// (I-248).
	GuestAhead bool
	GuestFiles int
	// GuestCommits: with GuestAhead, the guest's HEAD is not the commit
	// and branch the last sync left (commits, or another branch).
	GuestCommits bool
	// GuestCommitCount is how many commits the guest's HEAD has that the
	// laptop lacks, -1 when the probe could not count them; GuestBranch
	// is the guest's branch, "" when detached (DECISIONS I-618).
	GuestCommitCount int
	GuestBranch      string
	// Copied and Carried are the outcome of SyncOptions.Carry: the logins
	// copied, as syncCredentialsAndCarry returns them.
	Copied  []string
	Carried *carryOutcome
	// SubFailed are "<path>\t<git's last line>" for shallow submodules the
	// guest could not fetch itself; SubNotSent are shallow submodules whose
	// changes on the laptop did not travel (I-263).
	SubFailed  []string
	SubNotSent []string
	// Skipped: FirstOnly found a checkout already there and left it
	// alone (I-367). LaptopAhead: the laptop has work that checkout
	// never took (Modified, Untracked and Commits count it).
	Skipped     bool
	LaptopAhead bool
	// Checkout is the checkout's directory under the guest's home;
	// Created says this sync made it, the machine's first (I-368).
	Checkout string
	Created  bool
	// KeptBranch names the branch the sync made for commits the
	// machine's detached HEAD had on no branch, before it moved HEAD.
	KeptBranch string
	// KeptMachine lists the paths where the sync kept the machine's
	// committed version over a laptop copy unchanged since the last sync.
	KeptMachine []string
	// ShallowGraft is the commit grafted in .git/shallow when a tip-first
	// shallow upload landed; ShallowTrack is origin/<branch> when it was
	// deferred to the background history upload; PendingShallow lists
	// shallow grafts already on the guest that still need background
	// history (DECISIONS I-2084).
	ShallowGraft   string
	ShallowTrack   string
	PendingShallow []string
}

// skipCheckout is syncGuest for a run whose guest already has a
// checkout (FirstOnly, I-367): the checkout is not touched, the logins
// and the carry go in one ssh (none when nothing changed), and the
// summary records whether the laptop has work the guest never took.
func skipCheckout(ctx context.Context, t sshTarget, localRepoDir string, opts SyncOptions, probe guestProbe, wantRefs []string, nothingNew bool, branch, head string, modified, untracked int) (*SyncSummary, error) {
	s := &SyncSummary{Branch: branch, Head: head, Skipped: true, Checkout: probe.checkout}
	if !nothingNew {
		n, err := countCommitsToSend(localRepoDir, wantRefs, probe.tips)
		if err != nil {
			return nil, err
		}
		s.Commits, s.Modified, s.Untracked = n, modified, untracked
		// A key that differs with nothing to count is a laptop whose
		// state matches the guest's by other means (the guest pulled the
		// same commits): nothing to send, so nothing to say.
		s.LaptopAhead = n > 0 || modified > 0 || untracked > 0
	}
	if opts.BeforeApply != nil {
		if err := opts.BeforeApply(probe.markers); err != nil {
			return nil, err
		}
	}
	if opts.Carry == nil {
		return s, nil
	}
	carry, err := opts.Carry(probe.markers)
	if err != nil {
		return nil, err
	}
	if opts.EnvOff && (probe.markers["env"] != "" || probe.envCarried) {
		// The checkout is left alone, but .env copies an earlier carry
		// wrote are removed now, not at the next `repose sync` (I-422).
		if err := carry.p.file("env/rm", envRemoveList(opts.envFiles())); err != nil {
			return nil, err
		}
		carry.p.line("(cd " + homeShell(probe.checkout) + "\n" + envRemoveScript + ")")
	}
	if carry.p.empty() {
		s.Copied, s.Carried = carry.copied, &carryOutcome{}
		return s, nil
	}
	out, err := carry.p.run(ctx, t)
	if err != nil {
		return nil, stepFailed("copy your tool logins to the machine", err, "")
	}
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(l)
		if rest, ok := strings.CutPrefix(l, "#envremoved "); ok {
			_, _ = fmt.Sscanf(rest, "%d", &s.EnvRemoved)
		}
		if rest, ok := strings.CutPrefix(l, "#envleft "); ok {
			s.EnvLeft = append(s.EnvLeft, rest)
		}
	}
	s.Copied, s.Carried = carry.finish(string(out))
	return s, nil
}

// freshShellScript, on the sync that made the checkout, moves the tmux
// session's `shell` window into it: the session started in the home
// directory, since the machine had no checkout then (I-368). Only a shell
// sitting idle in the home directory is replaced; anything else is left
// as it is. "" on every other sync.
//
// On a machine that runs herdr it runs repose-herdr-workspace instead,
// which gives herdr a workspace in the new checkout (guest-conventions.md
// "herdr", Workspace), then gives that workspace the label `checkout`
// when a base before I-597 named it after the folder, and closes the
// `home` workspace when it is one idle shell (I-596): the server made it
// at the first boot, before this sync made the checkout. A base without
// the command skips the step; it runs in a subshell, since its variables
// are the scripts' usual names. The unit counts as running while it is
// activating too: the server's own workspace step may still be waiting
// for herdr then.
func freshShellScript(slug string, probe guestProbe) string {
	if !probe.created {
		return ""
	}
	w := shQuote("=" + slug + ":shell")
	return fmt.Sprintf(`repose_p=$(tmux display-message -p -t %[1]s '#{pane_current_path} #{pane_current_command}' 2>/dev/null || true)
case "$repose_p" in "$HOME bash"|"$HOME -bash"|"$HOME sh") tmux respawn-pane -k -t %[1]s -c %[2]s 2>/dev/null || true ;; esac
`, w, homeShell(probe.checkout)) + `if command -v repose-herdr-workspace >/dev/null 2>&1 && ` + herdrUpScript + `; then (
repose-herdr-workspace >/dev/null 2>&1 || true
` + herdrMainVar(slug) + herdrRenameShell + herdrTidyShell + `) || true; fi
`
}

// dirtyTreeError is 07-cli.md §6's exit 6: the guest changed files that
// this sync would write (I-573), named here. Guest changes at other paths
// never refuse; they are kept. subs are the overlapping paths that are
// checked-out submodules, which the menu's `m` cannot put back (I-1100).
type dirtyTreeError struct {
	files []string
	subs  []string
}

// dirtyListMax is how many of the overlapping files the refusal names;
// the rest are counted.
const dirtyListMax = 8

// list is the refusal's first part: the sentence and the names. The
// flag line follows it off a terminal; the menu follows it on one
// (I-1100).
func (e *dirtyTreeError) list() string {
	var b strings.Builder
	files := "1 file"
	if len(e.files) != 1 {
		files = fmt.Sprintf("%d files", len(e.files))
	}
	_, _ = fmt.Fprintf(&b, "Not synced: the machine changed %s that your laptop changed too:\n", files)
	for i, f := range e.files {
		if i == dirtyListMax && len(e.files) > dirtyListMax+1 {
			_, _ = fmt.Fprintf(&b, "  and %d more\n", len(e.files)-dirtyListMax)
			break
		}
		_, _ = fmt.Fprintf(&b, "  %s\n", f)
	}
	return b.String()
}

// hasSubmodule reports whether one of the overlapping paths is a
// checked-out submodule on the machine.
func (e *dirtyTreeError) hasSubmodule() bool { return len(e.subs) > 0 }

func (e *dirtyTreeError) Error() string {
	return e.list() + "`repose sync --stash-machine` moves the machine's changes to its git stash first."
}

// guestProbe is what the first round trip learns about the guest's
// checkout.
type guestProbe struct {
	dirty []string
	// syncedOnly is a dirty tree that is exactly what the last sync left
	// (I-210): the laptop's own diff and untracked files, no agent work.
	syncedOnly bool
	// guestFiles counts the guest's changed files (every untracked file,
	// not its directory) that are not the last sync's own by the per-path
	// record; hasGuestFiles when the probe reported it, which it does for
	// a dirty tree that is not syncedOnly (I-573).
	guestFiles    int
	hasGuestFiles bool
	// envNewer are carried .env files the guest edited since the last
	// carry while the laptop's did not change (I-215).
	envNewer []string
	// envCarried: an earlier carry wrote .env files here (its marker, or
	// #envmissing for a set the probe no longer trusts).
	envCarried bool
	tips       []string // every commit a ref (or HEAD) on the machine points at
	hasOrigin  bool
	// subTips are the commits every ref (or HEAD) of each checked-out
	// submodule in the guest points at, by path (I-263).
	subTips map[string][]string
	markers map[string]string // the carry's markers (carry.go)
	// head is the guest's HEAD commit, headRef its .git/HEAD line
	// ("ref: refs/heads/main", or a commit when detached), and syncKey
	// the key the last sync that completed recorded (I-224).
	head, headRef, syncKey string
	// syncHas: the guest still has every commit the last completed sync
	// recorded under its key (the laptop's HEAD and origin/<branch> of
	// that sync, and each bundled submodule's HEAD in that submodule), so
	// a laptop with the same key has none to send, even when no guest ref
	// points at a commit the laptop knows (I-284).
	syncHas bool
	// ahead counts the commits on the guest's HEAD that neither the
	// laptop's HEAD nor its origin/<branch> had at the last completed
	// sync; hasAhead when the probe could count them (DECISIONS I-618).
	ahead    int
	hasAhead bool
	// checkout is the checkout's directory under the home (I-368), and
	// created says this probe made it: the machine's first sync.
	checkout string
	created  bool
	// uploads maps "<sha>.part" or "<sha>.ready" in .git/repose-upload to
	// its byte size on the guest, for zero-round-trip resume (I-2084).
	uploads map[string]int64
	// shallow lists commit hashes currently in .git/shallow on the guest
	// (I-2084).
	shallow []string
}

// syncedFP holds the shell functions every dirtiness judgement of the
// sync goes through (I-210).
//
// repose_git is git with the settings a carried laptop config could turn
// against the sync forced back: status.showUntrackedFiles=no would hide
// the untracked files the sync wrote, and submodule.recurse=true would
// make a stash or reset reach into a submodule, and a repository using
// Git LFS in a guest without git-lfs would fail every add and stash
// (filter.lfs.required=false stores the file as it is instead: the
// fingerprint only has to be stable). GIT_LFS_SKIP_SMUDGE=1 keeps the
// guest's git-lfs (I-525) from downloading objects, or waiting on LFS
// credentials, in a sync's checkout: LFS files stay pointer files until
// `git lfs pull`. repose_dirty is the dirty list, submodules included.
//
// repose_fp fingerprints the checkout as it stands: HEAD and the tree
// `git add -A` would record (index, working tree and every untracked file
// that is not ignored), built in a copy of the index so the real one is
// untouched and only changed files are hashed (cp -p keeps the index's
// mtime, which git's racy-clean check compares against), and with a throwaway
// object directory (the real one as its alternate) so a probe leaves no
// objects behind. A submodule is only its commit in that tree, so an edit
// inside one would not change it: each checked-out submodule (nested ones
// too, repose_sublist) adds its own HEAD and tree, so any change inside
// one changes the fingerprint (I-263; before it, any submodule change
// made it "failed"). The apply stores it after laying down the laptop's
// diff and untracked files; the next probe compares, so the tree the sync
// itself made dirty is not taken for an agent's work.
const syncedFP = `export GIT_LFS_SKIP_SMUDGE=1
repose_c="-c status.showUntrackedFiles=normal -c submodule.recurse=false -c filter.lfs.required=false"
repose_git() { git $repose_c "$@"; }
repose_dirty() { repose_git status --porcelain --ignore-submodules=none; }
repose_tab=$(printf '\t')
repose_sublist() {
  [ -f "${1:-.}/.gitmodules" ] || return 0
  git -C "${1:-.}" -c core.quotePath=false ls-files -s 2>/dev/null | while IFS= read -r l; do
    case $l in 160000\ *) ;; *) continue ;; esac
    p=${l#*"$repose_tab"}
    p=${1:+$1/}$p
    [ -e "$p/.git" ] || continue
    printf '%s\n' "$p"
    repose_sublist "$p"
  done
}
repose_fp() {
  r=$(repose_fp1)
  s=$(repose_sublist | while IFS= read -r p; do printf ' %s=%s' "$p" "$(cd "$p" && repose_fp1)"; done)
  case "$r$s" in *failed*) echo failed ;; *) printf '%s%s\n' "$r" "$s" ;; esac
}
repose_fp1() {
  i=$(mktemp)
  o=$(mktemp -d)
  x=$(git rev-parse --git-path index)
  a=$(cd "$(git rev-parse --git-path objects)" && pwd)
  if [ -f "$x" ]; then cp -p "$x" "$i"; else rm -f "$i"; fi
  # Plain git with the options, not repose_git: a shell need not export
  # assignments that precede a function call.
  if GIT_INDEX_FILE=$i GIT_OBJECT_DIRECTORY=$o GIT_ALTERNATE_OBJECT_DIRECTORIES=$a git $repose_c add -A >/dev/null 2>&1 &&
     tr=$(GIT_INDEX_FILE=$i GIT_OBJECT_DIRECTORY=$o GIT_ALTERNATE_OBJECT_DIRECTORIES=$a git $repose_c write-tree 2>/dev/null); then
    printf '%s %s\n' "$(git rev-parse -q --verify HEAD || echo none)" "$tr"
  else
    echo failed
  fi
  rm -rf "$i" "$o"
}
repose_synced=$(git rev-parse --git-path repose-synced)
`

// probeScript creates the checkout if it is missing (an empty guest, or
// one whose SetupProject has not run), then reports the dirty list,
// whether that dirt is only what the last sync wrote (I-210), the
// commits the guest has refs to, and whether it has an origin. One ssh.
// probeScript is the sync's first ssh. It finds the checkout (checkoutVar)
// and, on a machine with none, makes it at ~/<want> (I-368) and says so.
func probeScript(slug, want, extra string) string {
	return fmt.Sprintf(`set -e
%s%s%scd "$repose_co"
[ -d .git ] || git init -q
%s%s%s
%s
st=$(repose_dirty)
echo '#status'
[ -z "$st" ] || printf '%%s\n' "$st"
echo '#synced'
if [ -n "$st" ] && [ -s "$repose_synced" ] && [ "$(repose_fp)" = "$(cat "$repose_synced")" ]; then echo yes
elif [ -n "$st" ]; then printf '#guestfiles %%s\n' "$(repose_guestcount)"; fi
echo '#tips'
git for-each-ref --format='%%(objectname)'
repose_sublist | while IFS= read -r p; do printf '#sub %%s\n' "$p"; git -C "$p" for-each-ref --format='%%(objectname)'; git -C "$p" rev-parse -q --verify HEAD || true; done
echo '#head'
git rev-parse -q --verify HEAD || true
[ -f .git/HEAD ] && IFS= read -r repose_h < .git/HEAD && printf '#headref %%s\n' "$repose_h"
[ -f "$repose_synced-key" ] && IFS= read -r repose_k < "$repose_synced-key" && printf '#synckey %%s\n' "$repose_k"
[ -f "$repose_synced-key" ] && git rev-parse -q --verify HEAD >/dev/null && printf '#ahead %%s\n' "$(tail -n +2 "$repose_synced-key" | while IFS=' ' read -r c p; do [ -n "$p" ] || printf '^%%s\n' "$c"; done | git rev-list --count --stdin HEAD 2>/dev/null || true)"
{ [ -f "$repose_synced-key" ] && git rev-parse -q --verify HEAD >/dev/null && tail -n +2 "$repose_synced-key" | while IFS=' ' read -r c p; do if [ -z "$p" ] && git merge-base --is-ancestor "$c" HEAD 2>/dev/null; then printf '#has %%s\n' "$c"; fi; done; } || true
[ -f "$repose_synced-key" ] && tail -n +2 "$repose_synced-key" | { repose_n=0; while IFS=' ' read -r c p; do repose_n=1; if [ -n "$p" ]; then git -C "$p" cat-file -e "$c^{commit}" 2>/dev/null || exit 1; else git cat-file -e "$c^{commit}" 2>/dev/null || exit 1; fi; done; [ "$repose_n" = 1 ]; } && echo '#synchas'
echo '#origin'
git remote get-url origin >/dev/null 2>&1 && echo yes || true
for repose_ud in `+guestPackUploadDir+` `+guestUntrackedUploadDir+`; do
  if [ -d "$repose_ud" ]; then
    for repose_uf in "$repose_ud"/*.part "$repose_ud"/*.ready; do
      [ -f "$repose_uf" ] || continue
      printf '#upload %%s %%s\n' "${repose_uf##*/}" "$(wc -c < "$repose_uf" | tr -d ' ')"
    done
  fi
done
if [ -f .git/shallow ]; then
  while IFS= read -r repose_sh; do
    [ -z "$repose_sh" ] || printf '#shallow %%s\n' "$repose_sh"
  done < .git/shallow
fi
%s%s`, checkoutVar(slug, extra), checkoutCreate(slug, want, extra), checkoutReport, prefetchProbeScript, syncedFP, syncGuardFns, envPathsCheck, credsMissingScript(), markerScript())
}

// credsMissingScript prints `#credsmissing` when a login file the last
// copy wrote is gone from the guest, so the logins go again.
func credsMissingScript() string {
	return fmt.Sprintf("if [ -f %s ]; then while IFS= read -r p; do [ -e \"$p\" ] || { echo '#credsmissing'; break; }; done < %s; fi\n", credsPathsFile, credsPathsFile)
}

func parseProbe(out string) guestProbe {
	p := guestProbe{markers: parseMarkers(out)}
	section, sub := "", ""
	seen := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "#marker ") {
			continue
		}
		if l == "#created" {
			p.created = true
			continue
		}
		if l == "#checkout" || strings.HasPrefix(l, "#checkout ") {
			p.checkout = strings.TrimSpace(strings.TrimPrefix(l, "#checkout"))
			continue
		}
		if rest, ok := strings.CutPrefix(l, "#envnewer "); ok {
			p.envNewer = append(p.envNewer, rest)
			continue
		}
		if rest, ok := strings.CutPrefix(l, "#headref "); ok {
			p.headRef = strings.TrimSpace(rest)
			continue
		}
		if rest, ok := strings.CutPrefix(l, "#synckey "); ok {
			p.syncKey = strings.TrimSpace(rest)
			continue
		}
		if rest, ok := strings.CutPrefix(l, "#guestfiles "); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil {
				p.guestFiles, p.hasGuestFiles = n, true
			}
			continue
		}
		if rest, ok := strings.CutPrefix(l, "#ahead "); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil {
				p.ahead, p.hasAhead = n, true
			}
			continue
		}
		if l == "#synchas" {
			p.syncHas = true
			continue
		}
		if rest, ok := strings.CutPrefix(l, "#has "); ok {
			// A commit an earlier sync delivered that the guest's HEAD
			// still contains: the guest has it and its history whatever
			// its refs point at, so the laptop neither counts nor sends
			// it again (ENG-397).
			if c := strings.TrimSpace(rest); c != "" && !seen[c] {
				seen[c] = true
				p.tips = append(p.tips, c)
			}
			continue
		}
		if rest, ok := strings.CutPrefix(l, "#sub "); ok {
			section, sub = "#sub", rest
			if p.subTips == nil {
				p.subTips = map[string][]string{}
			}
			continue
		}
		if rest, ok := strings.CutPrefix(l, "#upload "); ok {
			if name, szStr, ok := strings.Cut(strings.TrimSpace(rest), " "); ok {
				if sz, err := strconv.ParseInt(strings.TrimSpace(szStr), 10, 64); err == nil && sz >= 0 {
					if p.uploads == nil {
						p.uploads = map[string]int64{}
					}
					p.uploads[name] = sz
				}
			}
			continue
		}
		if rest, ok := strings.CutPrefix(l, "#shallow "); ok {
			if c := strings.TrimSpace(rest); len(c) >= 40 {
				p.shallow = append(p.shallow, c)
			}
			continue
		}
		if l == "#credsmissing" {
			delete(p.markers, credsMarker) // a login file is gone: send them again
			continue
		}
		if l == "#envmissing" {
			delete(p.markers, "env") // a written file is gone: send the set again
			p.envCarried = true
			continue
		}
		switch l {
		case "#status", "#synced", "#tips", "#head", "#origin":
			section = l
			continue
		}
		if strings.TrimSpace(l) == "" {
			continue
		}
		switch section {
		case "#status":
			p.dirty = append(p.dirty, l)
		case "#synced":
			p.syncedOnly = strings.TrimSpace(l) == "yes"
		case "#tips", "#head":
			t := strings.TrimSpace(l)
			if section == "#head" {
				p.head = t
			}
			if !seen[t] {
				seen[t] = true
				p.tips = append(p.tips, t)
			}
		case "#origin":
			p.hasOrigin = strings.TrimSpace(l) == "yes"
		case "#sub":
			p.subTips[sub] = append(p.subTips[sub], strings.TrimSpace(l))
		}
	}
	return p
}

// syncRoot is the directory a run syncs from cwd: the repository's root,
// or cwd itself outside one (which syncPrecheck then refuses).
func syncRoot(cwd string) string {
	if root := gitRepoRoot(cwd); root != "" {
		return root
	}
	return cwd
}

// syncPrecheck is every refusal the sync makes of the laptop's checkout
// alone: not a git repository, no commit yet, a shallow clone. run and
// sync call it before they create or start anything (DECISIONS I-353),
// so the refusal no longer comes after a machine has booted for nothing;
// syncGuest calls it again for its other callers.
//
// offerNoSync is a `repose run`, which has --no-sync; `repose sync` has
// not, so its refusals do not name it (DECISIONS I-628).
func syncPrecheck(localRepoDir string, offerNoSync bool) error {
	or := ""
	if offerNoSync {
		or = ", or pass --no-sync"
	}
	if gitRepoRoot(localRepoDir) == "" {
		return exitf(ExitUsage, "repose syncs your work through git, and %s is not a git checkout. Run `git init && git add -A && git commit -m init` there first%s.", localRepoDir, or)
	}
	if _, err := gitHeadCommit(localRepoDir); err != nil {
		return errNoCommits(offerNoSync)
	}
	if shallow, _ := gitCmd(localRepoDir, "rev-parse", "--is-shallow-repository"); shallow == "true" {
		return exitf(ExitUsage, "Your checkout is a shallow clone, so repose cannot send its history to the machine. Run `git fetch --unshallow` and try again%s.", or)
	}
	return nil
}

func errNoCommits(offerNoSync bool) error {
	or := ""
	if offerNoSync {
		or = ", or pass --no-sync"
	}
	return exitf(ExitUsage, "Your checkout has no commits yet, so there is nothing to sync. Commit once (`git add -A && git commit -m init`) and run again%s.", or)
}

// syncGuest runs the whole sync step against localRepoDir's git state
// (I-150): the laptop sends the commits itself, as a git bundle of what
// the guest lacks, so the guest never needs credentials for origin. Two
// ssh round trips: a probe, then one payload (bundle, diff, untracked
// tar) and one script that applies it.
func syncGuest(ctx context.Context, t sshTarget, localRepoDir, slug string, opts SyncOptions) (*SyncSummary, error) {
	if opts.Choose != nil {
		opts = opts.reusable()
	}
	var took time.Duration
	for {
		started := time.Now()
		s, err := syncGuestSteps(ctx, t, localRepoDir, slug, opts)
		took += time.Since(started)
		if s != nil {
			s.Took = took
		}
		next, stop, stopErr := overlapAnswer(opts, err)
		if stop {
			if stopErr != nil {
				return nil, stopErr
			}
			return s, err
		}
		opts = next
	}
}

// overlapAnswer puts the menu under an overlap refusal and turns the key
// into the options for one more try (DECISIONS I-1100). stop says the
// sync is over, with stopErr in place of err when the menu itself ended
// it: nothing to ask about, nobody to ask, or Enter, which exits 6 and
// prints nothing more, the refusal and the menu being on the screen
// already. A key that chooses runs the whole sync again, guard included:
// if the agent changed another overlapping file meanwhile, the guard
// refuses again with the longer list and the menu comes back, so no file
// the user did not see is stashed.
func overlapAnswer(opts SyncOptions, err error) (next SyncOptions, stop bool, stopErr error) {
	var d *dirtyTreeError
	if opts.Choose == nil || err == nil || !errors.As(err, &d) {
		return opts, true, nil
	}
	ch, cerr := opts.Choose(d)
	switch {
	case errors.Is(cerr, errNoOverlapMenu):
		// No raw terminal after all: the refusal stands, flag line and
		// all.
		return opts, true, nil
	case cerr != nil:
		return opts, true, cerr
	}
	opts.KeepLaptop, opts.KeepMachine = nil, nil
	switch ch {
	case overlapLaptop:
		opts.KeepLaptop = d.files
	case overlapMachine:
		if d.hasSubmodule() {
			// The menu does not offer `m` here; a Choose that returns it
			// anyway stops rather than restoring a submodule from a
			// stash, which cannot be done without a commit of its own.
			return opts, true, silent(ExitDirtyRemoteTree)
		}
		opts.KeepMachine = d.files
	case overlapStash:
		opts.StashRemote, opts.Choose = true, nil
	default:
		return opts, true, silent(ExitDirtyRemoteTree)
	}
	return opts, false, nil
}

func syncGuestSteps(ctx context.Context, t sshTarget, localRepoDir, slug string, opts SyncOptions) (*SyncSummary, error) {
	if err := syncPrecheck(localRepoDir, false); err != nil {
		return nil, err
	}
	head, err := gitHeadCommit(localRepoDir)
	if err != nil {
		return nil, errNoCommits(false)
	}
	branch, err := gitCurrentBranch(localRepoDir)
	if err != nil {
		return nil, stepFailed("read the current branch", err, "")
	}
	timingf("sync local checks done")

	var out []byte
	if opts.Probe != nil {
		out, err = opts.Probe()
	}
	if opts.Probe == nil || err != nil {
		out, err = runSSH(ctx, t, probeScript(slug, checkoutName(localRepoDir), t.Checkout), nil)
	}
	if err != nil {
		if nc := noCheckoutError(err); nc != nil {
			return nil, nc
		}
		return nil, stepFailed("read the machine's checkout", err, "")
	}
	probe := parseProbe(string(out))
	// Before anything is written: a machine whose checkout holds another
	// repository is not synced into (I-631).
	if err := refuseUnrelated(ctx, t, localRepoDir, slug, probe, opts.FirstOnly); err != nil {
		return nil, err
	}

	// What the laptop would send, and its key, before anything is sent:
	// all of it is local, and whether the laptop has anything new since
	// the sync the guest last took decides what a dirty guest tree means
	// (I-248).
	// What the guest should end up with: HEAD's commit, and, for a
	// project with a remote, the laptop's view of origin/<branch> so the
	// agent's `git status` and `git push` know where origin stands.
	track := ""
	if branch != "" && !opts.NoRemote {
		if sha, err := gitCmd(localRepoDir, "rev-parse", "-q", "--verify", "refs/remotes/origin/"+branch); err == nil {
			track = sha
		}
	}
	wantRefs := []string{"HEAD"}
	if track != "" {
		wantRefs = append(wantRefs, "refs/remotes/origin/"+branch)
	}
	localDirty, err := gitTrackedDirty(localRepoDir)
	if err != nil {
		return nil, stepFailed("read your working tree", err, "")
	}
	key := sha256.New()
	_, _ = fmt.Fprintf(key, "%s\x00%s\x00%s\x00%s\x00%s\x00%v\x00", syncKeyVersion, head, branch, track, opts.RemoteURL, opts.NoRemote)
	stagedDiff, unstagedDiff, err := gitDiffsBinary(localRepoDir)
	if err != nil {
		return nil, stepFailed("diff your working tree", err, "")
	}
	_, _ = fmt.Fprintf(key, "%d\x00%s%d\x00%s", len(stagedDiff), stagedDiff, len(unstagedDiff), unstagedDiff)
	noDiff := strings.TrimSpace(stagedDiff) == "" && strings.TrimSpace(unstagedDiff) == ""
	// Submodules travel on their own (I-263): their state goes in the key,
	// their untracked files in the one untracked tar.
	subs, err := readLaptopSubs(localRepoDir)
	if err != nil {
		return nil, err
	}
	superOps, err := gitlinkIndexOps(localRepoDir)
	if err != nil {
		return nil, stepFailed("read your submodules", err, "")
	}
	hashSubs(key, subs)
	_, _ = fmt.Fprintf(key, "\x00%d\x00%s", len(superOps), superOps)
	untracked, err := gitUntrackedFiles(localRepoDir)
	if err != nil {
		return nil, stepFailed("list your untracked files", err, "")
	}
	subFiles, err := subUntracked(localRepoDir, subs)
	if err != nil {
		return nil, err
	}
	untracked = append(untracked, subFiles...)
	untracked, skipped, skippedDirs, skippedCap, err := filterUntracked(localRepoDir, untracked, opts.Exclude)
	if err != nil {
		return nil, err
	}
	var untrackedTar []byte
	if len(untracked) > 0 {
		if untrackedTar, err = tarFiles(localRepoDir, untracked); err != nil {
			return nil, err
		}
		_, _ = fmt.Fprintf(key, "\x00%d\x00", len(untrackedTar))
		_, _ = key.Write(untrackedTar)
	}
	syncKey := hex.EncodeToString(key.Sum(nil))

	// nothingNew: the guest took exactly this sync last time and has every
	// commit it would send, so the laptop has nothing to lay over what
	// is there. Whatever changed in the guest since (an agent's edits or
	// commits) is left alone and the run attaches (I-248); the flags
	// still force a sync.
	subCommits, err := planSubCommits(localRepoDir, subs, probe.subTips)
	if err != nil {
		return nil, err
	}
	nothingNew := false
	if !opts.StashRemote && !opts.DiscardRemote && probe.syncKey != "" && probe.syncKey == syncKey {
		// The same key means the same HEAD and origin/<branch> as the
		// last completed sync, whose commits the guest recorded and still
		// has (syncHas). The count over the guest's tips is the fallback
		// for a guest whose key file predates that record; on its own it
		// cannot see a guest that pulled past every commit the laptop
		// knows (I-284).
		if probe.syncHas {
			nothingNew = true
		} else {
			n, err := countCommitsToSend(localRepoDir, wantRefs, probe.tips)
			if err != nil {
				return nil, err
			}
			nothingNew = n == 0 && subCommits == 0
		}
	}
	if opts.FirstOnly && len(probe.tips) > 0 {
		s, err := skipCheckout(ctx, t, localRepoDir, opts, probe, wantRefs, nothingNew, branch, head, len(localDirty), len(untracked))
		if err == nil && s != nil && len(probe.shallow) > 0 {
			s.PendingShallow = probe.shallow
			s.ShallowTrack = track
		}
		return s, err
	}
	// If the guest has no commits yet, we are about to send checkout data
	// (even on a re-run after a cancelled first sync where `created` was
	// false and run.go started with "Copying logins", DECISIONS I-2084).
	if len(probe.tips) == 0 {
		opts.Progress.Phase("Syncing", "")
	}
	// When the guest is still shallow from a prior tip-first sync, bound
	// local rev-list and bundle creation with the guest's shallow commits
	// so bundles never assume prerequisites older than the guest's graft
	// (DECISIONS I-2084).
	var guestShallowFile string
	if len(probe.shallow) > 0 {
		if knownShallows, err := commitsKnownLocally(localRepoDir, probe.shallow); err == nil && len(knownShallows) > 0 {
			if sf, err := writeTempShallowFile(knownShallows); err == nil {
				guestShallowFile = sf
				defer func() { _ = os.Remove(sf) }()
			}
		}
	}
	// A guest with its own changes is not refused here: the apply finds
	// which of them are at paths this sync writes, against the tree as it
	// is then, and refuses only for those (I-573).
	guestChanged := len(probe.dirty) > 0 && !probe.syncedOnly
	if opts.BeforeApply != nil {
		if err := opts.BeforeApply(probe.markers); err != nil {
			return nil, err
		}
	}
	endPrep := timeSpan("sync payload build")
	// The first sync of a large GitHub repository, and of each large
	// submodule from GitHub, is fetched by the guest itself, in the
	// background of the apply (I-203, I-712, I-713).
	// Where the fetch comes from: the project's remote, or, for a project
	// with none (a temporary machine, I-351), the checkout's own origin,
	// as for its submodules (I-744). It only feeds the fetch: the guest
	// still gets no origin.
	fetchRemote := opts.RemoteURL
	if opts.NoRemote {
		fetchRemote = ""
		if u, err := gitCmd(localRepoDir, "config", "--get", "remote.origin.url"); err == nil {
			fetchRemote = normalizeRemote(u)
		}
	}
	var plan *prefetchPlan
	if len(probe.tips) == 0 {
		topURL := ""
		if fetchRemote != "" {
			topURL = hybridCloneURL(fetchRemote)
		}
		plan = planPrefetch(localRepoDir, topURL, subs)
	}
	var carry *credCarry
	var carried *carryOutcome
	var copied []string
	if opts.Carry != nil {
		if carry, err = opts.Carry(probe.markers); err != nil {
			return nil, err
		}
		if carry.p.empty() {
			copied, carried, carry = carry.copied, &carryOutcome{}, nil
		}
	}
	// The first payload is bundled against what the laptop last saw of
	// origin, which the fetches most likely bring; the apply checks.
	var pfResult prefetchResult
	if plan.active() {
		if top := plan.top(); top != nil {
			probe.tips = laptopBases(localRepoDir)
		}
		for _, r := range plan.repos {
			if r.sub < 0 {
				continue
			}
			if probe.subTips == nil {
				probe.subTips = map[string][]string{}
			}
			probe.subTips[subs[r.sub].Path] = subLaptopBases(filepath.Join(localRepoDir, filepath.FromSlash(subs[r.sub].Path)))
		}
		if subCommits, err = planSubCommits(localRepoDir, subs, probe.subTips); err != nil {
			return nil, err
		}
		if top := plan.top(); top != nil {
			top.want = append([]string{head}, nonEmptyLines(track)...)
		}
	}
	// The laptop's .env files are read once (EnvLater is a channel read
	// in run), whichever payload carries them.
	if opts.EnvLater != nil {
		opts.Env, opts.EnvLater = opts.EnvLater(), nil
	}
	// At most three payloads: a second when the fetches did not bring
	// every commit the first was bundled against, and a third, whole,
	// when the guest no longer has the first to lay the second over.
	var summaryPlan *prefetchPlan
	if plan.active() {
		summaryPlan = &prefetchPlan{repos: append([]prefetchRepo(nil), plan.repos...)}
	}
	// Staged untracked upload is reused across prefetch fallback passes.
	var stagedUntrackedInfo stageFileInfo
	var stagedUntrackedReady string
	var stagedUntrackedGz bool

	for {
		revs, err := revsToSend(localRepoDir, wantRefs, probe.tips)
		if err != nil {
			return nil, err
		}
		cloned := ""
		summary := &SyncSummary{Branch: branch, Head: head, Copied: copied, Carried: carried, Checkout: probe.checkout, Created: probe.created}
		if len(probe.shallow) > 0 {
			summary.PendingShallow = probe.shallow
			summary.ShallowTrack = track
		}
		if plan.active() && plan.resume {
			cloned = pfSummarize(summary, summaryPlan, pfResult, subs, fetchRemote)
		}
		if summary.Commits, err = countRevsShallow(localRepoDir, guestShallowFile, revs); err != nil {
			return nil, err
		}
		superCommits := summary.Commits
		summary.Commits += subCommits

		payload, err := os.CreateTemp("", "repose-sync-*.tar")
		if err != nil {
			return nil, err
		}
		defer func() { _ = payload.Close(); _ = os.Remove(payload.Name()) }()
		tw := tar.NewWriter(payload)

		var po applyPayloadOpts
		var stagedPackInfo stageFileInfo
		applyTrack := track

		// On a first sync where the laptop must send the full history (no
		// prefetch, or prefetch fetched nothing), send a shallow tip first
		// when the pack is large and the tip is meaningfully smaller
		// (DECISIONS I-2084).
		var sp shallowPlan
		useShallow := false
		if len(probe.tips) == 0 && superCommits > 1 && (!plan.active() || plan.resume) {
			sp, useShallow = maybePlanTipFirst(localRepoDir, slug, probe.checkout, head, track, superCommits)
		}
		if useShallow {
			po.shallowGraft = sp.graft
			summary.ShallowGraft = sp.graft
			if !sp.includeTrack {
				applyTrack = ""
				summary.ShallowTrack = track
			}
			if sp.info.size >= uploadResumeThreshold {
				stagedPackInfo = sp.info
			} else {
				if err := tarAddFile(tw, "shallow.pack", sp.info.path); err != nil {
					return nil, err
				}
				removeStagedFile(sp.info)
				po.shallowPackPath = "$t/shallow.pack"
			}
		} else if superCommits > 0 {
			// Include localRepoDir, head, track, and revs in the stage key
			// so a new commit on the same branch name or a parallel test on
			// another checkout never reuses a stale bundle (I-2084).
			bundleScope := "bundle-" + shortStageKey(localRepoDir, slug, probe.checkout)
			bundleKey := shortStageKey("bundle", localRepoDir, slug, probe.checkout, head, track, strings.Join(revs, "\n"))
			bInfo, cached := lookupStagedFile(bundleScope, bundleKey)
			var tempBundle string
			if !cached {
				bf, err := os.CreateTemp("", "repose-bundle-*")
				if err != nil {
					return nil, err
				}
				tempBundle = bf.Name()
				_ = bf.Close()
				defer func() { _ = os.Remove(tempBundle) }()
				if err := createBundleFile(localRepoDir, guestShallowFile, revs, tempBundle); err != nil {
					return nil, stepFailed("pack your commits for the machine (git bundle)", err, "")
				}
				st, err := os.Stat(tempBundle)
				if err != nil {
					return nil, err
				}
				if st.Size() >= uploadResumeThreshold {
					bInfo, err = stageFileFromTemp(bundleScope, bundleKey, tempBundle)
					if err != nil {
						return nil, err
					}
					cached = true
				}
			}
			bundlePath := tempBundle
			if cached {
				bundlePath = bInfo.path
			}
			// A ref whose commit the guest already has is left out of the
			// bundle; fetch exactly the ones it carries.
			heads, err := gitCmd(localRepoDir, "bundle", "list-heads", bundlePath)
			if err != nil {
				return nil, stepFailed("read the bundle back", err, "")
			}
			for _, l := range nonEmptyLines(heads) {
				if _, ref, ok := strings.Cut(l, " "); ok {
					po.bundleRefs = append(po.bundleRefs, ref)
				}
			}
			if cached && bInfo.size >= uploadResumeThreshold {
				stagedPackInfo = bInfo
			} else {
				if err := tarAddFile(tw, "bundle", bundlePath); err != nil {
					return nil, err
				}
				if cached {
					removeStagedFile(bInfo)
				}
				po.bundlePath = "$t/bundle"
			}
		}

		summary.Modified = len(localDirty)
		for _, s := range subs {
			summary.Modified += s.Dirty
			if s.Shallow && s.Dirty > 0 {
				summary.SubNotSent = append(summary.SubNotSent, s.Path)
			}
		}
		subScript, err := addSubsToApply(tw, localRepoDir, subs, plan)
		if err != nil {
			return nil, err
		}
		if top := plan.top(); top != nil && !plan.resume {
			if err := tarAddBytes(tw, "bases", []byte(strings.Join(laptopBases(localRepoDir), "\n")+"\n")); err != nil {
				return nil, err
			}
		}
		if strings.TrimSpace(stagedDiff) != "" {
			if gz, ok := gzipIfSmaller([]byte(stagedDiff)); ok {
				if err := tarAddBytes(tw, "staged.diff.gz", gz); err != nil {
					return nil, err
				}
			} else if err := tarAddBytes(tw, "staged.diff", []byte(stagedDiff)); err != nil {
				return nil, err
			}
		}
		if strings.TrimSpace(unstagedDiff) != "" {
			if gz, ok := gzipIfSmaller([]byte(unstagedDiff)); ok {
				if err := tarAddBytes(tw, "unstaged.diff.gz", gz); err != nil {
					return nil, err
				}
			} else if err := tarAddBytes(tw, "unstaged.diff", []byte(unstagedDiff)); err != nil {
				return nil, err
			}
		}
		// Every path the laptop's own work writes in the guest, for the
		// apply's overlap check and its record of what this sync left (I-573):
		// both sides of the diffs, the untracked files, and each bundled
		// submodule (checked out and patched as a whole).
		diffNames, err := gitDiffNames(localRepoDir)
		if err != nil {
			return nil, stepFailed("diff your working tree", err, "")
		}
		var pathsZ bytes.Buffer
		for _, group := range [][]string{diffNames, untracked} {
			for _, n := range group {
				pathsZ.WriteString(filepath.ToSlash(n) + "\x00")
			}
		}
		for _, sb := range subs {
			if !sb.Shallow {
				pathsZ.WriteString(sb.Path + "\x00")
			}
		}
		if pathsZ.Len() > 0 {
			if err := tarAddBytes(tw, "paths", pathsZ.Bytes()); err != nil {
				return nil, err
			}
			// What the laptop now has at each of those paths, named as the
			// guest names a file's content, and which of them it staged:
			// a guest path that already holds the laptop's content is not
			// a conflict, and a path laid back to the laptop's commit
			// before the diffs keeps the laptop's split between staged and
			// unstaged (I-1976).
			lhash, err := laptopHashes(localRepoDir, append(append([]string(nil), diffNames...), untracked...))
			if err != nil {
				return nil, stepFailed("read your working tree", err, "")
			}
			if err := tarAddBytes(tw, "lhash", lhash); err != nil {
				return nil, err
			}
			staged, err := gitStagedNames(localRepoDir)
			if err != nil {
				return nil, stepFailed("diff your working tree", err, "")
			}
			if err := tarAddBytes(tw, "staged", staged); err != nil {
				return nil, err
			}
		}
		// Which checkout this is, for the guest's record of the last
		// sync: a record another checkout wrote is not this one's own
		// (I-1976). Without one the guest reads the record as before.
		if id, err := laptopID(localRepoDir); err == nil {
			if err := tarAddBytes(tw, "laptop", []byte(id)); err != nil {
				return nil, err
			}
		}
		// The identity the carry gives the guest's git (the checkout's own
		// user.name and user.email, as creds.go reads them), for the merge of
		// a diverged branch, which runs before the carry could matter
		// (I-574). In the payload, never on a command line.
		if name, email := gitIdentity(localRepoDir); name != "" || email != "" {
			if err := tarAddBytes(tw, "ident", []byte(name+"\n"+email+"\n")); err != nil {
				return nil, err
			}
		}
		summary.SkippedBig = skipped
		summary.SkippedDirs = skippedDirs
		summary.SkippedCap = skippedCap
		if len(untracked) > 0 {
			summary.Untracked = len(untracked)
			uData := untrackedTar
			uGz := false
			if gz, ok := gzipIfSmaller(untrackedTar); ok {
				uData = gz
				uGz = true
			}
			if int64(len(uData)) >= uploadResumeThreshold {
				stagedUntrackedGz = uGz
				if stagedUntrackedReady == "" {
					uSum := sha256.Sum256(uData)
					uScope := "untracked-" + shortStageKey(localRepoDir, slug, probe.checkout)
					uKey := shortStageKey("untracked", localRepoDir, slug, probe.checkout, hex.EncodeToString(uSum[:]))
					uInfo, err := prepareStagedFile(uScope, uKey, func(tmpPath string) error {
						return os.WriteFile(tmpPath, uData, 0o600)
					})
					if err != nil {
						return nil, err
					}
					stagedUntrackedInfo = uInfo
				}
			} else if uGz {
				if err := tarAddBytes(tw, "untracked.tar.gz", uData); err != nil {
					return nil, err
				}
			} else {
				if err := tarAddBytes(tw, "untracked.tar", uData); err != nil {
					return nil, err
				}
			}
		}
		carryScript := ""
		if carry != nil {
			if carryScript, err = addCarryToApply(tw, carry.p); err != nil {
				return nil, err
			}
		}
		var envScript string
		if opts.EnvOff {
			envScript, err = addEnvRemoveToApply(tw, opts.envFiles(), probe.markers["env"] != "" || probe.envCarried)
		} else {
			envScript, err = addEnvToApply(tw, opts.envFiles(), probe.markers)
		}
		if err != nil {
			return nil, err
		}
		if envScript == "" && !opts.EnvOff {
			// Not sent, so the apply will not say which guest copies it kept:
			// the probe's report of the ones edited since is that line.
			summary.EnvKept = append(summary.EnvKept, probe.envNewer...)
		}
		if err := tw.Close(); err != nil {
			return nil, err
		}
		if plan.active() && plan.resume && !plan.full {
			// The guest kept the first payload: only the bundles go again.
			kept, err := filterTar(payload, resendKeeps)
			if err != nil {
				return nil, err
			}
			defer func() { _ = kept.Close(); _ = os.Remove(kept.Name()) }()
			payload = kept
		}
		if observeSyncPayload != nil {
			names, err := tarNames(payload)
			if err != nil {
				return nil, err
			}
			observeSyncPayload(names)
		}
		if _, err := payload.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}

		endPrep()
		var inlineSize int64
		if st, err := payload.Stat(); err == nil {
			inlineSize = st.Size()
			timingf("sync payload %dB commits=%d", inlineSize+stagedPackInfo.size+stagedUntrackedInfo.size, summary.Commits)
		}
		subsClean := superOps == ""
		for _, s := range subs {
			subsClean = subsClean && !s.changed()
		}
		asLeft := guestAsLastSyncLeft(probe, syncKey, head, branch, summary.Commits, noDiff && len(untracked) == 0 && subsClean)
		summary.Unchanged = !opts.StashRemote && !opts.DiscardRemote && cloned == "" && envScript == "" && asLeft &&
			(probe.hasOrigin || opts.NoRemote || originURLFor(opts.RemoteURL) == "")
		if nothingNew && !asLeft && cloned == "" {
			// The guest moved on from the last sync (an agent's edits,
			// commits or branch) and the laptop has nothing new: leave the
			// guest's work where it is (I-248).
			summary.GuestAhead = true
			if guestChanged {
				// The guest's own changes, not the last sync's still in the
				// tree beside them (I-573).
				summary.GuestFiles = len(probe.dirty)
				if probe.hasGuestFiles {
					summary.GuestFiles = probe.guestFiles
				}
			}
			summary.GuestCommits = probe.head != head || probe.headRef != wantHeadRef(head, branch)
			summary.GuestCommitCount = -1
			if summary.GuestCommits {
				summary.GuestBranch = strings.TrimPrefix(probe.headRef, "ref: refs/heads/")
				if summary.GuestBranch == probe.headRef {
					summary.GuestBranch = "" // detached
				}
				if known, err := commitsKnownLocally(localRepoDir, []string{probe.head}); err == nil && len(known) == 1 {
					// The laptop fetched the guest's HEAD already.
					summary.GuestCommitCount = 0
				} else if probe.hasAhead {
					summary.GuestCommitCount = probe.ahead
				}
			}
		}
		var script string
		usedStagedUpload := false
		if summary.Unchanged || summary.GuestAhead {
			// Nothing the apply would change: the guest's tree is what the
			// last sync left, and the laptop sends exactly what it sent then
			// (I-224). The carry still goes when it has something, and so
			// do the .env files: they are gitignored, so they are not part
			// of the checkout GuestAhead leaves alone, and the laptop's are
			// the authority (I-197, I-753). Unchanged never has any: an
			// empty envScript is one of its conjuncts.
			timingf("sync: unchanged since the last sync")
			if carryScript == "" && envScript == "" {
				return summary, nil
			}
			script = "set -e\n" + applyMarkFn + applyUnpack
			if envScript != "" {
				// The env part runs in the checkout, as the apply does.
				script += "(cd " + homeShell(probe.checkout) + "\n" + envScript + ")\n"
			}
			script += carryScript + applyMark("carry")
		} else {
			// Repo data is travelling: make sure the phase says Syncing
			// rather than Copying logins (DECISIONS I-2084).
			opts.Progress.Phase("Syncing", "")
			totalBytes := inlineSize + stagedPackInfo.size
			if stagedUntrackedReady == "" {
				totalBytes += stagedUntrackedInfo.size
			}
			if totalBytes > 0 {
				verbosef("sync payload %s, %d %s", humanBytes(totalBytes), summary.Commits, plural(summary.Commits, "commit", "commits"))
			}
			if stagedPackInfo.path != "" {
				readyRel, err := uploadStagedFile(ctx, t, probe.checkout, guestPackUploadDir, stagedPackInfo, knownStagedOffset(probe.uploads, stagedPackInfo), opts.Progress)
				if err != nil {
					return nil, stepFailed("sync your checkout to the machine", err, "")
				}
				usedStagedUpload = true
				if useShallow {
					po.shallowPackPath = "$PWD/" + readyRel
				} else {
					po.bundlePath = "$PWD/" + readyRel
				}
			}
			if stagedUntrackedInfo.path != "" && stagedUntrackedReady == "" {
				readyRel, err := uploadStagedFile(ctx, t, probe.checkout, guestUntrackedUploadDir, stagedUntrackedInfo, knownStagedOffset(probe.uploads, stagedUntrackedInfo), opts.Progress)
				if err != nil {
					return nil, stepFailed("sync your checkout to the machine", err, "")
				}
				usedStagedUpload = true
				stagedUntrackedReady = readyRel
			}
			if stagedUntrackedReady != "" {
				po.untrackedPath = "$PWD/" + stagedUntrackedReady
				po.untrackedGzipped = stagedUntrackedGz
			}
			// The key is cleared before the checkout is touched and written
			// once the apply has finished, so a sync that stopped half way
			// never matches.
			script = applyScript(probe.checkout, head, branch, applyTrack, po, opts, probe, subScript+superOps) + envScript + recordSyncedScriptFor(len(opts.KeepMachine) > 0) + applyMark("record") + applyCarryJoinHere + freshShellScript(slug, probe) +
				fmt.Sprintf("printf '%%s\\n' %s > \"$repose_synced-key\"\n", syncedKeyLines(syncKey, head, applyTrack, subs))
			// After the overlap check, before anything touches the checkout:
			// the stash and the merge below need the identity the git part
			// carries, and a refused sync copies nothing.
			if plan.active() {
				// The fetches start before the payload is unpacked, and the
				// carry runs right after it, since a private repository's
				// fetch waits for its logins (I-713).
				subBundles := map[int]bool{}
				for i, sb := range subs {
					subBundles[i] = !sb.Shallow && sb.commits > 0
				}
				script = strings.Replace(script, applyUnpack, prefetchStartScript(plan)+prefetchUnpackScript(plan)+prefetchJoinScript(plan, carryScript, len(po.bundleRefs) > 0, po.bundlePath, po.shallowPackPath != "", subBundles), 1)
				script = strings.Replace(script, applyCarryHere, ": > \"$repose_synced-key\"\n", 1)
				if carryScript != "" {
					script = strings.Replace(script, applyCarryJoinHere, prefetchCarryJoin+applyMark("carry"), 1)
				}
			} else {
				script = strings.Replace(script, applyCarryHere, carryScript+applyMark("carry")+": > \"$repose_synced-key\"\n", 1)
			}
			script += uploadCleanupScript + prefetchEndScript(plan) + applyMark("end")
		}
		var stdinReader io.Reader = payload
		if !usedStagedUpload && !summary.Unchanged && !summary.GuestAhead {
			stdinReader = newUploadProgressReader(payload, 0, inlineSize, opts.Progress)
		}
		res, err := runSSH(ctx, t, script, stdinReader)
		if err != nil {
			if se, ok := err.(*sshError); ok && strings.Contains(se.Stderr, carryFailed) {
				return nil, stepFailed("copy your tool logins to the machine", err, "")
			}
			if se, ok := err.(*sshError); ok && strings.Contains(se.Stderr, syncBusy) {
				return nil, busyError(se.Stderr, opts)
			}
			if se, ok := err.(*sshError); ok && strings.Contains(se.Stderr, syncConflict) {
				return nil, conflictError(se.Stderr, branch)
			}
			if se, ok := err.(*sshError); ok && strings.Contains(se.Stderr, syncMoved) {
				return nil, stepFailed("sync your checkout to the machine", err, "An agent committed during the sync. Run it again.")
			}
			if se, ok := err.(*sshError); ok && strings.Contains(se.Stderr, syncOverlap) {
				// The guest changed paths this sync writes: nothing was
				// touched, and the refusal names only those (I-573). The
				// list travels as the error's cause so syncGuest can put
				// the menu under it (I-1100).
				d := &dirtyTreeError{files: overlapFiles(se.Stderr, "#overlap "), subs: overlapFiles(se.Stderr, "#overlapsub ")}
				return nil, &exitError{code: ExitDirtyRemoteTree, msg: d.Error(), cause: d}
			}
			if se, ok := err.(*sshError); ok && (strings.Contains(se.Stderr, "patch does not apply") || strings.Contains(se.Stderr, "patch failed")) {
				return nil, stepFailed("apply your uncommitted changes on the machine", err, "Commit or stash them on the laptop and run again.")
			}
			return nil, stepFailed("sync your checkout to the machine", err, "")
		}
		for _, l := range applySteps(string(res)) {
			timingf("sync apply %s", l)
		}
		if plan.active() && !plan.resume {
			pfResult = parsePrefetch(string(res))
			for _, r := range plan.repos {
				word, _, _ := strings.Cut(pfResult.status[r.key], " ")
				timingf("sync fetch %s %s %sms", r.key, word, pfResult.ms[r.key])
			}
		} else if plan.active() {
			again := parsePrefetch(string(res))
			pfResult.need, pfResult.needPayload = again.need, again.needPayload
		}
		var carryOut strings.Builder
		for _, l := range strings.Split(string(res), "\n") {
			l = strings.TrimSpace(l)
			if rest, ok := strings.CutPrefix(l, carryLinePrefix); ok {
				carryOut.WriteString(rest + "\n")
				continue
			}
			switch l {
			case "#detached":
				summary.Detached = true
			case "#merged":
				summary.Merged = true
			case "#stashedsync":
				summary.StashedLastSync = true
			}
			if rest, ok := strings.CutPrefix(l, "#stashed "); ok {
				_, _ = fmt.Sscanf(rest, "%d %s", &summary.StashedFiles, &summary.StashRef)
			}
			if rest, ok := strings.CutPrefix(l, "#stashedcopy "); ok {
				// The same line for both keys: `m` put the copy back
				// and dropped the stash, so it names no commit (I-1100).
				_, _ = fmt.Sscanf(rest, "%d %s", &summary.StashedCopy, &summary.CopyStashRef)
				if len(opts.KeepMachine) > 0 {
					summary.KeptCopy, summary.StashedCopy, summary.CopyStashRef = summary.StashedCopy, 0, ""
				}
			}
			if rest, ok := strings.CutPrefix(l, "#keptmachine "); ok && rest != "" {
				summary.KeptMachine = append(summary.KeptMachine, rest)
			}
			if rest, ok := strings.CutPrefix(l, "#keptbranch "); ok {
				summary.KeptBranch = rest
			}
			if rest, ok := strings.CutPrefix(l, "#guestkept "); ok {
				_, _ = fmt.Sscanf(rest, "%d", &summary.GuestKept)
			}
			if rest, ok := strings.CutPrefix(l, "#subfailed "); ok {
				summary.SubFailed = append(summary.SubFailed, rest)
			}
			if rest, ok := strings.CutPrefix(l, "#kept "); ok {
				summary.EnvKept = append(summary.EnvKept, rest)
			}
			if rest, ok := strings.CutPrefix(l, "#envfiles "); ok {
				_, _ = fmt.Sscanf(rest, "%d", &summary.EnvFiles)
			}
			if rest, ok := strings.CutPrefix(l, "#envremoved "); ok {
				_, _ = fmt.Sscanf(rest, "%d", &summary.EnvRemoved)
			}
			if rest, ok := strings.CutPrefix(l, "#envleft "); ok {
				summary.EnvLeft = append(summary.EnvLeft, rest)
			}
		}
		if carry != nil {
			summary.Copied, summary.Carried = carry.finish(carryOut.String())
		}
		if plan.active() && pfResult.needPayload {
			if plan.full {
				return nil, stepFailed("sync your checkout to the machine", errors.New("the machine did not take the payload"), "")
			}
			// Another sync cleared what this one's first apply left: the
			// payload, and the submodules fetched beside it. Everything
			// goes again, the submodules bundled whole.
			timingf("sync: the machine no longer has the first payload, sending it whole")
			var top []prefetchRepo
			for _, r := range plan.repos {
				if r.sub < 0 {
					top = append(top, r)
				} else {
					probe.subTips[subs[r.sub].Path] = nil
				}
			}
			plan.repos, plan.full = top, true
			if subCommits, err = planSubCommits(localRepoDir, subs, probe.subTips); err != nil {
				return nil, err
			}
			pfResult.needPayload = false
			opts.Progress.ClearUpload()
			endPrep = timeSpan("sync payload build")
			continue
		}
		if plan.active() && pfResult.need {
			if plan.resume {
				return nil, stepFailed("sync your checkout to the machine", errors.New("the commits to check out are not on the machine"), "")
			}
			// Nothing was touched but the carry: send what the guest lacks
			// now, against what the fetches brought.
			timingf("sync: the fetches lack a base, sending again")
			copied, carried, carry = summary.Copied, summary.Carried, nil
			if plan.top() != nil {
				probe.tips = pfResult.tips["top"]
			}
			for _, r := range plan.repos {
				if r.sub >= 0 {
					probe.subTips[subs[r.sub].Path] = pfResult.tips[r.key]
				}
			}
			if subCommits, err = planSubCommits(localRepoDir, subs, probe.subTips); err != nil {
				return nil, err
			}
			plan.resume = true
			opts.Progress.ClearUpload()
			endPrep = timeSpan("sync payload build")
			continue
		}
		if plan.active() && !plan.resume {
			pfSummarize(summary, summaryPlan, pfResult, subs, fetchRemote)
		}
		removeStagedFile(stagedPackInfo)
		removeStagedFile(stagedUntrackedInfo)
		return summary, nil
	}
}

// pfSummarize records in the summary what the guest's fetches brought
// and why the ones that failed did, and returns where it fetched from.
func pfSummarize(s *SyncSummary, plan *prefetchPlan, res prefetchResult, subs []laptopSub, remote string) string {
	for _, r := range plan.repos {
		switch {
		case res.fetched(r.key) && r.sub < 0:
			s.ClonedFrom = remoteHost(remote)
		case res.fetched(r.key) && s.ClonedFrom == "":
			s.ClonedFrom = "github.com"
		case r.sub < 0:
			s.CloneFailed = res.failedWhy(r.key)
		case !res.fetched(r.key):
			s.SubCloneFailed = append(s.SubCloneFailed, subs[r.sub].Path+"\t"+res.failedWhy(r.key))
		}
	}
	return s.ClonedFrom
}

// revsToSend is the rev-list input for what the laptop sends: wantRefs,
// minus every guest tip this checkout also has.
func revsToSend(localRepoDir string, wantRefs, tips []string) ([]string, error) {
	known, err := commitsKnownLocally(localRepoDir, tips)
	if err != nil {
		return nil, stepFailed("compare commits with the machine", err, "")
	}
	revs := append([]string(nil), wantRefs...)
	for _, k := range known {
		revs = append(revs, "^"+k)
	}
	return revs, nil
}

func countRevs(localRepoDir string, revs []string) (int, error) {
	return countRevsShallow(localRepoDir, "", revs)
}

func countRevsShallow(localRepoDir, shallowFile string, revs []string) (int, error) {
	args := []string{"rev-list", "--count", "--stdin"}
	if shallowFile != "" {
		args = append([]string{"--shallow-file", shallowFile}, args...)
	}
	out, err := gitCmdStdin(localRepoDir, strings.Join(revs, "\n")+"\n", args...)
	if err != nil {
		return 0, stepFailed("count the commits to send", err, "")
	}
	n := 0
	_, _ = fmt.Sscanf(strings.TrimSpace(out), "%d", &n)
	return n, nil
}

func createBundleFile(localRepoDir, shallowFile string, revs []string, dstPath string) error {
	args := []string{"bundle", "create", "-q", dstPath, "--stdin"}
	if shallowFile != "" {
		args = append([]string{"--shallow-file", shallowFile}, args...)
	}
	_, err := gitCmdStdin(localRepoDir, strings.Join(revs, "\n")+"\n", args...)
	return err
}

func countCommitsToSend(localRepoDir string, wantRefs, tips []string) (int, error) {
	revs, err := revsToSend(localRepoDir, wantRefs, tips)
	if err != nil {
		return 0, err
	}
	return countRevs(localRepoDir, revs)
}

// syncedKeyLines is what an apply writes to .git/repose-synced-key, as
// quoted printf arguments: the key, then the commits this sync delivers
// for the next probe to check are still there (I-284): HEAD, the
// laptop's origin/<branch>, and "<sha> <path>" for each bundled
// submodule's HEAD, checked inside that submodule. A shallow submodule
// is fetched by the guest, not bundled, and is not listed. The key covers
// every one of these, so an equal key names the same commits.
func syncedKeyLines(key, head, track string, subs []laptopSub) string {
	lines := []string{key, head}
	if track != "" {
		lines = append(lines, track)
	}
	for _, s := range subs {
		if !s.Shallow && s.Head != "" {
			lines = append(lines, s.Head+" "+s.Path)
		}
	}
	for i, l := range lines {
		lines[i] = shQuote(l)
	}
	return strings.Join(lines, " ")
}

// syncKeyVersion is folded into the sync key; a change to what an apply
// does bumps it, so no guest skips the first apply of the new shape.
const syncKeyVersion = "sync-3"

// guestAsLastSyncLeft reports whether the probe found the guest exactly
// as the last completed sync left it, and that sync sent what this one
// would (the same key): no commits to send, HEAD on the same commit and
// branch, and the tree either clean (a laptop tree with no changes) or
// dirty with nothing but the last sync's changes (I-210's fingerprint).
func guestAsLastSyncLeft(p guestProbe, key, head, branch string, commits int, laptopClean bool) bool {
	if p.syncKey != key || commits != 0 || p.head != head {
		return false
	}
	if p.headRef != wantHeadRef(head, branch) {
		return false
	}
	if laptopClean {
		return len(p.dirty) == 0
	}
	return len(p.dirty) > 0 && p.syncedOnly
}

// wantHeadRef is the .git/HEAD line a sync of head on branch leaves.
func wantHeadRef(head, branch string) string {
	if branch != "" {
		return "ref: refs/heads/" + branch
	}
	return head
}

// applyUnpack is the apply's unpack of its payload; the carry's script
// goes right after it.
const applyUnpack = "t=$(mktemp -d)\ntrap 'rm -rf \"$t\"' EXIT\ntar -x -C \"$t\"\n" + applyMarkUpload

// applyMarkFn is the apply's clock (I-742): "#t <step> <seconds>" when a
// step ends, which the laptop turns into REPOSE_TIMING's "sync apply
// <step> <ms>" lines. Bash's clock, so a mark costs no process.
const applyMarkFn = "repose_mark() { printf '#t %s %s\\n' \"$1\" \"${EPOCHREALTIME:-$(date +%s.%N)}\"; }\nrepose_mark start\n"

// applySteps reads the apply's marks: one "<step> <ms>" per step, its
// time since the mark before it.
func applySteps(out string) []string {
	var steps []string
	prev := -1.0
	for _, l := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(l), "#t ")
		if !ok {
			continue
		}
		step, at, ok := strings.Cut(rest, " ")
		sec, err := strconv.ParseFloat(strings.Replace(at, ",", ".", 1), 64)
		if !ok || err != nil {
			continue
		}
		if prev >= 0 {
			steps = append(steps, fmt.Sprintf("%s %dms", step, int64((sec-prev)*1000+0.5)))
		}
		prev = sec
	}
	return steps
}

// applyMark is the line that ends the apply's step named step.
func applyMark(step string) string { return "repose_mark " + step + "\n" }

// applyMarkUpload ends the upload: the payload is unpacked.
const applyMarkUpload = "repose_mark upload\n"

// carryFailed is the apply's stderr when the logins or the carry's
// top-level lines failed, the case in which the carry's own ssh used to
// fail and the run stopped before the sync.
const carryFailed = "repose: could not copy the tool logins"

// carryLinePrefix marks the carry's reply lines inside the apply's.
const carryLinePrefix = "#carry "

// addCarryToApply puts the carry's payload (script and tar) into the
// apply's tar and returns the lines that run it: the same script, fed
// the same tar, as its own ssh would have run, its reply lines prefixed
// so they do not mix with the apply's (I-224).
func addCarryToApply(tw *tar.Writer, p *guestPayload) (string, error) {
	if err := p.tw.Close(); err != nil {
		return "", err
	}
	if observePayload != nil {
		observePayload(p.script.String(), p.buf.Bytes())
	}
	if err := tarAddBytes(tw, "carry.sh", []byte(p.script.String())); err != nil {
		return "", err
	}
	z, err := p.gz()
	if err != nil {
		return "", err
	}
	if err := tarAddBytes(tw, "carry.tar.gz", z); err != nil {
		return "", err
	}
	return fmt.Sprintf(`bash "$t/carry.sh" < "$t/carry.tar.gz" > "$t/carry.out" || { echo %s >&2; exit 1; }
while IFS= read -r l || [ -n "$l" ]; do printf '%s%%s
' "$l"; done < "$t/carry.out"
`, shQuote(carryFailed), carryLinePrefix), nil
}

// applyPayloadOpts names where the apply script finds the superproject's
// objects (inline tar or resumable staged upload, git bundle or tip-first
// shallow pack) and untracked files (I-2084).
type applyPayloadOpts struct {
	bundleRefs       []string
	bundlePath       string // "$t/bundle" or "$PWD/.git/repose-upload/pack/<sha>.ready"
	shallowPackPath  string // "$t/shallow.pack" or "$PWD/.git/repose-upload/pack/<sha>.ready"
	shallowGraft     string
	untrackedPath    string // "$PWD/.git/repose-upload/untracked/<sha>.ready" when staged
	untrackedGzipped bool
}

// applyScript is the second round trip: unpack the payload, unbundle the
// bundle (or index a tip-first shallow pack), decide between a fast-forward,
// staying on the guest's branch and a merge commit, refuse if both sides
// changed a file since the last sync, refuse if the guest changed a path
// the sync writes, set the last sync's own changes (or, if asked, all of
// the guest's) aside, move the refs, check out, and lay the staged and
// unstaged diffs and the untracked files on top. The guest's other changes
// stay where they are.
func applyScript(dir, head, branch, track string, po applyPayloadOpts, opts SyncOptions, probe guestProbe, subScript string) string {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "set -e\n%scd %s\n", applyMarkFn, homeShell(dir))
	b.WriteString(syncedFP)
	b.WriteString(syncGuardFns)
	b.WriteString(applyUnpack)
	if po.shallowPackPath != "" {
		// Tip-first shallow pack (I-2084): index the tip objects and record
		// the shallow graft before checking out HEAD.
		_, _ = fmt.Fprintf(&b, "git index-pack --stdin --fix-thin < \"%s\" >/dev/null\n", po.shallowPackPath)
		_, _ = fmt.Fprintf(&b, "printf '%%s\\n' %s > .git/shallow\n", shQuote(po.shallowGraft))
	} else if len(po.bundleRefs) > 0 {
		// Objects only: no ref moves and the tree is untouched, so the
		// overlap check below can read the commit it would check out.
		// Unbundled, not fetched: a fetch's connectivity check enumerates
		// every promisor object of a blobless checkout (I-714), 17 s for
		// cpython's history, and the bundle's prerequisites are checked
		// either way.
		bp := po.bundlePath
		if bp == "" {
			bp = "$t/bundle"
		}
		_, _ = fmt.Fprintf(&b, "git bundle unbundle \"%s\" %s >/dev/null\n", bp, strings.Join(po.bundleRefs, " "))
	}
	// A merge, rebase, cherry-pick, revert, am or bisect of the guest's
	// own in progress: nothing the sync does can keep it (a stash cannot
	// hold one), so the apply refuses before anything is touched, unless
	// --discard-machine asked for the guest's state to go (I-573).
	if opts.DiscardRemote {
		b.WriteString("repose_wasbusy=; if repose_busy >/dev/null; then repose_wasbusy=yes; fi\n")
	} else {
		_, _ = fmt.Fprintf(&b, "if repose_state=$(repose_busy); then { echo %s; printf '#busy %%s\\n' \"$repose_state\"; } >&2; exit 3; fi\n", shQuote(syncBusy))
	}
	// What the checkout moves to (I-1974): the laptop's commit when the
	// guest's branch is behind it or missing; the guest's branch itself
	// when it already holds the laptop's commit (an agent committed on
	// top: nothing to merge); otherwise a merge commit of the two, built
	// before anything is touched. The laptop's uncommitted paths are then
	// checked against what the target's commits did to them. A path both
	// sides changed since the last sync refuses the sync (exit 3, then 6)
	// before the overlap check, since no stash on the machine can settle
	// a commit; nothing is checked out detached.
	_, _ = fmt.Fprintf(&b, "repose_target=%s\nrepose_cur=\nrepose_merge=\nrepose_conflict=\n: > \"$t/conflict\"\n", head)
	if branch != "" {
		br := shQuote("refs/heads/" + branch)
		// The committer of a merge is the identity this sync carries (the
		// laptop's user.name and user.email, in $t/ident), so a guest that
		// gets it only from this sync's carry, which runs after the
		// overlap check, can still merge (I-574).
		_, _ = fmt.Fprintf(&b, `if repose_cur=$(git rev-parse -q --verify %[1]s); then
  if git merge-base --is-ancestor "$repose_cur" %[2]s; then :
  elif git merge-base --is-ancestor %[2]s "$repose_cur"; then repose_target=$repose_cur
  elif repose_with_ident git var GIT_COMMITTER_IDENT >/dev/null 2>&1 && repose_m=$(repose_mergecommit "$repose_cur" %[2]s %[3]s); then repose_target=$repose_m; repose_merge=yes
  else repose_conflict=yes
  fi
fi
`, br, head, shQuote(mergeMessage(branch)))
	}
	_, _ = fmt.Fprintf(&b, `if [ -z "$repose_conflict" ]; then repose_overcommits %[1]s "$repose_target" "$repose_cur"; fi
if [ -n "$repose_conflict" ] || [ -s "$t/conflict" ]; then
  { echo %[2]s; tr '\0' '\n' < "$t/conflict" | sed 's/^/#conflict /'; } >&2
  exit 3
fi
repose_keptmachine
`, head, shQuote(syncConflict))
	// The probe found nothing but the last sync's own changes: if the
	// tree is still exactly as that sync left it (its fingerprint, which
	// a guest synced by an older CLI has without the per-path record),
	// all of it goes to the stash and there is nothing to check.
	pick, keepMachine := opts.pick()
	if len(pick) > 0 {
		// The paths the user chose at the menu, as the refusal listed
		// them: the guard lets an overlap through only when it is one of
		// these (DECISIONS I-1100).
		b.WriteString("printf '%s\\0'")
		for _, p := range pick {
			b.WriteString(" " + shQuote(p))
		}
		b.WriteString(" > \"$t/chosen\"\n")
	}
	whole := len(probe.dirty) > 0 && probe.syncedOnly && !opts.StashRemote && !opts.DiscardRemote && len(pick) == 0
	if whole {
		b.WriteString("repose_whole=\nif [ \"$(repose_fp)\" = \"$(cat \"$repose_synced\" 2>/dev/null)\" ]; then repose_whole=yes; fi\n")
	}
	if !opts.StashRemote && !opts.DiscardRemote {
		// Exit 3 naming each path the guest changed that the sync would
		// write; nothing has been touched yet (I-573).
		if whole {
			b.WriteString("[ -n \"$repose_whole\" ] || ")
		}
		b.WriteString("repose_guard \"$repose_target\"\n")
	}
	b.WriteString(applyMark("guard"))
	if branch != "" {
		// A branch that moved since the decision (an agent committed
		// meanwhile) stops the sync before anything is stashed.
		_, _ = fmt.Fprintf(&b, "if [ \"$(git rev-parse -q --verify %s || true)\" != \"$repose_cur\" ]; then echo %s >&2; exit 1; fi\n", shQuote("refs/heads/"+branch), shQuote(syncMoved))
	}
	b.WriteString(applyCarryHere)
	switch {
	case opts.DiscardRemote:
		// The git operation in progress ends where HEAD is, and every
		// change goes to the stash before the tree is cleared, so nothing
		// the agent wrote is lost (DECISIONS I-618). A merge's unmerged
		// index entries would refuse the stash: a mixed reset clears them
		// and leaves the files as they are.
		b.WriteString("if [ -n \"$repose_wasbusy\" ]; then repose_unbusy; git merge --quit >/dev/null 2>&1 || true; if git rev-parse -q --verify HEAD >/dev/null; then repose_git reset -q; fi; fi\n")
		b.WriteString(inEverySub(stashAllScript(stashDiscardMsg, false) + "if git rev-parse -q --verify HEAD >/dev/null; then repose_git reset -q --hard; fi; repose_git clean -fdq"))
		b.WriteString(stashAllScript(stashDiscardMsg, true))
		b.WriteString("if git rev-parse -q --verify HEAD >/dev/null; then repose_git reset -q --hard; fi\nrepose_git clean -fdq\n")
	case opts.StashRemote:
		b.WriteString(inEverySub(stashAllScript(stashRemoteMsg, false)))
		b.WriteString(stashAllScript(stashRemoteMsg, true))
	case whole:
		// The last sync's own changes and nothing else, which the laptop
		// still has (or has replaced): stashed whole, not thrown away, so
		// a write that lands after this check is still recoverable. If
		// the tree moved since the probe, only the paths the last sync
		// left as they were go to the stash (I-210, I-573).
		b.WriteString("if [ -n \"$repose_whole\" ]; then\n")
		b.WriteString(inEverySub("repose_git stash push -q -u -m 'repose run: last sync'\n" + pruneSyncStashes))
		b.WriteString("repose_git stash push -q -u -m 'repose run: last sync'\necho '#stashedsync'\n" + pruneSyncStashes)
		b.WriteString("else\nrepose_stash_own\nfi\n")
	default:
		b.WriteString("repose_stash_own\n")
	}
	if len(pick) > 0 {
		// The machine's copy of the overlapping files goes to a stash of
		// its own, named for what the user chose, so `l` can be undone
		// with `git stash apply <commit>` and `m` has somewhere to put
		// the copy back from (DECISIONS I-1100).
		msg := stashCopyMsg
		if keepMachine {
			msg = stashKeepMsg
		}
		b.WriteString("repose_stash_pick " + shQuote(msg) + "\n")
	}
	if track != "" {
		ref := shQuote("refs/remotes/origin/" + branch)
		_, _ = fmt.Fprintf(&b, "if ! cur=$(git rev-parse -q --verify %s) || git merge-base --is-ancestor \"$cur\" %s; then git update-ref %s %s; fi\n", ref, track, ref, track)
	}
	if !opts.NoRemote && !probe.hasOrigin && opts.RemoteURL != "" {
		if u := originURLFor(opts.RemoteURL); u != "" {
			_, _ = fmt.Fprintf(&b, "git remote add origin %s 2>/dev/null || true\n", shQuote(u))
		}
	}
	// HEAD moves now. Commits a detached HEAD has on no branch (an agent
	// that went on working after an older CLI checked the laptop's
	// commit out detached) get a branch first, so no sync leaves a
	// commit reachable only from the reflog (I-1978).
	if branch == "" {
		_, _ = fmt.Fprintf(&b, "repose_keep_detached %[1]s\nrepose_git checkout -q --detach %[1]s\necho '#detached'\nrepose_prune_kept %[1]s\n", head)
	} else {
		br := shQuote(branch)
		// Every target descends from the branch's tip the decision read,
		// so this is a fast-forward of the branch: to the laptop's commit,
		// to the merge commit, or nowhere when the guest already had the
		// laptop's commit. A guest on another branch, or detached, is
		// switched to it; that branch keeps its commits (I-574). The branch
		// moves only from the tip the decision read (update-ref with its
		// old value), so an agent's commit that lands during the sync
		// stops it rather than leave the branch; on the branch already,
		// the tree follows with a two-way read-tree, as a checkout would.
		// Kept branches the target holds go (I-1978).
		_, _ = fmt.Fprintf(&b, `repose_keep_detached "$repose_target"
if [ -z "$repose_cur" ]; then
  if git rev-parse -q --verify %[2]s >/dev/null; then echo %[3]s >&2; exit 1; fi
  repose_git checkout -q -B %[1]s "$repose_target"
elif [ "$(git symbolic-ref -q HEAD || true)" = %[2]s ]; then
  if [ "$repose_cur" != "$repose_target" ]; then
    git update-index -q --refresh >/dev/null 2>&1 || true
    git update-ref -m 'repose sync' %[2]s "$repose_target" "$repose_cur" 2>/dev/null || { echo %[3]s >&2; exit 1; }
    if ! repose_git read-tree -m -u "$repose_cur" "$repose_target"; then git update-ref -m 'repose sync' %[2]s "$repose_cur" "$repose_target" 2>/dev/null || true; exit 1; fi
  elif [ "$(git rev-parse -q --verify %[2]s || true)" != "$repose_cur" ]; then echo %[3]s >&2; exit 1
  fi
else
  git update-ref -m 'repose sync' %[2]s "$repose_target" "$repose_cur" 2>/dev/null || { echo %[3]s >&2; exit 1; }
  if ! repose_git checkout -q %[1]s; then git update-ref -m 'repose sync' %[2]s "$repose_cur" "$repose_target" 2>/dev/null || true; exit 1; fi
fi
if [ -n "$repose_merge" ]; then echo '#merged'; fi
repose_prune_kept "$repose_target"
`, br, shQuote("refs/heads/"+branch), shQuote(syncMoved))
		if track != "" {
			_, _ = fmt.Fprintf(&b, "git branch -q --set-upstream-to=%s %s >/dev/null 2>&1 || true\n", shQuote("origin/"+branch), br)
		}
	}
	// Staged work goes into the index and the tree, unstaged work into
	// the tree only, so `git status` on the guest reads as it does on the
	// laptop (I-258).
	// The laptop's paths whose committed version on the target is the
	// last sync's own (or the laptop's own new content) go back to the
	// laptop's commit first, so its diffs apply; those it did not stage
	// then take the target's version in the index again (I-1976).
	b.WriteString(applyMark("checkout"))
	_, _ = fmt.Fprintf(&b, "repose_rewind %s\n", head)
	// A path the machine keeps (its commit is newer than the laptop's
	// copy, which has not changed since the last sync) is left out of the
	// diffs and the untracked tar (I-1976).
	b.WriteString("repose_kx=()\nif [ -s \"$t/keepc\" ]; then while IFS= read -r -d '' repose_p; do repose_kx+=(\"--exclude=$(printf '%s' \"$repose_p\" | sed 's/[][*?\\\\]/\\\\&/g')\"); done < \"$t/keepc\"; fi\n")
	b.WriteString("if [ -s \"$t/staged.diff.gz\" ]; then gzip -dc \"$t/staged.diff.gz\" | git apply --index \"${repose_kx[@]}\"; elif [ -s \"$t/staged.diff\" ]; then git apply --index \"${repose_kx[@]}\" \"$t/staged.diff\"; fi\n")
	b.WriteString("if [ -s \"$t/unstaged.diff.gz\" ]; then gzip -dc \"$t/unstaged.diff.gz\" | git apply \"${repose_kx[@]}\"; elif [ -s \"$t/unstaged.diff\" ]; then git apply \"${repose_kx[@]}\" \"$t/unstaged.diff\"; fi\n")
	b.WriteString("repose_unstage_rewound\n")
	// Submodules after the superproject's diffs (a new one's .gitmodules
	// entry is among them) and before the untracked tar, which holds
	// their untracked files too (I-263).
	b.WriteString(applyMark("diffs"))
	b.WriteString(subScript)
	b.WriteString(applyMark("submodules"))
	if po.untrackedPath != "" {
		zFlag := ""
		if po.untrackedGzipped {
			zFlag = "-z "
		}
		_, _ = fmt.Fprintf(&b, "if [ -f \"%[1]s\" ]; then if [ -s \"$t/keepc\" ]; then tr '\\0' '\\n' < \"$t/keepc\" | tar -x %[2]s-f \"%[1]s\" --anchored --no-wildcards -X -; else tar -x %[2]s-f \"%[1]s\"; fi; fi\n", po.untrackedPath, zFlag)
	} else {
		b.WriteString("if [ -f \"$t/untracked.tar.gz\" ]; then if [ -s \"$t/keepc\" ]; then tr '\\0' '\\n' < \"$t/keepc\" | tar -x -z -f \"$t/untracked.tar.gz\" --anchored --no-wildcards -X -; else tar -x -z -f \"$t/untracked.tar.gz\"; fi; elif [ -f \"$t/untracked.tar\" ]; then if [ -s \"$t/keepc\" ]; then tr '\\0' '\\n' < \"$t/keepc\" | tar -x -f \"$t/untracked.tar\" --anchored --no-wildcards -X -; else tar -x -f \"$t/untracked.tar\"; fi; fi\n")
	}
	return b.String()
}

// stashRemoteMsg and stashDiscardMsg name the stash --stash-machine and
// --discard-machine make of the machine's changes (DECISIONS I-618).
const (
	stashRemoteMsg  = "repose sync --stash-machine"
	stashDiscardMsg = "repose sync --discard-machine"
	// stashCopyMsg and stashKeepMsg name the stash the overlap menu
	// makes of the machine's copy of the overlapping files: `l` leaves
	// it there, `m` puts it back and drops it (DECISIONS I-1100).
	stashCopyMsg = "repose sync: the machine's copy"
	stashKeepMsg = "repose sync: kept for the machine"
)

// stashAllScript stashes every change in the checkout, untracked files
// included, under msg, when it has a commit to stash against and
// anything to stash. report prints "#stashed <files> <stash commit>" for
// the summary: the superproject's count, every untracked file on its own.
func stashAllScript(msg string, report bool) string {
	s := fmt.Sprintf(`if git rev-parse -q --verify HEAD >/dev/null; then
  repose_sn=$(repose_git status --porcelain -uall --ignore-submodules=none | grep -c '' || true)
  if [ "$repose_sn" -gt 0 ]; then
    repose_git stash push -q -u -m %s
`, shQuote(msg))
	if report {
		// A short id of digits alone reads as stash@{N} to `git stash
		// apply`, so that one is printed whole.
		s += "    repose_sh=$(git rev-parse --short 'stash@{0}' 2>/dev/null || true)\n" +
			"    case $repose_sh in *[a-f]*) ;; *) repose_sh=$(git rev-parse 'stash@{0}' 2>/dev/null || true) ;; esac\n" +
			"    printf '#stashed %s %s\\n' \"$repose_sn\" \"$repose_sh\"\n"
	}
	return s + "  fi\nfi\n"
}

// mergeMessage is the subject of the merge commit a sync makes on the
// guest's branch (I-574).
func mergeMessage(branch string) string {
	return "Merge the laptop's " + branch + " (repose sync)"
}

// applyCarryJoinHere marks where an apply that runs the carry in the
// background waits for it (I-743).
const applyCarryJoinHere = "# repose: carry joined\n"

// applyCarryHere marks where syncGuest puts the carry and the clearing of
// the sync key: after the overlap check, before the checkout is touched.
const applyCarryHere = "# repose: carry and key\n"

// syncBusy is the apply's stderr when the guest's checkout has a merge,
// rebase, cherry-pick, revert, am or bisect in progress; "#busy <state>"
// follows (I-573).
const syncBusy = "repose: the machine's checkout is in the middle of a git operation"

// syncConflict is the apply's stderr when commits on the machine's
// branch changed a file the laptop's work changes too, since the last
// sync; "#conflict <path>" lines follow, none when the merge could not
// be made for another reason (no identity to make it with). Nothing has
// been touched (I-1974).
const syncConflict = "repose: the machine's commits change files this sync writes"

// syncMoved is the apply's stderr when the guest's branch moved between
// the sync's decision and its checkout: an agent committed in that
// instant, and the sync stops rather than move the branch off it.
const syncMoved = "repose: the machine's branch moved during the sync"

// conflictError is the refusal for syncConflict: exit 6, the files, and
// the one way out, which is a merge on the laptop. git merges over no
// uncommitted change to a file the merge writes, so the way out starts
// with a commit or a stash (I-1974).
func conflictError(stderr, branch string) error {
	files := overlapFiles(stderr, "#conflict ")
	sort.Strings(files)
	theirs, merge := "the machine's "+branch, "`git fetch repose && git merge repose/"+branch+"`"
	if branch == "" {
		theirs, merge = "the machine's branch", "`git fetch repose` and merge the machine's branch"
	}
	var b strings.Builder
	if len(files) == 0 {
		_, _ = fmt.Fprintf(&b, "Not synced: you need to merge %s here first.\n", theirs)
	} else {
		_, _ = fmt.Fprintf(&b, "Not synced: you and %s both changed %s since the last sync:\n", theirs, plural(len(files), "1 file", fmt.Sprintf("%d files", len(files))))
		for i, f := range files {
			if i == dirtyListMax && len(files) > dirtyListMax+1 {
				_, _ = fmt.Fprintf(&b, "  and %d more\n", len(files)-dirtyListMax)
				break
			}
			_, _ = fmt.Fprintf(&b, "  %s\n", f)
		}
	}
	_, _ = fmt.Fprintf(&b, "Commit or stash your changes, run %s, then sync again.", merge)
	return &exitError{code: ExitDirtyRemoteTree, msg: b.String()}
}

// busyError is the refusal for syncBusy: exit 6, the state in one line.
func busyError(stderr string, opts SyncOptions) error {
	state := "git operation"
	for _, l := range strings.Split(stderr, "\n") {
		if s, ok := strings.CutPrefix(l, "#busy "); ok && s != "" {
			state = "git " + strings.TrimSpace(s)
		}
	}
	stash := ""
	if opts.StashRemote {
		stash = ", which `--stash-machine` can't keep"
	}
	return exitf(ExitDirtyRemoteTree, "Not synced: the machine's checkout is in the middle of a %s%s. Finish or abort it there, or run `repose sync --discard-machine` to end it and move the machine's changes to its git stash.", state, stash)
}

// syncOverlap is the apply's stderr when the guest changed paths this
// sync writes; each such path follows on its own line after "#overlap ".
const syncOverlap = "repose: the machine changed files this sync writes"

// overlapFiles reads the paths the apply named after syncOverlap with
// this prefix: "#overlap " for every overlapping path, "#overlapsub "
// for the ones that are checked-out submodules (I-1100).
func overlapFiles(stderr, prefix string) []string {
	var files []string
	for _, l := range strings.Split(stderr, "\n") {
		if f, ok := strings.CutPrefix(l, prefix); ok && f != "" {
			files = append(files, f)
		}
	}
	return files
}

// syncGuardFns are the apply's overlap check and its record of what the
// sync left (I-573). They need bash (read with an empty delimiter) and
// gawk (NUL records), which the base has: repose_awk calls gawk by name,
// so an awk earlier on the user's PATH (busybox, mawk) is not used.
// repose_busy prints the git operation in progress in the checkout
// (merge, rebase, am, cherry-pick, revert, bisect) and fails when there
// is none; repose_unbusy ends any of them where HEAD is, for
// --discard-machine. repose_with_ident runs a command with the identity
// in $t/ident (the laptop's user.name and user.email) as its author and
// committer. repose_guestcount prints how many of the checkout's changed
// files (every untracked file on its own) are not the last sync's own,
// for the probe. $t is the unpacked payload, whose `paths` lists,
// NUL-separated, every path the laptop's own work writes: both sides of
// its staged and unstaged diffs, its untracked files and its bundled
// submodules.
//
// repose_hash names a path's content: the blob git would commit for a
// file (its filters applied, so eol conversion and git-lfs compare with
// a committed copy), the link target for a symlink, the fingerprint of a checked-out submodule (its
// HEAD and its `git add -A` tree), "-" for nothing there, "?" for
// anything else, which never matches.
//
// .git/repose-synced-paths is the record: the HEAD the last apply left,
// then "@laptop\0<id>\0" naming the checkout that sent it ($t/laptop;
// an older CLI wrote none, and hashed bytes as they are, which
// repose_rawis accepts for such a record), then "<hash>\0<path>\0" for
// each of that sync's paths as it left them,
// and "k:<hash>\0<path>\0" for each path where it kept the machine's
// commit over the laptop's unchanged copy (<hash> is the laptop's).
// repose_own prints, NUL-separated, the ones still exactly so: the last
// sync's own changes, not the guest's, whatever HEAD did since (an
// agent's commit of another file leaves them the laptop's, I-1976). The
// HEAD the record starts with is no longer compared; it stays for an
// older CLI reading the file.
//
// repose_guard TARGET takes the paths the checkout to TARGET (a commit)
// changes, plus the laptop's paths, and the guest's dirty and
// untracked files (every file, -uall; a rename counts at both paths). A
// guest path that is the last sync's own goes to $t/ownd for the stash.
// Any other that equals a written path, sits under one, or holds one
// below it is an overlap: all of them are printed after syncOverlap on
// stderr and the apply exits 3 before anything is touched. The rest are
// the guest's own changes elsewhere, kept, and counted as #guestkept.
// An overlap whose content is already the laptop's new content ($t/lhash)
// is not one: it goes to $t/ownd as well (I-1976).
//
// The commit side (I-1974): repose_recorded prints the record without its
// HEAD and its id, and prints nothing when repose_recmine says another
// checkout wrote it; repose_rechash then prints nothing either. repose_treehash TREEISH names each NUL path on stdin as it is in
// TREEISH, the way repose_hash names a file, and repose_rechash names it
// in the record's HEAD (the commit the last sync left), or prints
// nothing when that is no commit. No decision here reads the working
// tree: the guard owns that. repose_mergecommit CUR LAPTOP MSG prints a
// merge commit of the two: git's merge, except for a recorded path both
// sides' commits changed against the merge base. There CUR's version
// that is the last sync's content gives way to LAPTOP's; so does one
// CUR's commits left as the last sync found it, when LAPTOP committed
// what that sync wrote over it; LAPTOP's version that is the last
// sync's content, or the laptop copy a sync kept the machine's commit
// over ("k:<hash>"), gives way to CUR's. A conflict it cannot settle
// goes to $t/conflict and it fails. repose_overcommits BASE TARGET CUR
// checks the laptop's paths the commits BASE..TARGET change: TARGET's
// version is the last sync's, the laptop's new content, or the one the
// last sync wrote over, and the path goes to $t/rewind; the laptop's
// copy has not changed since the last sync, and the path goes to
// $t/keepc (with its laptop hash in $t/keeph) and out of $t/paths: the
// machine's commit stands and the diffs and the untracked tar leave it
// alone; otherwise it goes to $t/conflict. repose_rewind BASE lays the
// rewound paths back to BASE before the diffs, and repose_unstage_rewound
// gives the ones the laptop did not stage ($t/staged) the target's
// version in the index again. repose_keep_detached TARGET gives a
// detached HEAD's commit a branch, kept-<short commit> (the laptop's
// fetch files it under repose/), when no branch and not TARGET contains
// it, listing the name in the git dir's repose-kept, and
// repose_prune_kept TARGET deletes the listed branches TARGET contains
// (I-1978). repose_keptmachine prints "#keptmachine <path>" for each
// path where the machine's commit stands over the laptop's copy.
var syncGuardFns = `repose_awk() { if command -v gawk >/dev/null 2>&1; then gawk "$@"; else awk "$@"; fi; }
repose_busy() {
  repose_gp() { [ -e "$(git rev-parse --git-path "$1")" ]; }
  if repose_gp MERGE_HEAD; then echo merge
  elif repose_gp rebase-merge; then echo rebase
  elif repose_gp rebase-apply/applying; then echo am
  elif repose_gp rebase-apply; then echo rebase
  elif repose_gp CHERRY_PICK_HEAD; then echo cherry-pick
  elif repose_gp REVERT_HEAD; then echo revert
  elif repose_gp sequencer; then echo cherry-pick
  elif repose_gp BISECT_LOG; then echo bisect
  else return 1
  fi
}
repose_unbusy() {
  git rebase --quit >/dev/null 2>&1 || true
  git am --quit >/dev/null 2>&1 || true
  git cherry-pick --quit >/dev/null 2>&1 || true
  git revert --quit >/dev/null 2>&1 || true
  if [ -e "$(git rev-parse --git-path BISECT_LOG)" ]; then git bisect reset HEAD >/dev/null 2>&1 || true; fi
}
repose_with_ident() {
  (
    if [ -f "$t/ident" ]; then
      { IFS= read -r repose_n || true; IFS= read -r repose_m || true; } < "$t/ident"
      if [ -n "$repose_n" ]; then export GIT_AUTHOR_NAME="$repose_n" GIT_COMMITTER_NAME="$repose_n"; fi
      if [ -n "$repose_m" ]; then export GIT_AUTHOR_EMAIL="$repose_m" GIT_COMMITTER_EMAIL="$repose_m"; fi
    fi
    "$@"
  )
}
repose_guestcount() {
  repose_d=$(mktemp -d)
  repose_git status --porcelain=v1 -z -uall --ignore-submodules=none > "$repose_d/st"
  repose_own > "$repose_d/own"
  repose_awk -v RS='\0' '
    FILENAME == ARGV[1] { if ($0 != "") own[$0] = 1; next }
    {
      if (orig) { orig = 0; p = $0 } else { if ($0 == "") next; xy = substr($0, 1, 2); p = substr($0, 4); if (xy ~ /[RC]/) orig = 1 }
      sub(/\/$/, "", p)
      if (!(p in own)) n++
    }
    END { print n + 0 }' "$repose_d/own" "$repose_d/st"
  rm -rf "$repose_d"
}
repose_hash() {
  if [ -e "$1/.git" ]; then (cd "./$1" && repose_fp1)
  elif [ -L "$1" ]; then printf 'l:%s\n' "$(readlink -- "$1")"
  elif [ -f "$1" ]; then git $repose_c hash-object -- "$1" 2>/dev/null || echo '?'
  elif [ -e "$1" ]; then echo '?'
  else echo -
  fi
}
repose_rawis() { [ -f "$2" ] && [ ! -L "$2" ] && [ "$1" = "$(git hash-object --no-filters -- "$2" 2>/dev/null)" ]; }
repose_own() {
  [ -s "$repose_synced-paths" ] || return 0
  {
    IFS= read -r -d '' h || return 0
    repose_old=yes
    while IFS= read -r -d '' h && IFS= read -r -d '' p; do
      if [ "$h" = @laptop ]; then repose_old=; continue; fi
      case $h in '?'|failed|*' failed'|k:*) continue ;; esac
      if [ "$h" = "$(repose_hash "$p")" ] || { [ -n "$repose_old" ] && repose_rawis "$h" "$p"; }; then printf '%s\0' "$p"; fi
    done
  } < "$repose_synced-paths"
}
repose_guard() {
  : > "$t/w"
  if [ -f "$t/paths" ]; then cat "$t/paths" >> "$t/w"; fi
  if git rev-parse -q --verify HEAD >/dev/null; then
    git diff --name-only -z --no-renames --ignore-submodules=none HEAD "$1" -- >> "$t/w"
  else
    git ls-tree -r -z --name-only "$1" >> "$t/w"
  fi
  repose_git status --porcelain=v1 -z -uall --ignore-submodules=none > "$t/st"
  repose_own > "$t/own"
  : > "$t/ownd"; : > "$t/kept"; : > "$t/overlap"
  repose_awk -v RS='\0' -v ownd="$t/ownd" -v kept="$t/kept" -v overlap="$t/overlap" '
    FILENAME == ARGV[1] { if ($0 == "") next; w[$0] = 1; n = split($0, a, "/"); d = a[1]; for (i = 2; i <= n; i++) { wd[d] = 1; d = d "/" a[i] } next }
    FILENAME == ARGV[2] { if ($0 != "") own[$0] = 1; next }
    {
      if (orig) { orig = 0; p = $0 } else { if ($0 == "") next; xy = substr($0, 1, 2); p = substr($0, 4); if (xy ~ /[RC]/) orig = 1 }
      sub(/\/$/, "", p)
      if (p in own) { printf "%s%c", p, 0 > ownd; next }
      hit = (p in w) || (p in wd)
      n = split(p, a, "/"); d = a[1]
      for (i = 2; i <= n && !hit; i++) { if (d in w) hit = 1; d = d "/" a[i] }
      if (hit) printf "%s%c", p, 0 > overlap; else printf "%s\n", p > kept
    }' "$t/w" "$t/own" "$t/st"
  if [ -s "$t/overlap" ] && [ -s "$t/lhash" ]; then
    repose_awk -v RS='\0' '
      FILENAME == ARGV[1] { if (FNR % 2) h = $0; else lh[$0] = h; next }
      { if ($0 != "") printf "%s%c%s%c", (($0 in lh) ? lh[$0] : "?"), 0, $0, 0 }' "$t/lhash" "$t/overlap" > "$t/ovh"
    : > "$t/overlap"
    while IFS= read -r -d '' repose_h && IFS= read -r -d '' repose_p; do
      if [ "$repose_h" != '?' ] && [ "$repose_h" = "$(repose_hash "$repose_p")" ]; then printf '%s\0' "$repose_p" >> "$t/ownd"; else printf '%s\0' "$repose_p" >> "$t/overlap"; fi
    done < "$t/ovh"
  fi
  if [ -s "$t/overlap" ]; then
    : > "$t/pick"; : > "$t/left"
    if [ -s "$t/chosen" ]; then
      repose_awk -v RS='\0' -v pick="$t/pick" -v left="$t/left" '
        FILENAME == ARGV[1] { if ($0 != "") c[$0] = 1; next }
        { if ($0 == "") next; if ($0 in c) printf "%s%c", $0, 0 > pick; else printf "%s%c", $0, 0 > left }
      ' "$t/chosen" "$t/overlap"
    else
      cp "$t/overlap" "$t/left"
    fi
    if [ -s "$t/left" ]; then
      {
        echo '` + syncOverlap + `'
        while IFS= read -r -d '' repose_p; do
          if [ -e "$repose_p/.git" ]; then printf '#overlapsub %s\n' "$repose_p"; fi
        done < "$t/overlap"
        tr '\0' '\n' < "$t/overlap" | sed 's/^/#overlap /'
      } >&2
      exit 3
    fi
  fi
  if [ -s "$t/kept" ]; then printf '#guestkept %s\n' "$(grep -c '' "$t/kept")"; fi
}
repose_stash_pick() {
  [ -s "$t/pick" ] || return 0
  repose_was=$(git rev-parse -q --verify 'stash@{0}' || true)
  while IFS= read -r -d '' repose_p; do
    if [ -e "$repose_p/.git" ]; then (cd "./$repose_p" && repose_git stash push -q -u -m "$1") || exit 1; fi
  done < "$t/pick"
  GIT_LITERAL_PATHSPECS=1 git $repose_c stash push -q -u -m "$1" --pathspec-from-file="$t/pick" --pathspec-file-nul
  repose_pick_stash=$(git rev-parse -q --verify 'stash@{0}' || true)
  if [ -z "$repose_pick_stash" ] || [ "$repose_pick_stash" = "$repose_was" ]; then
    repose_pick_stash=
    return 0
  fi
  repose_sh=$(git rev-parse --short "$repose_pick_stash")
  case $repose_sh in *[a-f]*) ;; *) repose_sh=$repose_pick_stash ;; esac
  printf '#stashedcopy %s %s\n' "$(repose_awk -v RS='\0' '$0 != "" { n++ } END { print n + 0 }' "$t/pick")" "$repose_sh"
}
repose_drop_pick_paths() { repose_drop_paths "$t/pick"; }
repose_drop_paths() {
  [ -s "$1" ] || return 0
  [ -f "$t/paths" ] || return 0
  repose_awk -v RS='\0' '
    FILENAME == ARGV[1] { if ($0 != "") drop[$0] = 1; next }
    { if ($0 == "" || ($0 in drop)) next; printf "%s%c", $0, 0 }' "$1" "$t/paths" > "$t/paths.keep"
  mv "$t/paths.keep" "$t/paths"
}
repose_restore_pick() {
  [ -n "${repose_pick_stash:-}" ] || return 0
  repose_u=
  if git rev-parse -q --verify "$repose_pick_stash^3" >/dev/null 2>&1; then repose_u=yes; fi
  while IFS= read -r -d '' repose_p; do
    if [ -n "$repose_u" ] && git cat-file -e "$repose_pick_stash^3:$repose_p" 2>/dev/null; then
      GIT_LITERAL_PATHSPECS=1 git restore --source="$repose_pick_stash^3" --worktree --ignore-unmerged -- "$repose_p"
    elif git cat-file -e "$repose_pick_stash:$repose_p" 2>/dev/null; then
      GIT_LITERAL_PATHSPECS=1 git restore --source="$repose_pick_stash" --worktree --ignore-unmerged -- "$repose_p"
    else
      rm -rf -- "./$repose_p"
    fi
  done < "$t/pick"
  repose_drop=
  while IFS=' ' read -r repose_ref repose_sha; do
    if [ "$repose_sha" = "$repose_pick_stash" ]; then repose_drop=$repose_ref; fi
  done <<EOF
$(git stash list --format='%gd %H')
EOF
  if [ -n "$repose_drop" ]; then git stash drop -q "$repose_drop"; fi
}
repose_stash_own() {
  [ -s "$t/ownd" ] || return 0
  while IFS= read -r -d '' p; do
    if [ -e "$p/.git" ]; then (cd "./$p" && repose_git stash push -q -u -m 'repose run: last sync') || exit 1; fi
  done < "$t/ownd"
  GIT_LITERAL_PATHSPECS=1 git $repose_c stash push -q -u -m 'repose run: last sync' --pathspec-from-file="$t/ownd" --pathspec-file-nul
  echo '#stashedsync'
` + pruneSyncStashes + `}
repose_recmine() {
  [ -s "$t/laptop" ] || return 0
  [ -s "$repose_synced-paths" ] || return 0
  repose_ri=
  { IFS= read -r -d '' repose_rh && IFS= read -r -d '' repose_rk && IFS= read -r -d '' repose_ri; } < "$repose_synced-paths" || return 0
  [ "$repose_rk" = @laptop ] || return 0
  [ "$repose_ri" = "$(cat "$t/laptop")" ]
}
repose_recorded() {
  [ -s "$repose_synced-paths" ] || return 0
  repose_recmine || return 0
  {
    IFS= read -r -d '' repose_rh || return 0
    repose_old=yes
    while IFS= read -r -d '' repose_h && IFS= read -r -d '' repose_p; do
      if [ "$repose_h" = @laptop ]; then repose_old=; continue; fi
      if [ -n "$repose_old" ] && repose_rawis "$repose_h" "$repose_p"; then repose_h=$(repose_hash "$repose_p"); fi
      printf '%s\0%s\0' "$repose_h" "$repose_p"
    done
  } < "$repose_synced-paths"
}
repose_treehash() {
  repose_th=$(mktemp -d)
  cat > "$repose_th/p"
  : > "$repose_th/e"
  if [ -s "$repose_th/p" ]; then GIT_LITERAL_PATHSPECS=1 xargs -0 git ls-tree -z "$1" -- < "$repose_th/p" > "$repose_th/e"; fi
  repose_awk -v RS='\0' '
    FILENAME == ARGV[1] {
      i = index($0, "\t"); if (!i) next
      split(substr($0, 1, i - 1), m, " "); p = substr($0, i + 1)
      if (m[1] == "100644" || m[1] == "100755") h[p] = m[3]; else if (m[1] == "120000") h[p] = "L" m[3]; else h[p] = "?"
      next
    }
    { if ($0 != "") printf "%s%c%s%c", (($0 in h) ? h[$0] : "-"), 0, $0, 0 }' "$repose_th/e" "$repose_th/p" > "$repose_th/h"
  while IFS= read -r -d '' repose_h && IFS= read -r -d '' repose_p; do
    case $repose_h in L*) repose_h="l:$(git cat-file blob "${repose_h#L}")" ;; esac
    printf '%s\0%s\0' "$repose_h" "$repose_p"
  done < "$repose_th/h"
  rm -rf "$repose_th"
}
repose_rechash() {
  repose_rhc=
  if repose_recmine && [ -s "$repose_synced-paths" ] && IFS= read -r -d '' repose_rhc < "$repose_synced-paths" && repose_rhc=$(git rev-parse -q --verify "$repose_rhc^{commit}" 2>/dev/null); then
    repose_treehash "$repose_rhc"
  else
    cat > /dev/null
  fi
}
repose_mergecommit() {
  repose_rc=0
  git merge-tree --write-tree -z --name-only --no-messages "$1" "$2" > "$t/mt" 2>/dev/null || repose_rc=$?
  [ "$repose_rc" -le 1 ] || return 1
  repose_tree=$(repose_awk -v RS='\0' 'NR == 1 { print; exit }' "$t/mt")
  [ -n "$repose_tree" ] || return 1
  repose_awk -v RS='\0' 'NR > 1 && $0 != "" { printf "%s%c", $0, 0 }' "$t/mt" > "$t/mconf"
  repose_recorded > "$t/rec"
  repose_awk -v RS='\0' 'NR % 2 == 0 && $0 != "" { printf "%s%c", $0, 0 }' "$t/rec" > "$t/recp"
  repose_mb=$(git merge-base "$1" "$2" 2>/dev/null || true)
  repose_treehash "$1" < "$t/recp" > "$t/hc"
  repose_treehash "$2" < "$t/recp" > "$t/hl"
  if [ -n "$repose_mb" ]; then repose_treehash "$repose_mb" < "$t/recp" > "$t/hb"; else : > "$t/hb"; fi
  repose_rechash < "$t/recp" > "$t/hs"
  : > "$t/takec"; : > "$t/takel"
  repose_awk -v RS='\0' -v takec="$t/takec" -v takel="$t/takel" -v conflict="$t/conflict" '
    FILENAME == ARGV[1] { if (FNR % 2) h = $0; else r[$0] = h; next }
    FILENAME == ARGV[2] { if (FNR % 2) h = $0; else c[$0] = h; next }
    FILENAME == ARGV[3] { if (FNR % 2) h = $0; else l[$0] = h; next }
    FILENAME == ARGV[4] { if (FNR % 2) h = $0; else b[$0] = h; next }
    FILENAME == ARGV[5] { if (FNR % 2) h = $0; else s[$0] = h; next }
    { if ($0 != "") conf[$0] = 1 }
    END {
      for (p in r) {
        rp = r[p]
        if (rp == "?" || rp == "failed" || rp ~ / failed$/) continue
        if (!(p in c) || !(p in l) || c[p] == b[p] || l[p] == b[p] || c[p] == l[p]) continue
        if (substr(rp, 1, 2) == "k:") {
          if (l[p] == substr(rp, 3) && c[p] != "?") { printf "%s%c", p, 0 > takec; done[p] = 1 }
        } else if ((p in s) && s[p] == c[p]) {
          if (l[p] == rp && l[p] != "?") { printf "%s%c", p, 0 > takel; done[p] = 1 }
        } else if (c[p] == rp && l[p] != "?") { printf "%s%c", p, 0 > takel; done[p] = 1 }
        else if (l[p] == rp && c[p] != "?") { printf "%s%c", p, 0 > takec; done[p] = 1 }
      }
      for (p in conf) if (!(p in done)) printf "%s%c", p, 0 > conflict
    }' "$t/rec" "$t/hc" "$t/hl" "$t/hb" "$t/hs" "$t/mconf"
  [ ! -s "$t/conflict" ] || return 1
  if [ -s "$t/takec" ] || [ -s "$t/takel" ]; then
    rm -f "$t/mi"
    GIT_INDEX_FILE="$t/mi" git read-tree "$repose_tree" || return 1
    for repose_side in "c $1" "l $2"; do
      repose_tl="$t/take${repose_side%% *}"
      [ -s "$repose_tl" ] || continue
      GIT_LITERAL_PATHSPECS=1 xargs -0 git ls-tree -z "${repose_side#* }" -- < "$repose_tl" > "$t/te" || return 1
      repose_awk -v RS='\0' 'FILENAME == ARGV[1] { i = index($0, "\t"); if (i) have[substr($0, i + 1)] = 1; next } { if ($0 != "" && !($0 in have)) printf "%s%c", $0, 0 }' "$t/te" "$repose_tl" > "$t/tg"
      if [ -s "$t/tg" ]; then GIT_INDEX_FILE="$t/mi" git update-index -z --force-remove --stdin < "$t/tg" || return 1; fi
      if [ -s "$t/te" ]; then GIT_INDEX_FILE="$t/mi" git update-index -z --index-info < "$t/te" || return 1; fi
    done
    repose_tree=$(GIT_INDEX_FILE="$t/mi" git write-tree) || return 1
  fi
  repose_with_ident git $repose_c commit-tree --no-gpg-sign "$repose_tree" -p "$1" -p "$2" -m "$3"
}
repose_overcommits() {
  : > "$t/rewind"; : > "$t/keepc"; : > "$t/keeph"
  [ -s "$t/paths" ] || return 0
  [ "$1" != "$2" ] || return 0
  git diff --name-only -z --no-renames "$1" "$2" -- > "$t/agent"
  [ -s "$t/agent" ] || return 0
  : > "$t/hit"; : > "$t/oc"
  repose_awk -v RS='\0' -v hit="$t/hit" -v oc="$t/oc" '
    FILENAME == ARGV[1] { if ($0 == "") next; a[$0] = 1; n = split($0, s, "/"); d = s[1]; for (i = 2; i <= n; i++) { ad[d] = 1; d = d "/" s[i] } next }
    {
      if ($0 == "") next
      if ($0 in a) { printf "%s%c", $0, 0 > hit; next }
      f = ($0 in ad); n = split($0, s, "/"); d = s[1]
      for (i = 2; i <= n && !f; i++) { if (d in a) f = 1; d = d "/" s[i] }
      if (f) printf "%s%c", $0, 0 > oc
    }' "$t/agent" "$t/paths"
  if [ -s "$t/hit" ]; then
    repose_treehash "$2" < "$t/hit" > "$t/ht"
    repose_rechash < "$t/hit" > "$t/hs"
    repose_recorded > "$t/rec"
    [ -f "$t/lhash" ] || : > "$t/lhash"
    repose_awk -v RS='\0' -v rewind="$t/rewind" -v oc="$t/oc" -v keepc="$t/keepc" -v keeph="$t/keeph" '
      FILENAME == ARGV[1] { if (FNR % 2) h = $0; else r[$0] = h; next }
      FILENAME == ARGV[2] { if (FNR % 2) h = $0; else lh[$0] = h; next }
      FILENAME == ARGV[3] { if (FNR % 2) h = $0; else s[$0] = h; next }
      FNR % 2 { h = $0; next }
      {
        p = $0
        if (p == "") next
        rp = (p in r) ? r[p] : "?"
        if (rp == "failed" || rp ~ / failed$/) rp = "?"
        lp = (p in lh) ? lh[p] : "?"
        kept = (substr(rp, 1, 2) == "k:")
        if (h != "?" && ((!kept && rp == h) || lp == h)) printf "%s%c", p, 0 > rewind
        else if (!kept && rp != "?" && (p in s) && s[p] == h) printf "%s%c", p, 0 > rewind
        else if (lp != "?" && rp != "?" && (kept ? substr(rp, 3) : rp) == lp) { printf "%s%c", p, 0 > keepc; printf "%s%c%s%c", lp, 0, p, 0 > keeph }
        else printf "%s%c", p, 0 >> oc
      }' "$t/rec" "$t/lhash" "$t/hs" "$t/ht"
  fi
  cat "$t/oc" >> "$t/conflict"
  repose_drop_paths "$t/keepc"
}
repose_rewind() {
  [ -s "$t/rewind" ] || return 0
  [ -f "$t/staged" ] || : > "$t/staged"
  repose_treehash "$1" < "$t/rewind" > "$t/rwh"
  : > "$t/rwin"; : > "$t/rwrm"
  repose_awk -v RS='\0' -v rwin="$t/rwin" -v rwrm="$t/rwrm" '
    FILENAME == ARGV[1] { if ($0 != "") st[$0] = 1; next }
    FNR % 2 { h = $0; next }
    { if ($0 == "") next; if (h != "-") printf "%s%c", $0, 0 > rwin; else if ($0 in st) printf "%s%c", $0, 0 > rwrm }' "$t/staged" "$t/rwh"
  if [ -s "$t/rwin" ]; then GIT_LITERAL_PATHSPECS=1 xargs -0 git $repose_c checkout -q "$1" -- < "$t/rwin"; fi
  if [ -s "$t/rwrm" ]; then GIT_LITERAL_PATHSPECS=1 xargs -0 git $repose_c rm -q -f --ignore-unmatch -- < "$t/rwrm"; fi
}
repose_unstage_rewound() {
  [ -s "$t/rwin" ] || return 0
  repose_awk -v RS='\0' '
    FILENAME == ARGV[1] { if ($0 != "") st[$0] = 1; next }
    { if ($0 != "" && !($0 in st)) printf "%s%c", $0, 0 }' "$t/staged" "$t/rwin" > "$t/rwun"
  if [ -s "$t/rwun" ]; then GIT_LITERAL_PATHSPECS=1 xargs -0 git $repose_c reset -q -- < "$t/rwun" >/dev/null 2>&1 || true; fi
}
repose_keptmachine() {
  for repose_f in "$t/takec" "$t/keepc"; do
    if [ -s "$repose_f" ]; then repose_awk -v RS='\0' '$0 != "" && $0 !~ /\n/ { print "#keptmachine " $0 }' "$repose_f"; fi
  done
}
repose_prune_kept() {
  repose_kl=$(git rev-parse --git-path repose-kept)
  [ -s "$repose_kl" ] || return 0
  : > "$repose_kl.new"
  while IFS= read -r repose_kb; do
    repose_o=$(git rev-parse -q --verify "refs/heads/$repose_kb") || continue
    if git merge-base --is-ancestor "$repose_o" "$1" && [ "$(git symbolic-ref -q HEAD || true)" != "refs/heads/$repose_kb" ]; then
      git update-ref -d "refs/heads/$repose_kb" "$repose_o" 2>/dev/null || printf '%s\n' "$repose_kb" >> "$repose_kl.new"
    else
      printf '%s\n' "$repose_kb" >> "$repose_kl.new"
    fi
  done < "$repose_kl"
  mv "$repose_kl.new" "$repose_kl"
}
repose_keep_detached() {
  git symbolic-ref -q HEAD >/dev/null && return 0
  repose_h=$(git rev-parse -q --verify HEAD) || return 0
  [ -z "$(git for-each-ref --contains "$repose_h" --count=1 --format=x refs/heads)" ] || return 0
  ! git merge-base --is-ancestor "$repose_h" "$1" || return 0
  repose_kb="kept-$(git rev-parse --short "$repose_h")"
  git update-ref "refs/heads/$repose_kb" "$repose_h" "" 2>/dev/null || { repose_kb="kept-$repose_h"; git update-ref "refs/heads/$repose_kb" "$repose_h"; }
  printf '%s\n' "$repose_kb" >> "$(git rev-parse --git-path repose-kept)"
  printf '#keptbranch %s\n' "$repose_kb"
}
`

// inEverySub runs cmd in each checked-out submodule of the guest's
// checkout, nested ones included, before the superproject's own: a stash
// or reset there does not reach into them (submodule.recurse=false).
func inEverySub(cmd string) string {
	return "repose_sublist | while IFS= read -r repose_p; do (cd \"$repose_p\" || exit 1; " + strings.TrimRight(cmd, "\n") + "\n) || exit 1; done\n"
}

// syncStashKeep is how many "repose run: last sync" stashes the guest
// keeps; one is made per run from a dirty laptop tree (I-210).
const syncStashKeep = 10

// pruneSyncStashes drops every "repose run: last sync" stash past the
// newest syncStashKeep, oldest first so the indices of the ones still to
// drop do not move. It matches the whole subject git records for
// `stash push -m` ("On <branch>: <message>", a branch name has no colon),
// so the user's stashes and --stash-machine's and --discard-machine's are never
// touched. Each is dropped only while its index still names the commit
// listed: a stash an agent pushes meanwhile shifts every index, and then
// nothing more is dropped this time.
var pruneSyncStashes = fmt.Sprintf(`n=0
drop=""
while IFS=' ' read -r ref sha subj; do
  case $subj in
    "On "*": repose run: last sync")
      br=${subj#On }; br=${br%%": repose run: last sync"}
      case $br in *:*) continue ;; esac
      n=$((n+1))
      [ "$n" -gt %d ] && drop="$ref=$sha $drop"
      ;;
  esac
done <<EOF
$(git stash list --format='%%gd %%H %%gs')
EOF
for d in $drop; do
  ref=${d%%%%=*}; sha=${d#*=}
  [ "$(git rev-parse -q --verify "$ref" 2>/dev/null)" = "$sha" ] || break
  git stash drop -q "$ref"
done
`, syncStashKeep)

// recordSyncedScript ends the apply. When the sync left the tree dirty
// with nothing but its own work (the laptop's diff, its untracked files),
// the fingerprint of that state is stored in the checkout's .git for the
// next probe (I-210); a clean tree needs none, and neither does one where
// the guest's own changes were kept, which are not the sync's (I-573).
// The per-path record (syncGuardFns) is written either way.
//
// keepMachine is the overlap menu's `m` (DECISIONS I-1100): the machine's
// copy of the picked paths goes back over the sync's right after this,
// so those paths leave the record. If they stayed, their hash would
// match the machine's copy and the next sync would take the agent's work
// for the last sync's own and stash it without asking. The whole-tree
// fingerprint goes for the same reason: the tree this apply leaves is
// not the one it wrote.
func recordSyncedScriptFor(keepMachine bool) string {
	if !keepMachine {
		return recordSyncedScript
	}
	return "repose_drop_pick_paths\nrepose_keptcopy=yes\n" + recordSyncedScript + "repose_restore_pick\n"
}

const recordSyncedScript = `if [ -s "$t/kept" ] || [ -n "${repose_keptcopy:-}" ]; then
  rm -f "$repose_synced"
elif [ -n "$(repose_dirty | head -n 1)" ]; then
  fp=$(repose_fp)
  if [ "$fp" = failed ]; then rm -f "$repose_synced"; else printf '%s\n' "$fp" > "$repose_synced"; fi
else
  rm -f "$repose_synced"
fi
{
  printf '%s\0' "$(git rev-parse -q --verify HEAD || echo none)"
  if [ -s "$t/laptop" ]; then printf '@laptop\0%s\0' "$(cat "$t/laptop")"; fi
  if [ -f "$t/paths" ]; then
    while IFS= read -r -d '' p; do printf '%s\0%s\0' "$(repose_hash "$p")" "$p"; done < "$t/paths"
  fi
  if [ -s "$t/keeph" ]; then
    while IFS= read -r -d '' h && IFS= read -r -d '' p; do printf 'k:%s\0%s\0' "$h" "$p"; done < "$t/keeph"
  fi
} > "$repose_synced-paths"
`

// originURLFor is guestd's rule for the origin it sets (internal/guestd/
// project originURL, I-107): the api's normalised "host/owner/repo"
// becomes the SSH clone URL "git@host:owner/repo.git".
func originURLFor(remote string) string {
	remote = strings.TrimSpace(remote)
	if remote == "" {
		return ""
	}
	if strings.Contains(remote, "://") || strings.HasPrefix(remote, "git@") {
		return remote
	}
	host, path, ok := strings.Cut(remote, "/")
	if !ok || host == "" || path == "" {
		return ""
	}
	return "git@" + host + ":" + strings.TrimSuffix(path, ".git") + ".git"
}

// maxRootsChecked bounds the root commits refuseUnrelated asks about.
const maxRootsChecked = 50

// refuseUnrelated is the cross-repository refusal (I-603) for checkouts
// that have no origin to compare (I-631): when the laptop knows none of
// the machine's commits, it asks the machine for the laptop's root
// commits, and a checkout that has none of them is another repository's.
// Unknown tips alone are the usual case of an agent's new commits on a
// project with no remote, so they only lead to the question. A shallow
// repository on either side has no true roots and is not refused, nor
// is a machine that does not answer: the sync goes on as before.
func refuseUnrelated(ctx context.Context, t sshTarget, localRepoDir, slug string, probe guestProbe, firstOnly bool) error {
	if len(probe.tips) == 0 {
		return nil
	}
	if known, err := commitsKnownLocally(localRepoDir, probe.tips); err != nil || len(known) > 0 {
		return nil
	}
	if s, err := gitCmd(localRepoDir, "rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(s) != "false" {
		return nil
	}
	out, err := gitCmd(localRepoDir, "rev-list", "--max-parents=0", "HEAD")
	if err != nil {
		return nil
	}
	roots := strings.Fields(out)
	if len(roots) == 0 {
		return nil
	}
	if len(roots) > maxRootsChecked {
		roots = roots[:maxRootsChecked]
	}
	quoted := make([]string, len(roots))
	for i, r := range roots {
		quoted[i] = shQuote(r)
	}
	script := checkoutVar(slug, t.Checkout) + `cd "$repose_co" || exit 0
[ "$(git rev-parse --is-shallow-repository 2>/dev/null)" = false ] || { echo '#related'; exit 0; }
for r in ` + strings.Join(quoted, " ") + `; do git cat-file -e "$r^{commit}" 2>/dev/null && { echo '#related'; exit 0; }; done
echo '#unrelated'
`
	reply, err := runSSH(ctx, t, script, nil)
	if err != nil || !strings.Contains(string(reply), "#unrelated") {
		return nil
	}
	return exitf(ExitUsage, "%s's checkout shares no commit with this one. `repose attach %s` gets you onto it; another name makes a new machine here.", slug, slug)
}

// commitsKnownLocally filters the guest's tips to the ones this checkout
// has as commits (or tags), the only ones `--not` can use.
func commitsKnownLocally(dir string, tips []string) ([]string, error) {
	if len(tips) == 0 {
		return nil, nil
	}
	out, err := gitCmdStdin(dir, strings.Join(tips, "\n")+"\n", "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return nil, err
	}
	var known []string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && (f[1] == "commit" || f[1] == "tag") {
			known = append(known, f[0])
		}
	}
	return known, nil
}

// gitCmdStdin is gitCmd with stdin, for the --stdin forms that keep long
// rev lists off the command line.
func gitCmdStdin(dir, stdin string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s", msg)
	}
	return out.String(), nil
}

// maxUntrackedBytes caps what one sync sends of untracked files in total:
// past it the rest is skipped with a warning naming the biggest
// directories, rather than packing gigabytes into memory (owner's run on
// 2026-09-23, a pnpm tree under an un-ignored cms/node_modules).
const maxUntrackedBytes = 500 << 20

// defaultSkipDirs are directories that never travel, wherever they sit in
// the tree and whether or not .gitignore mentions them: dependency trees
// and build caches the guest recreates itself (an install there is
// faster than shipping them, and they are full of symlinks and
// platform-specific binaries that would be wrong in the guest anyway).
var defaultSkipDirs = map[string]bool{
	"node_modules": true, ".pnpm-store": true, "bower_components": true,
	".venv": true, "venv": true, "__pycache__": true, ".mypy_cache": true, ".pytest_cache": true, ".ruff_cache": true, ".tox": true,
	".turbo": true, ".next": true, ".nuxt": true, ".svelte-kit": true, ".parcel-cache": true, ".angular": true,
	".gradle": true, ".terraform": true, ".direnv": true,
}

// skippedDir is the shortest leading directory of f that is a default
// skip ("cms/node_modules" for "cms/node_modules/.pnpm/x/y"), or "".
func skippedDir(f string) string {
	parts := strings.Split(filepath.ToSlash(f), "/")
	for i, part := range parts[:len(parts)-1] {
		if defaultSkipDirs[part] {
			return strings.Join(parts[:i+1], "/")
		}
	}
	return ""
}

// filterUntracked drops default-skipped directories (named once each in
// skippedDirs), anything sync.exclude matches, files over the size cap
// (named in skippedBig), and everything past the total cap (skippedCap
// counts them). Directories and anything that is not a regular file or
// a symlink are dropped silently; symlinks are kept and travel as links.
func filterUntracked(root string, files, exclude []string) (kept, skippedBig, skippedDirs []string, skippedCap int, err error) {
	seenDir := map[string]bool{}
	var total int64
	for _, f := range files {
		if d := skippedDir(f); d != "" {
			if !seenDir[d] {
				seenDir[d] = true
				skippedDirs = append(skippedDirs, d)
			}
			continue
		}
		if matchesAny(exclude, f) {
			continue
		}
		info, statErr := os.Lstat(filepath.Join(root, f))
		if statErr != nil {
			continue // gone between listing and syncing; nothing to send
		}
		mode := info.Mode()
		if mode&os.ModeSymlink == 0 && !mode.IsRegular() {
			continue
		}
		if mode.IsRegular() && info.Size() > maxSyncFileBytes {
			skippedBig = append(skippedBig, f)
			continue
		}
		if total+info.Size() > maxUntrackedBytes {
			skippedCap++
			continue
		}
		total += info.Size()
		kept = append(kept, f)
	}
	return kept, skippedBig, skippedDirs, skippedCap, nil
}

// matchesAny reports whether a sync.exclude pattern matches the path, its
// base name, or any leading directory of it (so "dist" and "web/dist"
// both exclude everything under web/dist).
func matchesAny(patterns []string, path string) bool {
	path = filepath.ToSlash(path)
	parts := strings.Split(path, "/")
	for _, p := range patterns {
		p = strings.TrimSuffix(filepath.ToSlash(p), "/")
		if ok, _ := filepath.Match(p, path); ok {
			return true
		}
		if ok, _ := filepath.Match(p, parts[len(parts)-1]); ok {
			return true
		}
		for i := range parts[:len(parts)-1] {
			if ok, _ := filepath.Match(p, parts[i]); ok {
				return true
			}
			if ok, _ := filepath.Match(p, strings.Join(parts[:i+1], "/")); ok {
				return true
			}
		}
	}
	return false
}

// tarFiles packs the files filterUntracked kept. A symlink travels as a
// symlink (pnpm's node_modules is made of them, and reading one that
// points at a directory as a file is what failed the owner's sync); a
// file that turned into something else since the listing is skipped.
func tarFiles(root string, files []string) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range files {
		path := filepath.Join(root, f)
		info, err := os.Lstat(path)
		if err != nil {
			continue
		}
		name := filepath.ToSlash(f)
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				continue
			}
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: filepath.ToSlash(target), Mode: 0o777, ModTime: info.ModTime()}); err != nil {
				return nil, err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			continue // unreadable (permissions, a race): one file must not sink the whole sync
		}
		hdr := &tar.Header{Name: name, Mode: int64(info.Mode().Perm()), Size: int64(len(b)), ModTime: info.ModTime()}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(b); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func tarAddBytes(tw *tar.Writer, name string, b []byte) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(b))}); err != nil {
		return err
	}
	_, err := tw.Write(b)
	return err
}

func tarAddFile(tw *tar.Writer, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: info.Size()}); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

func (s *SyncSummary) String() string {
	if s.GuestAhead {
		return guestAheadLine(s)
	}
	line := fmt.Sprintf("Synced: %d modified, %d untracked", s.Modified, s.Untracked)
	switch {
	case s.EnvFiles == 1:
		line += ", 1 env file"
	case s.EnvFiles > 1:
		line += fmt.Sprintf(", %d env files", s.EnvFiles)
	}
	switch {
	case s.Commits == 1:
		line += " (1 new commit)"
	case s.Commits > 1:
		line += fmt.Sprintf(" (%d new commits)", s.Commits)
	}
	if s.Merged {
		line += ", merged with the machine's " + s.Branch
	}
	if s.ClonedFrom != "" {
		line += ", history cloned from " + s.ClonedFrom
	}
	switch {
	case s.GuestKept == 1:
		line += "; kept the machine's changes to 1 file"
	case s.GuestKept > 1:
		line += fmt.Sprintf("; kept the machine's changes to %d files", s.GuestKept)
	}
	if s.KeptCopy > 0 {
		line += fmt.Sprintf("; kept the machine's copy of %s", plural(s.KeptCopy, "1 file", fmt.Sprintf("%d files", s.KeptCopy)))
	}
	if s.StashedCopy > 0 {
		line += fmt.Sprintf("; stashed the machine's copy of %s (git stash %s)", plural(s.StashedCopy, "1 file", fmt.Sprintf("%d files", s.StashedCopy)), s.CopyStashRef)
	}
	if s.StashedFiles > 0 {
		line += fmt.Sprintf("; stashed the machine's changes to %s (git stash %s)", plural(s.StashedFiles, "1 file", fmt.Sprintf("%d files", s.StashedFiles)), s.StashRef)
	}
	if s.StashedLastSync {
		line += "; the last sync's changes stashed on the machine"
	}
	if s.Unchanged {
		line += "; the machine already had them"
	}
	return line
}

// Warnings are the stderr lines that go with the summary.
func (s *SyncSummary) Warnings() []string {
	var w []string
	for _, f := range s.SubFailed {
		p, why, _ := strings.Cut(f, "\t")
		w = append(w, fmt.Sprintf("Submodule %s is empty on the machine: it is a shallow clone on your laptop, so the machine fetched it itself, and that failed (%s).", p, why))
	}
	for _, p := range s.SubNotSent {
		w = append(w, fmt.Sprintf("Your changes inside submodule %s were not sent: it is a shallow clone on your laptop. Run `git -C %s fetch --unshallow` to send them next time.", p, p))
	}
	if s.CloneFailed != "" {
		w = append(w, fmt.Sprintf("The machine could not clone from GitHub (%s), so the history was sent from your laptop instead.", s.CloneFailed))
	}
	for _, f := range s.SubCloneFailed {
		p, why, _ := strings.Cut(f, "\t")
		w = append(w, fmt.Sprintf("The machine could not fetch submodule %s from GitHub (%s), so its history was sent from your laptop instead.", p, why))
	}
	for _, k := range s.EnvKept {
		w = append(w, fmt.Sprintf("Kept the machine's %s: it is newer than the laptop's.", k))
	}
	switch {
	case s.EnvRemoved == 1:
		w = append(w, "Removed the .env file an earlier repose run copied to the machine: repose secrets choose has env off.")
	case s.EnvRemoved > 1:
		w = append(w, fmt.Sprintf("Removed the %d .env files an earlier repose run copied to the machine: repose secrets choose has env off.", s.EnvRemoved))
	}
	if len(s.EnvLeft) > 0 {
		w = append(w, fmt.Sprintf("Left %s on the machine: it changed there since it was copied.", strings.Join(s.EnvLeft, ", ")))
	}
	if n := len(s.KeptMachine); n > 0 {
		names := append([]string(nil), s.KeptMachine...)
		sort.Strings(names)
		if n > dirtyListMax+1 {
			names = append(names[:dirtyListMax], fmt.Sprintf("and %d more", n-dirtyListMax))
		}
		if n == 1 {
			w = append(w, fmt.Sprintf("You had not changed %s since the last sync, so the machine keeps the agent's commit of it. `git fetch repose` brings it here.", names[0]))
		} else {
			w = append(w, fmt.Sprintf("You had not changed %d files since the last sync, so the machine keeps the agent's commits of them: %s. `git fetch repose` brings them here.", n, strings.Join(names, ", ")))
		}
	}
	if s.KeptBranch != "" {
		w = append(w, fmt.Sprintf("Commits on the machine that were on no branch are on its branch %s now. `git fetch repose` brings them here.", s.KeptBranch))
	}
	for _, f := range s.SkippedBig {
		w = append(w, fmt.Sprintf("Skipped %s: over 100 MB.", f))
	}
	if len(s.SkippedDirs) > 0 {
		w = append(w, fmt.Sprintf("Not sent: %s (dependencies and caches).", strings.Join(s.SkippedDirs, ", ")))
	}
	if s.SkippedCap > 0 {
		w = append(w, fmt.Sprintf("Skipped %d untracked files past the 500 MB limit for one sync. Commit what matters, or add large directories to .gitignore or `sync.exclude`.", s.SkippedCap))
	}
	return w
}

// guestAheadLine is a sync's whole report when the laptop had nothing
// new and the machine moved on since the last sync (I-248): its commits
// the laptop lacks and its uncommitted files, each counted on its own
// (DECISIONS I-618), after the .env files this sync still copied (I-753).
func guestAheadLine(s *SyncSummary) string {
	var parts []string
	switch n := s.GuestCommitCount; {
	case !s.GuestCommits || n == 0:
	case n < 0:
		parts = append(parts, "commits"+onBranch(s.GuestBranch)+" your laptop doesn't have")
	default:
		parts = append(parts, plural(n, "1 commit", fmt.Sprintf("%d commits", n))+onBranch(s.GuestBranch)+" your laptop doesn't have")
	}
	if s.GuestFiles > 0 {
		parts = append(parts, "uncommitted changes to "+plural(s.GuestFiles, "1 file", fmt.Sprintf("%d files", s.GuestFiles)))
	}
	env := ""
	switch {
	case s.EnvFiles == 1:
		env = "Copied 1 env file. "
	case s.EnvFiles > 1:
		env = fmt.Sprintf("Copied %d env files. ", s.EnvFiles)
	}
	if len(parts) == 0 {
		if env != "" {
			return strings.TrimSpace(env)
		}
		// Only the last sync's own changes are left, or commits the
		// laptop fetched already: nothing the laptop lacks.
		return nothingNewLine
	}
	if env != "" {
		return env + "The machine has " + strings.Join(parts, ", and ") + "."
	}
	return "Nothing new to sync. The machine has " + strings.Join(parts, ", and ") + "."
}

func onBranch(b string) string {
	if b == "" {
		return ""
	}
	return " on " + b
}

// nothingNewLine is a sync's whole report when the machine already has
// exactly what the laptop would send.
const nothingNewLine = "Nothing new to sync: the machine already has this checkout."
