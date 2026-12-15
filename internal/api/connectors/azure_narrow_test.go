package connectors_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/questions"
	cn "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/fakes/entra"
)

type azureExtendEnv struct {
	*extendEnv
	entra  *entra.Fake
	viewer string
	editor string
	tenant string
}

func newAzureExtendEnv(t *testing.T) *azureExtendEnv {
	t.Helper()
	base := newExtendEnv(t)
	fe := entra.New(nil)
	fe.SetNow(base.now)
	t.Cleanup(fe.Close)
	base.svc.Entra = &connectors.HTTPEntra{Authority: fe.URL(), Now: base.now}
	base.exec("insert into base_versions (version, nix_rev, released_at) values ('2026.12.01', 'a', $1), ('2026.12.15', 'b', $2)",
		base.now().Add(-48*time.Hour), base.now().Add(-time.Hour))
	base.exec("update projects set base_version = '2026.12.15' where id = $1", base.proj)
	t.Cleanup(connectors.SetAzureRelayMinBase("2026.12.15"))
	return &azureExtendEnv{
		extendEnv: base,
		entra:     fe,
		tenant:    "aaaaaaaa-0000-0000-0000-000000000000",
		viewer:    "11111111-1111-1111-1111-111111111111",
		editor:    "22222222-2222-2222-2222-222222222222",
	}
}

func (e *azureExtendEnv) connectAzure(t *testing.T, withEditor bool) {
	t.Helper()
	inputs := map[string]string{
		"tenant_id":        e.tenant,
		"viewer_client_id": e.viewer,
	}
	if withEditor {
		inputs["editor_client_id"] = e.editor
	}
	if _, err := e.svc.Connect(e.ctx, e.user, connectors.ConnectInput{
		Kind: "azure", Name: "azure", Inputs: inputs,
	}); err != nil {
		t.Fatal(err)
	}
	st, err := e.svc.SetupFor(e.ctx, e.user, "azure")
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range st.Scopes {
		if sc.ClientID == "" {
			continue
		}
		var c entra.Credential
		if err := json.Unmarshal([]byte(sc.Credential), &c); err != nil {
			t.Fatal(err)
		}
		if err := e.entra.AddCredential(sc.ClientID, c); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := e.svc.Check(e.ctx, e.user, "azure"); err != nil || v.Status != "ok" {
		t.Fatalf("check azure: %+v (%v)", v, err)
	}
}

func (e *azureExtendEnv) lastEntraClientID(t *testing.T) string {
	t.Helper()
	calls := e.entra.Calls()
	if len(calls) == 0 {
		t.Fatal("no Entra calls recorded")
	}
	return calls[len(calls)-1].ClientID
}

func (e *azureExtendEnv) sealedChild(t *testing.T) cn.Child {
	t.Helper()
	ds, err := e.svc.ForGuest(e.ctx, e.proj)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.Name == "azure" {
			if len(d.Sealed) == 0 {
				t.Fatalf("azure delivery has no sealed child: %+v", d)
			}
			c, err := e.proxy.OpenChild(d.Sealed)
			if err != nil {
				t.Fatalf("open azure child: %v", err)
			}
			return c
		}
	}
	t.Fatal("no azure delivery")
	return cn.Child{}
}

// TestAzureNarrowAllSevenScenariosAndLifecycle exercises real Postgres 17
// grant resolution, Entra token exchange, sealed child delivery, refresh,
// failure classification, and all 7 widening/narrowing transitions (I-2338).
func TestAzureNarrowAllSevenScenariosAndLifecycle(t *testing.T) {
	// --- Scenario 1 & 2a: Incremental read widening + viewer->editor promotion ---
	e := newAzureExtendEnv(t)
	e.connectAzure(t, true)
	e.grant(t, "azure", "compute:read:my-rg", time.Hour)
	if cid := e.lastEntraClientID(t); cid != e.viewer {
		t.Fatalf("initial read used %q, want viewer %q", cid, e.viewer)
	}
	if ch := e.sealedChild(t); ch.Azure == nil || ch.Azure.Scope != "compute:read:my-rg" {
		t.Fatalf("sealed child scope = %+v", ch.Azure)
	}

	for _, step := range []struct {
		ask      string
		want     string
		clientID string
	}{
		{"cost:read,quotas:read", "compute:read:my-rg,cost:read,quotas:read", e.viewer},
		{"compute:edit:my-rg", "compute:edit:my-rg,cost:read,quotas:read", e.editor},
	} {
		ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "azure", step.ask, 0)
		if err != nil || ask.Unknown || ask.Scope != step.want {
			t.Fatalf("scenario 1/2 ask %q: got %+v (%v), want %q", step.ask, ask, err, step.want)
		}
		e.grant(t, "azure", ask.Scope, time.Hour)
		if cid := e.lastEntraClientID(t); cid != step.clientID {
			t.Fatalf("scenario 1/2 identity for %q = %q, want %q", ask.Scope, cid, step.clientID)
		}
		if ch := e.sealedChild(t); ch.Azure == nil || ch.Azure.Scope != step.want {
			t.Fatalf("sealed child after %q: %+v", step.ask, ch.Azure)
		}
	}

	// --- Scenario 2b: Viewer-only Azure connector refuses edit & widen-to-edit ---
	eVO := newAzureExtendEnv(t)
	eVO.connectAzure(t, false)
	if ask, err := eVO.svc.ResolveAsk(eVO.ctx, eVO.proj, "azure", "compute:edit:my-rg", 0); err != nil || !ask.Unknown || !strings.Contains(ask.Refused, "no editor scope set up") {
		t.Fatalf("scenario 2b direct edit on viewer-only: %+v (%v)", ask, err)
	}
	eVO.grant(t, "azure", "compute:read:my-rg", time.Hour)
	if ask, err := eVO.svc.ResolveAsk(eVO.ctx, eVO.proj, "azure", "storage:edit:my-rg", 0); err != nil || !ask.Unknown || !strings.Contains(ask.Refused, "no editor scope set up") {
		t.Fatalf("scenario 2b widen to edit on viewer-only: %+v (%v)", ask, err)
	}

	// --- Scenario 3: Resource-group widening & collapsing ---
	e.grant(t, "azure", "compute:read:rg-a", time.Hour)
	ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "azure", "compute:read:rg-b", 0)
	if err != nil || ask.Unknown || ask.Scope != "compute:read:rg-a,compute:read:rg-b" {
		t.Fatalf("scenario 3 sibling RGs: %+v (%v)", ask, err)
	}
	e.grant(t, "azure", ask.Scope, time.Hour)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "azure", "compute:read", 0)
	if err != nil || ask.Unknown || ask.Scope != "compute:read" {
		t.Fatalf("scenario 3 unscoped collapses RGs: %+v (%v)", ask, err)
	}
	// Case-insensitive RG upgrade read -> edit.
	e.grant(t, "azure", "compute:read:rg-a", time.Hour)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "azure", "compute:edit:RG-A", 0)
	if err != nil || ask.Unknown || ask.Scope != "compute:edit:rg-a" {
		t.Fatalf("scenario 3 RG read->edit upgrade: %+v (%v)", ask, err)
	}

	// --- Scenario 4: Narrowing (editor -> compute:read:my-rg demotes & revokes old seal) + AutoExtend ---
	e.grant(t, "azure", "editor", time.Hour)
	editorChild := e.sealedChild(t)
	if editorChild.Azure.Scope != "" {
		t.Fatalf("preset editor should have empty narrow scope, got %q", editorChild.Azure.Scope)
	}
	e.grant(t, "azure", "compute:read:my-rg", time.Hour)
	if cid := e.lastEntraClientID(t); cid != e.viewer {
		t.Fatalf("narrowing editor->compute:read:my-rg used %q, want viewer %q", cid, e.viewer)
	}
	// Verify previous editor seal was revoked immediately in connector_seals.
	var revokedCount int
	if err := e.pool.QueryRow(e.ctx, "select count(*) from connector_seals where sid = $1 and revoked_at is not null", editorChild.SID).Scan(&revokedCount); err != nil || revokedCount != 1 {
		t.Fatalf("old editor seal %s not revoked: count=%d err=%v", editorChild.SID, revokedCount, err)
	}

	// AutoExtend: viewer covers cost:read (auto), does NOT cover compute:edit:my-rg (asks);
	// editor covers rbac:read AND compute:edit:my-rg (auto).
	on := true
	if _, err := e.svc.Patch(e.ctx, e.user, "azure", connectors.PatchInput{AutoExtend: &on}); err != nil {
		t.Fatal(err)
	}
	e.grant(t, "azure", "viewer", time.Hour)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "azure", "cost:read", 2*3600)
	if err != nil || ask.Unknown || !ask.Auto || !ask.AutoExtend || ask.Scope != "cost:read" {
		t.Fatalf("scenario 4 viewer->cost:read AutoExtend = %+v (%v)", ask, err)
	}
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "azure", "compute:edit:my-rg", 2*3600)
	if err != nil || ask.Unknown || ask.Auto || ask.AutoExtend {
		t.Fatalf("scenario 4 viewer->compute:edit must NOT AutoExtend = %+v (%v)", ask, err)
	}
	e.grant(t, "azure", "editor", time.Hour)
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "azure", "rbac:read,compute:edit:my-rg", 2*3600)
	if err != nil || ask.Unknown || !ask.Auto || !ask.AutoExtend {
		t.Fatalf("scenario 4 editor->rbac:read,compute:edit AutoExtend = %+v (%v)", ask, err)
	}
	off := false
	if _, err := e.svc.Patch(e.ctx, e.user, "azure", connectors.PatchInput{AutoExtend: &off}); err != nil {
		t.Fatal(err)
	}

	// --- Scenario 5: Union overflow (>10 parts) cleanly refused preserving live grant ---
	sixReads := "advisor:read,billing:read,compute:read,consumption:read,cost:read,keyvault:read"
	e.grant(t, "azure", sixReads, time.Hour)
	fiveMore := "logs:read,monitor:read,network:read,policy:read,rbac:read"
	ask, err = e.svc.ResolveAsk(e.ctx, e.proj, "azure", fiveMore, 0)
	if err != nil || !ask.Unknown || !strings.Contains(ask.Refused, "10-part") || !strings.Contains(ask.Refused, sixReads) {
		t.Fatalf("scenario 5 >10-part overflow = %+v (%v)", ask, err)
	}
	if cur := e.live(t, "azure").scope; cur != sixReads {
		t.Fatalf("scenario 5 overflow altered live grant: %q", cur)
	}

	// --- Scenario 6: Deny preserves live grant; Revoke clears live grant & revokes seal ---
	e.grant(t, "azure", "cost:read", time.Hour)
	before := e.live(t, "azure")
	beforeChild := e.sealedChild(t)
	qid := e.ask(t, "azure", "compute:read:my-rg", time.Hour)
	if _, err := e.qs.Answer(e.ctx, &e.user, qid, questions.GrantNo, "dashboard"); err != nil {
		t.Fatal(err)
	}
	if after := e.live(t, "azure"); after.id != before.id || after.scope != "cost:read" {
		t.Fatalf("scenario 6 deny altered live grant: %+v -> %+v", before, after)
	}
	if err := e.svc.Revoke(e.ctx, e.user, e.proj, before.id); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(e.ctx, "select count(*) from connector_seals where sid = $1 and revoked_at is not null", beforeChild.SID).Scan(&revokedCount); err != nil || revokedCount != 1 {
		t.Fatalf("revoked grant seal %s not marked revoked", beforeChild.SID)
	}

	// --- Scenario 7: Token refresh in Tick + transient vs permanent Entra error classification ---
	e.grant(t, "azure", "compute:read:my-rg", 3*time.Hour)
	firstChild := e.sealedChild(t)
	// Advance 40 minutes: Entra token (~60 min) is within 25 min of expiry -> Tick must exchange a fresh token!
	e.advance(40 * time.Minute)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	refreshedChild := e.sealedChild(t)
	if refreshedChild.SID == firstChild.SID || refreshedChild.Azure.Token == firstChild.Azure.Token || refreshedChild.Azure.Scope != "compute:read:my-rg" {
		t.Fatalf("Tick did not refresh Azure token cleanly: first=%+v refreshed=%+v", firstChild.Azure, refreshedChild.Azure)
	}

	// Transient Entra 503 keeps grant pending WITHOUT marking connector broken!
	e.entra.SetFailStatus(503)
	gv, err := e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "azure", ProjectID: e.proj, Scope: "cost:read", DurationS: 3600, Via: cn.ViaCLI})
	if err != nil {
		t.Fatal(err)
	}
	if gv.State != cn.GrantPending || gv.PendingReason != "entra_unreachable" {
		t.Fatalf("transient 503 grant = %+v, want pending/entra_unreachable", gv)
	}
	if v, _ := e.svc.Get(e.ctx, e.user, "azure"); v.Status != cn.StatusOK {
		t.Fatalf("transient 503 must not break connector: status=%s", v.Status)
	}
	// Recover from transient outage on next Tick!
	e.entra.SetFailStatus(0)
	e.advance(time.Minute)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	if ch := e.sealedChild(t); ch.Azure == nil || ch.Azure.Scope != "cost:read" {
		t.Fatalf("recovery tick did not seal child: %+v", ch)
	}

	// Permanent Entra failure (federated credentials removed -> AADSTS700016) marks connector broken!
	e.entra.RemoveCredentials(e.viewer)
	gv, err = e.svc.Issue(e.ctx, connectors.IssueInput{UserID: e.user, Name: "azure", ProjectID: e.proj, Scope: "cost:read", DurationS: 3600, Via: cn.ViaCLI})
	if err != nil {
		t.Fatal(err)
	}
	if gv.State != cn.GrantPending || gv.PendingReason != cn.ErrConnectorBroken {
		t.Fatalf("permanent Entra refusal grant = %+v", gv)
	}
	if v, _ := e.svc.Get(e.ctx, e.user, "azure"); v.Status != cn.StatusBroken {
		t.Fatalf("permanent Entra refusal must mark connector broken: status=%s", v.Status)
	}

	// --- Scenario 8: Legacy 32-product delivery trim when host lacks FeatureWideProducts ---
	eTrim := newAzureExtendEnv(t)
	eTrim.connectAzure(t, true)
	eTrim.exec("update hosts set features = $2 where id = $1", eTrim.host, []string{cn.FeatureForward})
	ds, err := eTrim.svc.ForGuest(eTrim.ctx, eTrim.proj)
	if err != nil || len(ds) != 1 || len(ds[0].GetProducts()) != cn.LegacyMaxProducts {
		t.Fatalf("legacy host azure products = %d (%v), want %d", len(ds[0].GetProducts()), err, cn.LegacyMaxProducts)
	}
	eTrim.exec("update hosts set features = $2 where id = $1", eTrim.host, []string{cn.FeatureForward, cn.FeatureWideProducts})
	ds2, err := eTrim.svc.ForGuest(eTrim.ctx, eTrim.proj)
	if err != nil || len(ds2) != 1 || len(ds2[0].GetProducts()) != len(cn.Lookup(cn.KindAzure).Products) {
		t.Fatalf("wide host azure products = %d (%v), want %d", len(ds2[0].GetProducts()), err, len(cn.Lookup(cn.KindAzure).Products))
	}
}

// TestAzurePreUpgradeLiveGrantSealedOnTick verifies B3: a live Azure grant
// issued before AzureRelayMinBase rolled out (sealed_child IS NULL,
// pending_reason IS NULL) is exchanged at Entra, sealed, and pushed on the
// next Tick once the machine qualifies for relayed Azure.
func TestAzurePreUpgradeLiveGrantSealedOnTick(t *testing.T) {
	e := newAzureExtendEnv(t)
	e.connectAzure(t, true)
	e.grant(t, "azure", "viewer", 3*time.Hour)

	// Simulate a pre-upgrade live grant row with no sealed child and no pending reason.
	e.exec("update connector_grants set sealed_child = null, sealed_child_exp = null, pending_reason = null where project_id = $1 and ended_at is null", e.proj)
	callsBefore := len(e.entra.Calls())
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.entra.Calls()) <= callsBefore {
		t.Fatal("Tick did not exchange Entra token for pre-upgrade unsealed live Azure grant")
	}
	ch := e.sealedChild(t)
	if ch.Azure == nil || !strings.HasPrefix(ch.Azure.Token, "eyFAKE-") || ch.Azure.Scope != "" {
		t.Fatalf("sealed child after pre-upgrade tick = %+v", ch.Azure)
	}
}

// TestAzureRelayMinBaseRolloutAndNarrowRefusal verifies B4:
//   - Gate off ("") or old guest base or host without FeatureForward:
//     presets (viewer/editor) deliver legacy federation tokens and keep
//     refreshing on the 30-min federated tick, while narrow Azure scopes are
//     refused cleanly in both ResolveAsk and Issue (never falling back to a
//     raw federation token).
//   - Gate on + new guest base + FeatureForward: switches to sealed relay and
//     enables narrow Azure scopes.
func TestAzureRelayMinBaseRolloutAndNarrowRefusal(t *testing.T) {
	e := newAzureExtendEnv(t)
	e.connectAzure(t, true)

	assertLegacyPresetAndNarrowRefused := func(label string) {
		t.Helper()
		// Narrow ask is refused cleanly with an actionable base-update message.
		ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "azure", "compute:read:my-rg", 0)
		if err != nil || !ask.Unknown || !strings.Contains(ask.Refused, "base image") {
			t.Fatalf("%s ResolveAsk narrow = %+v (%v), want refused mentioning base image", label, ask, err)
		}
		// Direct Issue for a narrow scope is also refused (never falls back to federation token).
		if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{
			UserID: e.user, Name: "azure", ProjectID: e.proj, Scope: "compute:read:my-rg", DurationS: 3600, Via: cn.ViaCLI,
		}); err == nil {
			t.Fatalf("%s Issue narrow unexpectedly succeeded", label)
		}
		// Preset viewer works via legacy federation token file.
		if _, err := e.svc.Issue(e.ctx, connectors.IssueInput{
			UserID: e.user, Name: "azure", ProjectID: e.proj, Scope: "viewer", DurationS: 3 * 3600, Via: cn.ViaDashboard,
		}); err != nil {
			t.Fatalf("%s Issue preset viewer: %v", label, err)
		}
		ds, err := e.svc.ForGuest(e.ctx, e.proj)
		if err != nil || len(ds) != 1 {
			t.Fatalf("%s ForGuest: %d (%v)", label, len(ds), err)
		}
		d := ds[0]
		if d.GetRelayed() || len(d.GetSealed()) != 0 || len(d.GetProducts()) != 0 || d.GetGrant() != cn.GrantLive {
			t.Fatalf("%s legacy preset delivery = relayed=%v sealed=%d products=%d grant=%s",
				label, d.GetRelayed(), len(d.GetSealed()), len(d.GetProducts()), d.GetGrant())
		}
		tokFile := ""
		for _, f := range d.GetFiles() {
			if f.GetName() == cn.TokenFile {
				tokFile = string(f.GetValue())
			}
		}
		if tokFile == "" {
			t.Fatalf("%s legacy preset missing %s", label, cn.TokenFile)
		}
		hasFedEnv := false
		for _, ev := range d.GetEnv() {
			if ev.GetName() == "AZURE_FEDERATED_TOKEN_FILE" {
				hasFedEnv = true
			}
			if ev.GetName() == "IDENTITY_ENDPOINT" {
				t.Fatalf("%s legacy preset must not set IDENTITY_ENDPOINT", label)
			}
		}
		if !hasFedEnv {
			t.Fatalf("%s legacy preset missing AZURE_FEDERATED_TOKEN_FILE env", label)
		}
	}

	// 1. Gate off ("").
	restoreOff := connectors.SetAzureRelayMinBase("")
	assertLegacyPresetAndNarrowRefused("gate-off")
	// Advance 35 min and ensure legacy federated tick triggers a push for the un-sealed Azure grant.
	e.mu.Lock()
	pushesBefore := e.pushes[e.proj]
	e.mu.Unlock()
	e.advance(35 * time.Minute)
	if err := e.svc.Tick(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	pushesAfter := e.pushes[e.proj]
	e.mu.Unlock()
	if pushesAfter <= pushesBefore {
		t.Fatalf("legacy federated tick did not push stale un-sealed Azure grant: pushes %d -> %d", pushesBefore, pushesAfter)
	}
	restoreOff()

	// 2. Gate on ("2026.12.15"), but machine is on old base ("2026.12.01").
	e.exec("update projects set base_version = '2026.12.01' where id = $1", e.proj)
	assertLegacyPresetAndNarrowRefused("old-base")

	// 3. Gate on, new base ("2026.12.15"), but host lacks FeatureForward.
	e.exec("update projects set base_version = '2026.12.15' where id = $1", e.proj)
	e.exec("update hosts set features = '{}' where id = $1", e.host)
	assertLegacyPresetAndNarrowRefused("no-forward-host")

	// 4. Gate on, new base, host WITH FeatureForward: relayed + narrow scopes work!
	e.exec("update hosts set features = $2 where id = $1", e.host, []string{cn.FeatureForward, cn.FeatureWideProducts})
	ask, err := e.svc.ResolveAsk(e.ctx, e.proj, "azure", "compute:read:my-rg", 0)
	if err != nil || ask.Unknown || ask.Scope != "compute:read:my-rg" {
		t.Fatalf("upgraded machine ResolveAsk narrow = %+v (%v)", ask, err)
	}
	e.grant(t, "azure", "compute:read:my-rg", time.Hour)
	ch := e.sealedChild(t)
	if ch.Azure == nil || ch.Azure.Scope != "compute:read:my-rg" {
		t.Fatalf("upgraded machine sealed child = %+v", ch.Azure)
	}
}
