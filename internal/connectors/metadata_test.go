package connectors_test

import (
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestFillDeliveryMetadataAllBuiltKinds(t *testing.T) {
	for _, k := range connectors.Built() {
		def := connectors.Lookup(k)
		if def == nil {
			t.Fatalf("missing definition for %s", k)
		}
		d := &hostdv1.ConnectorDelivery{
			Name:        string(k),
			ConnectorId: "0193d000-0000-7000-8000-000000000001",
			Kind:        string(k),
			Transport:   string(def.Transport),
			Grant:       connectors.GrantNone,
			State:       connectors.StateOK,
		}
		if def.Transport == connectors.TransportDirect {
			d.DirectOrigin = "https://api.example.com"
			d.DirectHeader = "Authorization"
			d.DirectFormat = "Bearer %s"
		}
		connectors.FillDeliveryMetadata(d, def)
		if err := connectors.CheckDelivery(d); err != nil {
			t.Fatalf("%s: FillDeliveryMetadata failed CheckDelivery: %v", k, err)
		}
		// Deterministic output for hostd's proto.Equal check.
		d2 := proto.Clone(d).(*hostdv1.ConnectorDelivery)
		d2.Title, d2.Method, d2.Relayed, d2.HasMcp, d2.Scopes, d2.Products, d2.NarrowReadBase, d2.NarrowEditBase = "", "", nil, nil, nil, nil, "", ""
		connectors.FillDeliveryMetadata(d2, def)
		if !proto.Equal(d, d2) {
			t.Fatalf("%s: FillDeliveryMetadata not deterministic", k)
		}

		// Round-trip through GuestEntry with a synthetic unknown Kind so
		// Lookup(ge.Kind) is guaranteed nil — proving delivered metadata alone
		// reproduces every built-in kind's behavior.
		relayed := d.GetRelayed()
		hasMCP := d.GetHasMcp()
		ge := connectors.GuestEntry{
			ID:             d.ConnectorId,
			Kind:           connectors.Kind("synthetic-" + string(k)),
			Transport:      connectors.Transport(d.Transport),
			Grant:          d.Grant,
			State:          d.State,
			Title:          d.Title,
			Method:         connectors.Method(d.Method),
			Relayed:        &relayed,
			HasMCP:         &hasMCP,
			Scopes:         d.Scopes,
			Products:       connectors.ProductSpecsFromDelivery(d),
			NarrowReadBase: d.NarrowReadBase,
			NarrowEditBase: d.NarrowEditBase,
		}
		if ge.DisplayTitle() != def.Title {
			t.Errorf("%s: DisplayTitle = %q, want %q", k, ge.DisplayTitle(), def.Title)
		}
		if ge.EffectiveMethod() != def.Method {
			t.Errorf("%s: EffectiveMethod = %q, want %q", k, ge.EffectiveMethod(), def.Method)
		}
		if ge.IsRelayed() != (def.Relayed || def.Transport == connectors.TransportRelay) {
			t.Errorf("%s: IsRelayed = %v", k, ge.IsRelayed())
		}
		if !reflect.DeepEqual(ge.ScopeNames(), def.ScopeNames()) {
			t.Errorf("%s: ScopeNames = %v, want %v", k, ge.ScopeNames(), def.ScopeNames())
		}
		if !reflect.DeepEqual(ge.NarrowSummary(), def.NarrowSummary()) {
			t.Errorf("%s: NarrowSummary = %v, want %v", k, ge.NarrowSummary(), def.NarrowSummary())
		}
		if ge.ScopeHelp() != def.ScopeHelp() {
			t.Errorf("%s: ScopeHelp = %q, want %q", k, ge.ScopeHelp(), def.ScopeHelp())
		}
		if got, want := connectors.MessageForEntry(ge, connectors.ErrNoGrant, string(k), ""), connectors.MessageFor(k, connectors.ErrNoGrant, string(k), ""); got != want {
			t.Errorf("%s: MessageForEntry(no_grant) = %q, want %q", k, got, want)
		}
		if got, want := connectors.BrokenMessageForEntry(ge, string(k), "viewer"), connectors.BrokenMessage(k, string(k), "viewer"); got != want {
			t.Errorf("%s: BrokenMessageForEntry = %q, want %q", k, got, want)
		}
	}
}

func TestDataDrivenUnknownKindAndLiveOverride(t *testing.T) {
	// Unknown kind "linear" does not exist in connectors.Lookup.
	if connectors.Lookup("linear") != nil {
		t.Fatal("test assumes linear is not a built-in kind")
	}
	relayed := true
	hasMCP := true
	linear := connectors.GuestEntry{
		ID:        "0193d000-0000-7000-8000-000000000099",
		Kind:      "linear",
		Transport: connectors.TransportRelay,
		Grant:     connectors.GrantNone,
		State:     connectors.StateOK,
		Title:     "Linear",
		Method:    connectors.MethodMint,
		Relayed:   &relayed,
		HasMCP:    &hasMCP,
		Scopes:    []string{"viewer", "editor"},
		Products: []connectors.ProductSpec{
			{Name: "audit", Access: []string{"read"}},
			{Name: "issues", Resource: "team", ResourcePattern: `^[a-z0-9-]{2,20}$`, ResourceNeeded: true, Fold: true},
			{Name: "projects"},
		},
		NarrowReadBase: "viewer",
		NarrowEditBase: "editor",
	}

	if !linear.KnowsScopes() {
		t.Fatal("expected KnowsScopes true")
	}
	wantSummary := []string{"audit:read", "issues:<read|edit>:<team>", "projects:<read|edit>"}
	if got := linear.NarrowSummary(); !reflect.DeepEqual(got, wantSummary) {
		t.Fatalf("NarrowSummary = %v, want %v", got, wantSummary)
	}
	for _, okScope := range []string{"viewer", "editor", "audit:read", "issues:read:ENG", "issues:edit:eng-1", "projects:edit", "audit:read,issues:read:eng"} {
		if !linear.HasScope(okScope) {
			t.Errorf("expected HasScope(%q) true", okScope)
		}
	}
	for _, badScope := range []string{"admin", "audit:edit", "issues:read", "issues:read:x", "issues:read:bad/team", "projects:read:extra", "unknown:read"} {
		if linear.HasScope(badScope) {
			t.Errorf("expected HasScope(%q) false", badScope)
		}
	}
	if !linear.ScopeCovers("issues:edit:eng,projects:read", "issues:read:ENG") {
		t.Error("expected edit + fold to cover read")
	}
	if linear.ScopeCovers("issues:read:eng", "issues:edit:eng") {
		t.Error("read must not cover edit")
	}
	if got := linear.NarrowBaseOf("issues:read:eng"); got != "viewer" {
		t.Errorf("NarrowBaseOf(read) = %q, want viewer", got)
	}
	if got := linear.NarrowBaseOf("issues:read:eng,projects:edit"); got != "editor" {
		t.Errorf("NarrowBaseOf(edit) = %q, want editor", got)
	}
	msg := connectors.MessageForEntry(linear, connectors.ErrNoGrant, "linear", "")
	for _, sub := range []string{"repose-ask --grant linear --scope <scope>", "audit:read", "issues:<read|edit>:<team>", "presets: viewer, editor"} {
		if !strings.Contains(msg, sub) {
			t.Errorf("MessageForEntry missing %q: %s", sub, msg)
		}
	}
	unreach := connectors.MessageForEntry(linear, connectors.ErrUpstreamUnreachable, "linear", "")
	if unreach != "Linear did not answer." {
		t.Errorf("upstream_unreachable = %q", unreach)
	}

	// Unknown federated kind uses Title and NarrowBaseOf on connector_broken.
	fed := linear.Clone()
	fed.Kind = "vault"
	fed.Title = "HashiCorp Vault"
	fed.Method = connectors.MethodFederate
	fed.Scope = "issues:read:eng"
	broken := connectors.BrokenMessageForEntry(fed, "vault", fed.Scope)
	if !strings.Contains(broken, "HashiCorp Vault refused the vault connector's viewer role.") {
		t.Errorf("federated BrokenMessage = %q", broken)
	}

	// Live scope addition on an existing known kind (github) overrides Lookup.
	ghUpdated := connectors.GuestEntry{
		Kind:   connectors.KindGitHub,
		Scopes: []string{"viewer", "editor"},
		Products: []connectors.ProductSpec{
			{Name: "repo", Resource: "owner/repo", ResourcePattern: `^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`, ResourceNeeded: true, Fold: true},
			{Name: "deployments", Resource: "owner/repo", ResourcePattern: `^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`, ResourceNeeded: true, Fold: true},
		},
	}
	if !ghUpdated.HasScope("deployments:read:Heracraft/repose") {
		t.Error("delivered deployments product should override compiled-in Lookup(github)")
	}
	if !ghUpdated.ScopeCovers("deployments:edit:heracraft/repose", "deployments:read:Heracraft/repose") {
		t.Error("delivered deployments product should support ScopeCovers")
	}
}

func TestOlderAPIFallback(t *testing.T) {
	// Empty metadata fields must seamlessly fall back to Lookup(kind).
	for _, k := range connectors.Built() {
		def := connectors.Lookup(k)
		ge := connectors.GuestEntry{
			ID:        "id-" + string(k),
			Kind:      k,
			Transport: def.Transport,
			Grant:     connectors.GrantNone,
			State:     connectors.StateOK,
		}
		if ge.HasScopeMetadata() {
			t.Errorf("%s: expected HasScopeMetadata false", k)
		}
		if ge.DisplayTitle() != def.Title {
			t.Errorf("%s: DisplayTitle fallback = %q, want %q", k, ge.DisplayTitle(), def.Title)
		}
		if !reflect.DeepEqual(ge.ScopeNames(), def.ScopeNames()) {
			t.Errorf("%s: ScopeNames fallback = %v, want %v", k, ge.ScopeNames(), def.ScopeNames())
		}
		if !reflect.DeepEqual(ge.NarrowSummary(), def.NarrowSummary()) {
			t.Errorf("%s: NarrowSummary fallback = %v, want %v", k, ge.NarrowSummary(), def.NarrowSummary())
		}
		if ge.EffectiveMethod() != def.Method {
			t.Errorf("%s: EffectiveMethod fallback = %q, want %q", k, ge.EffectiveMethod(), def.Method)
		}
		if ge.IsRelayed() != (def.Relayed || def.Transport == connectors.TransportRelay) {
			t.Errorf("%s: IsRelayed fallback = %v", k, ge.IsRelayed())
		}
	}
}

func TestCheckDeliveryMetadataBounds(t *testing.T) {
	base := func() *hostdv1.ConnectorDelivery {
		return &hostdv1.ConnectorDelivery{
			Name:        "acme",
			ConnectorId: "0193d000-0000-7000-8000-000000000001",
			Kind:        "acme",
			Transport:   string(connectors.TransportRelay),
			Grant:       connectors.GrantNone,
			State:       connectors.StateOK,
			Title:       "Acme",
			Method:      string(connectors.MethodRelay),
			Scopes:      []string{"viewer", "editor"},
		}
	}
	if err := connectors.CheckDelivery(base()); err != nil {
		t.Fatalf("valid delivery rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*hostdv1.ConnectorDelivery)
		reason string
	}{
		{"title too long", func(d *hostdv1.ConnectorDelivery) { d.Title = strings.Repeat("a", connectors.MaxTitleBytes+1) }, "title"},
		{"title control char", func(d *hostdv1.ConnectorDelivery) { d.Title = "Acme\nInjected" }, "title"},
		{"kind too long", func(d *hostdv1.ConnectorDelivery) { d.Kind = strings.Repeat("k", connectors.MaxKindBytes+1) }, "kind"},
		{"bad method", func(d *hostdv1.ConnectorDelivery) { d.Method = "oauth" }, "method"},
		{"too many scopes", func(d *hostdv1.ConnectorDelivery) {
			d.Scopes = nil
			for i := 0; i <= connectors.MaxScopes; i++ {
				d.Scopes = append(d.Scopes, "s"+strings.Repeat("a", i%10)+string(rune('a'+i)))
			}
		}, "scopes_count"},
		{"invalid scope name", func(d *hostdv1.ConnectorDelivery) { d.Scopes = []string{"Admin"} }, "scope_name"},
		{"duplicate scope", func(d *hostdv1.ConnectorDelivery) { d.Scopes = []string{"viewer", "viewer"} }, "scope_twice"},
		{"too many products", func(d *hostdv1.ConnectorDelivery) {
			for i := 0; i <= connectors.MaxProducts; i++ {
				d.Products = append(d.Products, &hostdv1.ConnectorProduct{Name: "p" + string(rune('a'+i/26)) + string(rune('a'+i%26))})
			}
		}, "products_count"},
		{"invalid product name", func(d *hostdv1.ConnectorDelivery) {
			d.Products = []*hostdv1.ConnectorProduct{{Name: "BadName"}}
		}, "product_name"},
		{"duplicate product", func(d *hostdv1.ConnectorDelivery) {
			d.Products = []*hostdv1.ConnectorProduct{{Name: "dns"}, {Name: "dns"}}
		}, "product_twice"},
		{"invalid access", func(d *hostdv1.ConnectorDelivery) {
			d.Products = []*hostdv1.ConnectorProduct{{Name: "dns", Access: []string{"admin"}}}
		}, "product_access"},
		{"duplicate access", func(d *hostdv1.ConnectorDelivery) {
			d.Products = []*hostdv1.ConnectorProduct{{Name: "dns", Access: []string{"read", "read"}}}
		}, "product_access"},
		{"resource angle bracket", func(d *hostdv1.ConnectorDelivery) {
			d.Products = []*hostdv1.ConnectorProduct{{Name: "dns", Resource: "<zone>", ResourcePattern: `^[a-z]+$`}}
		}, "product_resource"},
		{"pattern without label", func(d *hostdv1.ConnectorDelivery) {
			d.Products = []*hostdv1.ConnectorProduct{{Name: "dns", ResourcePattern: `^[a-z]+$`}}
		}, "product_resource"},
		{"label without pattern", func(d *hostdv1.ConnectorDelivery) {
			d.Products = []*hostdv1.ConnectorProduct{{Name: "dns", Resource: "zone"}}
		}, "product_pattern"},
		{"invalid regex", func(d *hostdv1.ConnectorDelivery) {
			d.Products = []*hostdv1.ConnectorProduct{{Name: "dns", Resource: "zone", ResourcePattern: `[unclosed`}}
		}, "product_pattern"},
		{"nested repetition blowup", func(d *hostdv1.ConnectorDelivery) {
			d.Products = []*hostdv1.ConnectorProduct{{Name: "dns", Resource: "zone", ResourcePattern: `^a{100}{100}$`}}
		}, "product_pattern"},
		{"excessive repeat count", func(d *hostdv1.ConnectorDelivery) {
			d.Products = []*hostdv1.ConnectorProduct{{Name: "dns", Resource: "zone", ResourcePattern: `^a{1,1000}$`}}
		}, "product_pattern"},
		{"pattern too long", func(d *hostdv1.ConnectorDelivery) {
			d.Products = []*hostdv1.ConnectorProduct{{Name: "dns", Resource: "zone", ResourcePattern: "^" + strings.Repeat("a", connectors.MaxResourcePatternBytes) + "$"}}
		}, "product_pattern"},
		{"bad narrow_read_base", func(d *hostdv1.ConnectorDelivery) { d.NarrowReadBase = "Bad Base" }, "narrow_base"},
		{"bad narrow_edit_base", func(d *hostdv1.ConnectorDelivery) { d.NarrowEditBase = "Bad Base" }, "narrow_base"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := base()
			tc.mutate(d)
			err := connectors.CheckDelivery(d)
			if err == nil {
				t.Fatalf("expected refusal %q, got nil", tc.reason)
			}
			if err.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q (%s)", err.Reason, tc.reason, err.Detail)
			}
		})
	}
}

func TestAdditiveProtoRoundTrip(t *testing.T) {
	orig := &hostdv1.ConnectorDelivery{
		Name:        "linear",
		ConnectorId: "0193d000-0000-7000-8000-000000000077",
		Kind:        "linear",
		Transport:   string(connectors.TransportRelay),
		Grant:       connectors.GrantNone,
		State:       connectors.StateOK,
		Title:       "Linear",
		Method:      string(connectors.MethodMint),
		Relayed:     proto.Bool(true),
		HasMcp:      proto.Bool(true),
		Scopes:      []string{"viewer", "editor"},
		Products: []*hostdv1.ConnectorProduct{
			{Name: "issues", Access: []string{"read", "edit"}, Resource: "team", ResourcePattern: `^[a-z0-9-]+$`, ResourceNeeded: true, Fold: true},
		},
		NarrowReadBase: "viewer",
		NarrowEditBase: "editor",
	}
	raw, err := proto.Marshal(orig)
	if err != nil {
		t.Fatal(err)
	}
	var got hostdv1.ConnectorDelivery
	if err := proto.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(orig, &got) {
		t.Fatalf("round-trip mismatch:\ngot:  %v\nwant: %v", &got, orig)
	}
	// Simulating older API (all new fields cleared): still valid.
	old := proto.Clone(orig).(*hostdv1.ConnectorDelivery)
	old.Title, old.Method, old.Relayed, old.HasMcp, old.Scopes, old.Products, old.NarrowReadBase, old.NarrowEditBase = "", "", nil, nil, nil, nil, "", ""
	if err := connectors.CheckDelivery(old); err != nil {
		t.Fatalf("older-api delivery rejected: %v", err)
	}
}
