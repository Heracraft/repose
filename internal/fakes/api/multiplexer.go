package api

import "github.com/heracraft/repose/internal/multiplexer"

// The multiplexer field and its base gate (DECISIONS I-502,
// docs/interfaces/api.md "The base gate"). Base versions here are the
// fake's date strings, so "older" compares them as strings; the real api
// compares base_versions.released_at.

// SetHerdrMinBase sets the first base version with herdr. Empty, the
// default as in the real api until the release that ships it, refuses
// every request for herdr with needs "".
func (f *Fake) SetHerdrMinBase(version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.herdrMinBase = version
}

// SetHeadlessMinBase sets the first base version whose guestd runs a
// headless trigger (I-1941). Empty, the default as in the real api until
// the release that ships it, refuses every `headless: true`.
func (f *Fake) SetHeadlessMinBase(version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headlessMinBase = version
}

// SetBaseVersion sets the base a project runs, as a base bump or a hold
// would, so a test can put a project behind the gate.
func (f *Fake) SetBaseVersion(projectID, version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.projects[projectID]; ok {
		p.BaseVersion = version
	}
}

// herdrGate is the api's: base is the version the machine would run, ""
// meaning the newest (a create) for a POST and none for a PATCH.
func (f *Fake) herdrGate(slug, base string, emptyIsNewest bool) *apiError {
	return baseGate("herdr", f.herdrMinBase, slug, base, emptyIsNewest)
}

// headlessGate is the api's for a headless trigger (I-1941); base ""
// counts as older than any base.
func (f *Fake) headlessGate(slug, base string) *apiError {
	return baseGate("a headless trigger", f.headlessMinBase, slug, base, false)
}

// baseGate refuses what, as the message names it, on a base older than
// needs; an empty needs refuses on every base.
func baseGate(what, needs, slug, base string, emptyIsNewest bool) *apiError {
	if base == "" && emptyIsNewest {
		base = baseVersion
	}
	var bv any
	if base != "" {
		bv = base
	}
	detail := map[string]any{"reason": "base_update_needed", "base_version": bv, "needs": needs}
	switch {
	case needs == "":
		return errf("conflict", "%s is not available yet.", what).withDetail(detail)
	case base == "":
		return errf("conflict", "%s has no base yet; %s needs %s or newer.", slug, what, needs).withDetail(detail)
	case base < needs:
		return errf("conflict", "%s runs base %s; %s needs %s or newer.", slug, base, what, needs).withDetail(detail)
	}
	return nil
}

func checkMultiplexer(v string) *apiError {
	if !multiplexer.Valid(v) {
		return invalid("multiplexer must be tmux or herdr")
	}
	return nil
}

// copyMultiplexer gives a restore as new the source's base, as
// the real api's insertRestored does, and the source's multiplexer, or
// tmux when the gate would refuse herdr on that base.
func (f *Fake) copyMultiplexer(src, dst *project) {
	dst.BaseVersion = src.BaseVersion
	if n := len(dst.revisions); n > 0 {
		dst.revisions[n-1].BaseVersion = src.BaseVersion
	}
	m := multiplexer.Normalize(src.Multiplexer)
	if m == multiplexer.Herdr && f.herdrGate(dst.Slug, dst.BaseVersion, true) != nil {
		m = multiplexer.Tmux
	}
	dst.Multiplexer = m
}
