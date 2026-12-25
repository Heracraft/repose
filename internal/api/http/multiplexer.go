package httpapi

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"sync/atomic"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/multiplexer"
)

// herdrMinBase is the first base version that carries herdr, its units
// and the guestd that starts them (DECISIONS I-501..I-503). While it is
// empty, or names no row of base_versions, the api refuses every request
// for herdr (docs/interfaces/api.md, "The base gate"). The conductor sets
// it in the release that ships the CLI side (workstream 16, section 2).
const herdrMinBase = "2026.10.07"

// headlessMinBase is the first base version whose guestd runs a headless
// trigger (DECISIONS I-1941); an older guestd ignores the field and
// would open an interactive window. While it is empty, or names no row
// of base_versions, the api refuses `headless: true` (docs/interfaces/
// api.md, "The base gate"). The conductor sets it in the release that
// ships the guest side.
const headlessMinBase = "2026.12.05.1"

// herdrMin and headlessMin hold the consts above, replaceable by tests
// (export_test.go).
var herdrMin, headlessMin atomic.Pointer[string]

func init() {
	h, hl := herdrMinBase, headlessMinBase
	herdrMin.Store(&h)
	headlessMin.Store(&hl)
}

// checkMultiplexer answers 400 invalid for a value outside
// multiplexer.Names.
func checkMultiplexer(v string) error {
	if !multiplexer.Valid(v) {
		return errf("invalid", "multiplexer must be tmux or herdr")
	}
	return nil
}

// herdrGate refuses herdr on a machine whose base predates it (I-502).
// tmux is never gated; the caller checks the value first.
func herdrGate(ctx context.Context, q store.Querier, slug string, base *string, nilIsNewest bool) error {
	return baseGate(ctx, q, "herdr", *herdrMin.Load(), slug, base, nilIsNewest)
}

// headlessGate refuses a headless trigger on a machine whose base
// predates it (I-1941). Turning headless off is never gated; the caller
// checks the value first. A machine with a core layer is asked for the word
// and not for its base (I-2689).
func headlessGate(ctx context.Context, q store.Querier, id uuid.UUID, slug string, base *string) error {
	if has, _, err := store.LayerHas(ctx, q, id, "headless_trigger"); err != nil || has {
		return err
	}
	return baseGate(ctx, q, "a headless trigger", *headlessMin.Load(), slug, base, false)
}

// baseGate refuses what (a feature, as the message names it) on a
// machine whose base is older than needs: 409 conflict, detail.reason =
// base_update_needed. An empty needs, or one that names no row of
// base_versions, refuses on every base. base is the version the machine
// would run; nil means the newest published base when nilIsNewest (a
// create or a restore as new, whose build takes the newest), and older
// than any base otherwise (a project that has never been built).
func baseGate(ctx context.Context, q store.Querier, what, needs, slug string, base *string, nilIsNewest bool) error {
	if needs == "" {
		return gateError(what, slug, base, "")
	}
	min, err := store.GetBase(ctx, q, needs)
	if errors.Is(err, db.ErrNotFound) {
		return gateError(what, slug, base, "")
	}
	if err != nil {
		return err
	}
	var have *store.BaseVersion
	switch {
	case base != nil:
		have, err = store.GetBase(ctx, q, *base)
	case nilIsNewest:
		have, err = store.LatestBase(ctx, q)
		if err == nil {
			base = &have.Version
		}
	default:
		err = db.ErrNotFound
	}
	if errors.Is(err, db.ErrNotFound) {
		// A version with no row, or no base at all, counts as older.
		return gateError(what, slug, base, needs)
	}
	if err != nil {
		return err
	}
	if have.ReleasedAt.Before(min.ReleasedAt) {
		return gateError(what, slug, base, needs)
	}
	return nil
}

func gateError(what, slug string, base *string, needs string) error {
	var bv any
	if base != nil {
		bv = *base
	}
	detail := map[string]any{"reason": "base_update_needed", "base_version": bv, "needs": needs}
	switch {
	case needs == "":
		return withDetail(errf("conflict", "%s is not available yet.", what), detail)
	case base == nil:
		return withDetail(errf("conflict", "%s has no base yet; %s needs %s or newer.", slug, what, needs), detail)
	default:
		return withDetail(errf("conflict", "%s runs base %s; %s needs %s or newer.", slug, *base, what, needs), detail)
	}
}

// copiedMultiplexer is the value a restore as a new project takes from
// its source: the source's, or tmux when herdr would be
// refused for the copy's base (api.md, "The base gate").
func copiedMultiplexer(ctx context.Context, q store.Querier, src *store.Project, slug string, base *string) (string, error) {
	m := multiplexer.Normalize(src.Multiplexer)
	if m != multiplexer.Herdr {
		return m, nil
	}
	err := herdrGate(ctx, q, slug, base, true)
	var e *Error
	if errors.As(err, &e) && e.Code == "conflict" {
		return multiplexer.Tmux, nil
	}
	if err != nil {
		return "", err
	}
	return m, nil
}
