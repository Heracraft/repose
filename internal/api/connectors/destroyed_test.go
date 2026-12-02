package connectors_test

// DECISIONS I-1884: a destroyed project keeps its name in a connector's
// grant history (it showed as the project's id), and its standing grant
// leaves the connector, so saving the others is not refused.

import (
	"testing"

	"github.com/heracraft/repose/internal/api/connectors"
)

func TestDestroyedProjectInGrantsAndStanding(t *testing.T) {
	e := newEnv(t)
	e.connectCoolify("coolify")
	if _, err := e.svc.SetStanding(e.ctx, e.user, "coolify", []connectors.Standing{{ProjectID: e.proj, Scope: "full", MaxDurationS: 3600}}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.OnStart(e.ctx, e.proj); err != nil {
		t.Fatal(err)
	}
	e.svc.OpFinished(e.ctx, "destroy", e.proj)
	e.exec("update projects set state = 'destroyed', destroyed_at = now() where id = $1", e.proj)

	gs, err := e.svc.Grants(e.ctx, e.user, "coolify")
	if err != nil || len(gs) != 1 {
		t.Fatalf("grants: %+v %v", gs, err)
	}
	if gs[0].State != "ended" || gs[0].Project != "web" {
		t.Fatalf("a destroyed project's grant: state %q, project %q; want ended, web", gs[0].State, gs[0].Project)
	}

	v, err := e.svc.Get(e.ctx, e.user, "coolify")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Standing) != 0 {
		t.Fatalf("a destroyed project's standing grant is still listed: %+v", v.Standing)
	}
	// The dashboard saves the list it was given.
	if _, err := e.svc.SetStanding(e.ctx, e.user, "coolify", v.Standing); err != nil {
		t.Fatalf("saving standing grants after a destroy: %v", err)
	}
}
