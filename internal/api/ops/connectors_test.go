package ops_test

import (
	"testing"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/ops"
	cn "github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// A Restore carries the connector set (DECISIONS I-1860), and the grants
// of the old guest end at the restore while a standing grant is issued
// for the new one (critic cr-cn-api finding 10).
func TestRestoreCarriesTheConnectorSet(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("cnres")
	p := h.CreateRunning(u, "cnres")
	pid := p.ID
	if _, err := h.Connectors.Connect(h.Ctx, u.ID, connectors.ConnectInput{Kind: "coolify", Inputs: map[string]string{"url": "https://dash.example.com"}, Token: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Connectors.Issue(h.Ctx, connectors.IssueInput{UserID: u.ID, Name: "coolify", ProjectID: pid, Via: cn.ViaDashboard}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Connectors.SetStanding(h.Ctx, u.ID, "coolify", []connectors.Standing{{ProjectID: pid, Scope: "full", MaxDurationS: 3600}}); err != nil {
		t.Fatal(err)
	}
	h.WaitIdle(pid)
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindStop, ProjectID: &pid, Phases: ops.PlanStop()}))
	if op.State != "done" || op.SnapshotID == nil {
		t.Fatalf("stop: %+v", op.Error)
	}
	sid := *op.SnapshotID
	rop := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindRestore, ProjectID: &pid, SnapshotID: &sid, Phases: ops.PlanRestore(h.Project(pid), true, true)}))
	if rop.State != "done" {
		t.Fatalf("restore: %+v", rop.Error)
	}
	var restore *hostdv1.Restore
	for _, c := range h.Fake.Commands() {
		if r := c.GetRestore(); r != nil {
			restore = r
		}
	}
	if restore == nil || len(restore.Connectors) != 1 || restore.Connectors[0].Name != "coolify" || restore.Connectors[0].Grant != cn.GrantNone {
		t.Fatalf("Restore connectors: %+v", restore)
	}
	t.Logf("Restore carried %d connector(s): %s grant=%s", len(restore.Connectors), restore.Connectors[0].Name, restore.Connectors[0].Grant)
	// The engine reports the restore done before its connectors hook
	// issues the new guest's standing grant, so the grant is waited for.
	var gs []connectors.GrantView
	h.WaitFor("the new guest's standing grant", func() bool {
		var err error
		if gs, err = h.Connectors.ProjectGrants(h.Ctx, u.ID, pid); err != nil {
			t.Fatal(err)
		}
		live, ended := 0, 0
		for _, g := range gs {
			if g.State == "ended" {
				ended++
			} else if g.GuestID == h.Project(pid).GuestID.String() && g.GrantedVia == cn.ViaStanding {
				live++
			}
		}
		return live == 1 && ended == 1
	})
}
