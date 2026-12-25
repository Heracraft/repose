package admin_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/admin"
	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/layerrollout"
	"github.com/heracraft/repose/internal/layer"
)

// TestLayerCommands walks a release from its first accounts to everyone and
// back, with packs as the workflow publishes them.
func TestLayerCommands(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	key := func() (*ecdsa.PrivateKey, string) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		return k, string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	}
	ours, pub := key()
	stranger, _ := key()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "/usr/local/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "/usr/local/bin/x"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for dir, c := range map[string]struct {
		k *ecdsa.PrivateKey
		v string
	}{"good": {ours, "2026.12.24.1"}, "stranger": {stranger, "2026.12.24.1"}, "other": {ours, "2026.12.23.1"}} {
		for _, arch := range []string{"amd64", "arm64"} {
			r, err := layer.Build(root, t.TempDir(), layer.Spec{Paths: []string{"/usr/local/bin/*"}}, layer.Manifest{Version: c.v, Arch: arch}, c.k)
			if err != nil {
				t.Fatal(err)
			}
			mux.HandleFunc("/"+dir+"/layer-"+arch+".pack", func(w http.ResponseWriter, _ *http.Request) { _ = r.WritePack(w, nil) })
		}
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()
	e := &admin.Env{KV: h.KV, Actor: "admin:test", LayerKeys: []string{pub}}
	e.SetPool(h.Pool)
	owner := h.NewUser("owner")
	otherUser := h.NewUser("stranger")
	pStranger := h.NewProject(otherUser, "p-str", "small")
	pOwner := h.NewProject(owner, "p-own", "small")

	step := func(fails bool, args ...string) {
		t.Helper()
		if out, err := run(t, e, append([]string{"layer"}, args...)...); (err != nil) != fails {
			t.Fatalf("layer %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	step(true, "publish", "2026.12.24.1", "--base-url", srv.URL+"/good") // no first accounts
	step(true, "first", "nobody")
	step(false, "first", "owner")
	step(true, "publish", "2026.12.24.1", "--base-url", srv.URL+"/stranger")
	step(true, "publish", "2026.12.24.1", "--base-url", srv.URL+"/other")
	step(true, "publish", "2026.12.24.1", "--base-url", srv.URL+"/good", "--force-after", "2h")
	step(false, "publish", "2026.12.24.1", "--base-url", srv.URL+"/good", "--security")
	step(true, "everyone", "--now") // it runs nowhere yet
	// A stranger's running machine or a stopped first-account machine must not satisfy everyone.
	if _, err := h.Pool.Exec(h.Ctx, "update projects set state = 'running', layer_version = '2026.12.24.1' where id = $1", pStranger.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(h.Ctx, "update projects set state = 'stopped', layer_version = '2026.12.24.1' where id = $1", pOwner.ID); err != nil {
		t.Fatal(err)
	}
	step(true, "everyone", "--now")
	if _, err := h.Pool.Exec(h.Ctx, "update projects set state = 'running', layer_version = '2026.12.24.1' where id = $1", pOwner.ID); err != nil {
		t.Fatal(err)
	}
	step(false, "everyone", "--now")
	step(false, "halt", "a report")
	step(false, "resume")
	step(false, "status")
	step(false, "revert")
	step(true, "publish", "2026.12.24.1", "--base-url", srv.URL+"/good") // pulled
	step(true, "floor", "2026.12.24.1")
	r, err := layerrollout.Load(h.Ctx, h.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != layerrollout.None || !r.Revert {
		t.Errorf("%+v", r)
	}
}
