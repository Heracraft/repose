//go:build !desktopd

package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/multiplexer"
)

// Temporary machines (DECISIONS I-347..I-355): `repose run --temp` makes
// a project that the api destroys, with no snapshot, 24 hours (or the
// given lifetime) after it was made, and `repose keep` makes it a normal
// one. The CLI never caches one (no by_dir, no remote key) and never points
// the checkout's `repose` git remote at one.

const (
	tempDefault = 24 * time.Hour
	tempMin     = 10 * time.Minute
	tempMax     = 24 * time.Hour
)

// tempBare is the --temp flag's value when it is given without one
// (cobra's NoOptDefVal): the command then looks at its first argument for
// a duration, so `--temp 3h` works as well as `--temp=3h`.
const tempBare = "bare"

// parseTempDuration reads --temp's value: a duration as --since reads
// one (90m, 3h, 1h30m, 1d) from 10 minutes to 24 hours.
func parseTempDuration(s string) (time.Duration, error) {
	d, ok := sinceDuration(strings.TrimSpace(s))
	if !ok {
		return 0, fmt.Errorf("--temp takes a duration from 10m to 24h, such as 3h or 90m, got %q", s)
	}
	if d < tempMin || d > tempMax {
		return 0, fmt.Errorf("--temp must be from 10m to 24h, got %s", s)
	}
	return d, nil
}

// durationShape is a number and a unit, repeated: 3h, 90m, 1h30m, 1d.
// The units are the ones --temp and keep take (s, m, h, d, w), so a
// project named 2fa or 1password is a project (I-631); 1d is a duration.
var durationShape = regexp.MustCompile(`^[0-9]+[smhdw]([0-9]+[smhdw])*$`)

// looksLikeDuration is whether an argument after a bare --temp is its
// value rather than the PROJECT, and whether keep's one argument is
// DURATION (review C3).
func looksLikeDuration(s string) bool {
	return durationShape.MatchString(s)
}

// durationWordShape is a number and a unit spelled out: 3hr, 90mins,
// 2hours. None of them is a duration repose takes, and none of them is
// a plausible project name either, so after a bare --temp they are a
// misspelled duration and are refused (I-888). I-631 narrowed the
// units to s, m, h, d and w to keep `run 1password --temp` working,
// which turned `--temp 3hr` into a project named 3hr beside a prompt;
// the owner got a 24h machine called tmp-jaxr and no error.
var durationWordShape = regexp.MustCompile(`^[0-9]+(hr|hrs|hour|hours|min|mins|minute|minutes|sec|secs|second|seconds|day|days|wk|wks|week|weeks)$`)

// looksLikeDurationTypo is whether an argument after a bare --temp is a
// duration spelled with a word, which is refused rather than taken as
// the PROJECT. It must stay an allow-list of unit words: a pattern as
// loose as `[0-9]+[smhdw][a-z]+` would swallow the project 3dprint.
func looksLikeDurationTypo(s string) bool {
	return durationWordShape.MatchString(s)
}

// resolveTempFlag turns the --temp flag's raw value and the command's
// arguments into the lifetime, consuming a duration argument after a bare
// --temp. raw is "" when --temp was not given.
func resolveTempFlag(raw string, args []string) (time.Duration, []string, error) {
	switch raw {
	case "":
		return 0, args, nil
	case tempBare:
		// Flags and arguments interleave, so `run spike --temp 3h` has
		// the duration after the PROJECT.
		for i, a := range args {
			if looksLikeDuration(a) || looksLikeDurationTypo(a) {
				d, err := parseTempDuration(a)
				return d, append(slices.Clone(args[:i]), args[i+1:]...), err
			}
		}
		return tempDefault, args, nil
	}
	d, err := parseTempDuration(raw)
	return d, args, err
}

// tempName is `tmp-` and four lowercase base32 characters.
func tempName() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz234567"
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on the platforms repose ships for;
		// the time is still unlikely to repeat within a user's projects.
		n := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(n >> (8 * i))
		}
	}
	out := make([]byte, len(b))
	for i, c := range b {
		out[i] = alphabet[int(c)%len(alphabet)]
	}
	return "tmp-" + string(out)
}

// timeLeft renders how long a temporary machine has: minutes under an
// hour, else whole hours, rounded up so "destroyed in 1h" is never early
// (the api's temp_expiring notification says it the same way).
func timeLeft(d time.Duration) string {
	if d < time.Hour {
		m := int((d + time.Minute - 1) / time.Minute)
		if m < 1 {
			m = 1
		}
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh", int((d+time.Hour-1)/time.Hour))
}

// tempWhen is the part after "temporary: ", or "" for a project that is
// not temporary.
func tempWhen(p *Project, now time.Time) string {
	if p == nil || p.ExpiresAt == nil {
		return ""
	}
	left := p.ExpiresAt.Sub(now)
	if left <= 0 {
		return "its time is up, and it is destroyed once nobody is attached"
	}
	return "destroyed in " + timeLeft(left)
}

// tempLeft is the LEFT cell of `repose ls`: "5h", "40m", or "up" once
// the time has run out and the machine waits for nobody to be attached;
// "" for a project that is not temporary.
func tempLeft(p *Project, now time.Time) string {
	if p == nil || p.ExpiresAt == nil {
		return ""
	}
	left := p.ExpiresAt.Sub(now)
	if left <= 0 {
		return "up"
	}
	return timeLeft(left)
}

// tempLine is what run and attach print before they attach: "tmp-k3f9 is
// temporary: destroyed in 5h."
func tempLine(p *Project, now time.Time) string {
	w := tempWhen(p, now)
	if w == "" {
		return ""
	}
	return fmt.Sprintf("%s is temporary: %s.", p.Slug, w)
}

// createdLabel is the create phase's done line. It names herdr, and
// says nothing for tmux (I-502). It names the host when the machine is
// on one the account owns (host_name, I-1392): with several, which box
// took it is the one fact the user cannot otherwise see (I-1584). A
// machine on repose's servers, or one not placed yet, says nothing.
func createdLabel(p *Project, class string) string {
	// A machine on a host of the account's own has no size (I-1632), so
	// its class is not named.
	var notes []string
	if !unsized(p) {
		notes = append(notes, class)
	}
	if multiplexer.Normalize(p.Multiplexer) == multiplexer.Herdr {
		notes = append(notes, "herdr")
	}
	if p.ExpiresAt != nil {
		notes = append(notes, "temporary until "+p.ExpiresAt.Local().Format("Jan 2 15:04"))
	}
	slug := p.Slug
	if p.HostName != "" {
		slug += " on " + p.HostName
	}
	if len(notes) == 0 {
		return "Created " + slug
	}
	return fmt.Sprintf("Created %s (%s)", slug, strings.Join(notes, ", "))
}

// parseKeepDuration reads `repose keep PROJECT DURATION`: a Go duration
// within --temp's bounds, counted from now (I-612).
func parseKeepDuration(s string) (time.Duration, error) {
	d, ok := sinceDuration(strings.TrimSpace(s))
	if !ok || d < tempMin || d > tempMax {
		return 0, fmt.Errorf("keep takes a duration from 10m to 24h, such as 3h, got %q", s)
	}
	return d, nil
}

// extensionTaken reports whether the api's answer to a keep DURATION
// moved the expiry: an api that ignores expires_in_s answers with the
// old one. Asking for about the time it already has counts as taken.
func extensionTaken(old *time.Time, p *Project, want time.Time) bool {
	if p == nil || p.ExpiresAt == nil {
		return false
	}
	if old == nil || !p.ExpiresAt.Equal(*old) {
		return true
	}
	diff := want.Sub(*old)
	return diff < time.Minute && diff > -time.Minute
}

// KeepCmd implements `repose keep [PROJECT] [DURATION]`: with no
// duration a temporary project becomes a normal one (PATCH expires_at:
// null); with one it stays temporary and goes that long from now (PATCH
// expires_in_s, I-612). It keeps no remote.
func KeepCmd(ctx context.Context, e *Env, projectArg string, d time.Duration) error {
	project, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return err
	}
	if project.ExpiresAt == nil {
		_, _ = fmt.Fprintf(e.Out, "%s is not temporary.\n", project.Slug)
		return nil
	}
	var p *Project
	if d > 0 {
		p, err = e.Client.ExtendProject(ctx, project.ID, d)
	} else {
		p, err = e.Client.KeepProject(ctx, project.ID)
	}
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == "conflict" {
			return exitf(ExitGeneric, "%s is already being destroyed; it cannot be kept.", project.Slug)
		}
		return err
	}
	if d > 0 {
		if !extensionTaken(project.ExpiresAt, p, time.Now().Add(d)) {
			// An api from before I-612 ignores expires_in_s and answers
			// with the project as it was (I-631).
			return exitf(ExitGeneric, "The api did not take the new time for %s; it is still destroyed at %s. `repose keep %s` keeps it for good.", project.Slug, project.ExpiresAt.Local().Format("Jan 2 15:04"), project.Slug)
		}
		_, _ = fmt.Fprintf(e.Out, "%s is temporary until %s.\n", project.Slug, p.ExpiresAt.Local().Format("Jan 2 15:04"))
		return nil
	}
	_, _ = fmt.Fprintf(e.Out, "%s is no longer temporary.\n", project.Slug)
	return nil
}
