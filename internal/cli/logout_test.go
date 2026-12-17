//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/heracraft/repose/internal/ca/sshca"
	"github.com/heracraft/repose/internal/ca/testca"
	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

type logoutFixture struct {
	home          string
	cfgDir        string
	sshDir        string
	cfg           Config
	fake          *fakeapi.Fake
	client        *Client
	projectID     string
	thisSerial    uint64
	otherSerial   uint64
	certPath      string
	sshConfigPath string
}

func parseCertSerial(t *testing.T, line string) uint64 {
	t.Helper()
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	cert, ok := pub.(*ssh.Certificate)
	if !ok {
		t.Fatalf("not a certificate: %T", pub)
	}
	return cert.Serial
}

func newLogoutFixture(t *testing.T) *logoutFixture {
	t.Helper()
	home := loggedOutHome(t)
	ca, err := testca.New()
	if err != nil {
		t.Fatal(err)
	}
	fake := fakeapi.New(fakeapi.Options{CA: ca})
	t.Cleanup(fake.Close)

	cfgDir := filepath.Join(home, ".config", "repose")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.APIURL = fake.URL() + "/v1"
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte("api_url = \""+cfg.APIURL+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saveCredentials(cfgDir, Credentials{
		AccessToken:  "tok-user",
		RefreshToken: "ref-user",
		ExpiresAt:    time.Now().Add(time.Hour),
		LogtoIssuer:  cfg.LogtoIssuer,
	}); err != nil {
		t.Fatal(err)
	}

	client := newClient(cfg.APIURL, staticToken("tok-user"))
	p, err := client.CreateProject(context.Background(), CreateProjectRequest{Name: "app", Class: "small"})
	if err != nil {
		t.Fatal(err)
	}

	// Issue a certificate for THIS laptop and write it where the CLI stores it.
	thisPub, err := ensureReposeKey()
	if err != nil {
		t.Fatal(err)
	}
	thisCert, err := client.IssueCert(context.Background(), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(thisPub))), []string{p.ID})
	if err != nil {
		t.Fatal(err)
	}
	sd, err := sshDir()
	if err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(sd, reposeKeyName+"-cert.pub")
	if err := os.WriteFile(certPath, []byte(strings.TrimSpace(thisCert.Certificate)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sshCfg := filepath.Join(home, ".ssh", "config")
	if err := ensureIncludeLine(sshCfg); err != nil {
		t.Fatal(err)
	}

	// Issue a second certificate for ANOTHER device on the same account.
	_, otherPub, err := sshca.GenerateHostKey("other-laptop")
	if err != nil {
		t.Fatal(err)
	}
	otherCert, err := client.IssueCert(context.Background(), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(otherPub))), []string{p.ID})
	if err != nil {
		t.Fatal(err)
	}

	return &logoutFixture{
		home:          home,
		cfgDir:        cfgDir,
		sshDir:        sd,
		cfg:           cfg,
		fake:          fake,
		client:        client,
		projectID:     p.ID,
		thisSerial:    parseCertSerial(t, thisCert.Certificate),
		otherSerial:   parseCertSerial(t, otherCert.Certificate),
		certPath:      certPath,
		sshConfigPath: sshCfg,
	}
}

func revokedSerials(t *testing.T, fake *fakeapi.Fake) []uint64 {
	t.Helper()
	resp, err := http.Get(fake.URL() + "/v1/internal/revoked")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out []uint64
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Plain logout revokes only this laptop's certificate serial and leaves
// another device's certificate live (ENG-408, DECISIONS I-2329).
func TestLogoutRevokesOnlyThisDeviceCert(t *testing.T) {
	f := newLogoutFixture(t)
	var out bytes.Buffer
	if err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{}, &out); err != nil {
		t.Fatalf("runLogout: %v", err)
	}
	wantOut := "Logged out. This laptop's SSH certificate is revoked; connections it opened close within 30 seconds.\n"
	if out.String() != wantOut {
		t.Errorf("stdout = %q, want %q", out.String(), wantOut)
	}
	if _, ok, _ := loadCredentials(f.cfgDir); ok {
		t.Error("credentials still present after logout")
	}
	if _, err := os.Stat(f.certPath); !os.IsNotExist(err) {
		t.Errorf("local cert still present: %v", err)
	}
	// Local key and config stay for plain logout.
	if _, err := os.Stat(filepath.Join(f.sshDir, reposeKeyName)); err != nil {
		t.Errorf("plain logout removed local key: %v", err)
	}
	revoked := revokedSerials(t, f.fake)
	if !slices.Equal(revoked, []uint64{f.thisSerial}) {
		t.Fatalf("revoked serials = %v, want only this device [%d] (other device is %d)", revoked, f.thisSerial, f.otherSerial)
	}
}

// logout --purge removes local CLI files on this laptop (keeping machine.nix)
// and revokes only this laptop's certificate, never another device's (ENG-408).
func TestLogoutPurgeLeavesOtherDevicesLoggedIn(t *testing.T) {
	f := newLogoutFixture(t)
	writeFile(t, filepath.Join(f.cfgDir, machineNixFile), "{ }\n")

	var out bytes.Buffer
	if err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{Purge: true}, &out); err != nil {
		t.Fatalf("runLogout --purge: %v", err)
	}
	if !strings.Contains(out.String(), "This laptop's SSH certificate is revoked") {
		t.Errorf("stdout = %q", out.String())
	}
	if _, err := os.Stat(f.sshDir); !os.IsNotExist(err) {
		t.Errorf("~/.ssh/repose still exists after --purge: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.cfgDir, machineNixFile)); err != nil {
		t.Errorf("machine.nix missing after --purge: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.cfgDir, "config.toml")); !os.IsNotExist(err) {
		t.Errorf("config.toml still exists after --purge: %v", err)
	}
	sshCfg, err := os.ReadFile(f.sshConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sshCfg), includeLine) {
		t.Errorf("Include line left in ~/.ssh/config after --purge: %q", string(sshCfg))
	}
	revoked := revokedSerials(t, f.fake)
	if !slices.Equal(revoked, []uint64{f.thisSerial}) {
		t.Fatalf("revoked serials = %v, want only this device [%d] (other device is %d)", revoked, f.thisSerial, f.otherSerial)
	}
}

// Plain logout with no cert on disk, an expired cert, or a cert serial the
// server does not know logs out locally without touching other devices.
func TestLogoutWithoutLiveLocalCertRevokesNothing(t *testing.T) {
	t.Run("no cert file", func(t *testing.T) {
		f := newLogoutFixture(t)
		if err := os.Remove(f.certPath); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{}, &out); err != nil {
			t.Fatalf("runLogout: %v", err)
		}
		if out.String() != "Logged out.\n" {
			t.Errorf("stdout = %q, want Logged out.", out.String())
		}
		if got := revokedSerials(t, f.fake); len(got) != 0 {
			t.Fatalf("revoked serials = %v, want none", got)
		}
	})

	t.Run("expired cert", func(t *testing.T) {
		f := newLogoutFixture(t)
		var out bytes.Buffer
		future := func() time.Time { return time.Now().Add(48 * time.Hour) }
		if err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{Now: future}, &out); err != nil {
			t.Fatalf("runLogout: %v", err)
		}
		if out.String() != "Logged out.\n" {
			t.Errorf("stdout = %q, want Logged out.", out.String())
		}
		if got := revokedSerials(t, f.fake); len(got) != 0 {
			t.Fatalf("revoked serials = %v, want none", got)
		}
	})

	t.Run("unknown serial 404", func(t *testing.T) {
		f := newLogoutFixture(t)
		ca, err := testca.New()
		if err != nil {
			t.Fatal(err)
		}
		_, pub, err := sshca.GenerateHostKey("other-server")
		if err != nil {
			t.Fatal(err)
		}
		foreign, err := ca.User.SignUser(sshca.UserCert{
			PublicKey:   pub,
			KeyID:       "other:handle",
			Principals:  []string{f.projectID},
			Serial:      9999,
			ValidAfter:  time.Now().Add(-time.Minute),
			ValidBefore: time.Now().Add(time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.certPath, []byte(sshca.Marshal(foreign)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{}, &out); err != nil {
			t.Fatalf("runLogout: %v", err)
		}
		if out.String() != "Logged out.\n" {
			t.Errorf("stdout = %q, want Logged out.", out.String())
		}
		if got := revokedSerials(t, f.fake); len(got) != 0 {
			t.Fatalf("revoked serials = %v, want none", got)
		}
	})

	t.Run("failed single-cert revoke still logs out locally", func(t *testing.T) {
		f := newLogoutFixture(t)
		f.fake.FailNext("POST", "/v1/certs/revoke", "internal")
		var out bytes.Buffer
		err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{}, &out)
		var errOut bytes.Buffer
		if code := exitCodeFor(err, &errOut); code != ExitGeneric || !strings.Contains(errOut.String(), "its SSH certificate was not revoked") || !strings.Contains(errOut.String(), "within 24 hours") {
			t.Fatalf("failed revoke: exit %d %q", code, errOut.String())
		}
		if _, ok, _ := loadCredentials(f.cfgDir); ok {
			t.Error("credentials kept after failed revoke")
		}
		if _, err := os.Stat(f.certPath); !os.IsNotExist(err) {
			t.Error("local cert kept after failed revoke")
		}
	})

	t.Run("raw non-JSON 404 is not swallowed as not_found", func(t *testing.T) {
		f := newLogoutFixture(t)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 page not found\n"))
		}))
		defer proxy.Close()
		f.cfg.APIURL = proxy.URL + "/v1"

		var out bytes.Buffer
		err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{}, &out)
		var errOut bytes.Buffer
		if code := exitCodeFor(err, &errOut); code != ExitGeneric || !strings.Contains(errOut.String(), "its SSH certificate was not revoked") || !strings.Contains(errOut.String(), "within 24 hours") {
			t.Fatalf("raw 404 revoke: exit %d %q (stdout %q)", code, errOut.String(), out.String())
		}
		if _, ok, _ := loadCredentials(f.cfgDir); ok {
			t.Error("credentials kept after raw 404 revoke")
		}
		if _, err := os.Stat(f.certPath); !os.IsNotExist(err) {
			t.Error("local cert kept after raw 404 revoke")
		}
	})

	t.Run("401 unauthenticated still logs out locally and warns", func(t *testing.T) {
		f := newLogoutFixture(t)
		// Point OIDC issuer at a closed server so refresh on 401 fails immediately.
		closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closed.Close()
		if err := saveCredentials(f.cfgDir, Credentials{
			AccessToken:  "expired-tok",
			RefreshToken: "ref-user",
			ExpiresAt:    time.Now().Add(time.Hour),
			LogtoIssuer:  closed.URL,
		}); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthenticated","message":"token expired"}}`))
		}))
		defer srv.Close()
		f.cfg.APIURL = srv.URL + "/v1"

		var out bytes.Buffer
		err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{}, &out)
		var errOut bytes.Buffer
		if code := exitCodeFor(err, &errOut); code != ExitGeneric || !strings.Contains(errOut.String(), "its SSH certificate was not revoked") || !strings.Contains(errOut.String(), "within 24 hours") {
			t.Fatalf("401 revoke: exit %d %q", code, errOut.String())
		}
		if _, ok, _ := loadCredentials(f.cfgDir); ok {
			t.Error("credentials kept after 401 revoke")
		}
		if _, err := os.Stat(f.certPath); !os.IsNotExist(err) {
			t.Error("local cert kept after 401 revoke")
		}
	})
}

// --all-devices states its scope and requires confirmation (or --yes), then
// revokes every device's certificates.
func TestLogoutAllDevicesConfirmsAndRevokesAll(t *testing.T) {
	t.Run("declined keeps login and certs", func(t *testing.T) {
		f := newLogoutFixture(t)
		var asked string
		err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{
			AllDevices: true,
			Purge:      true,
			Confirm: func(prompt string) (bool, error) {
				asked = prompt
				return false, nil
			},
		}, &bytes.Buffer{})
		if exitCode(err) != ExitGeneric || !strings.Contains(err.Error(), "Stayed logged in.") {
			t.Fatalf("declined: err=%v (exit %d)", err, exitCode(err))
		}
		if !strings.Contains(asked, "every device") || !strings.Contains(asked, "30 seconds") {
			t.Errorf("prompt did not state scope: %q", asked)
		}
		if _, ok, _ := loadCredentials(f.cfgDir); !ok {
			t.Error("credentials deleted after declining confirmation")
		}
		if _, err := os.Stat(f.certPath); err != nil {
			t.Error("local cert deleted after declining confirmation")
		}
		if got := revokedSerials(t, f.fake); len(got) != 0 {
			t.Fatalf("revoked after decline: %v", got)
		}
	})

	t.Run("interrupted keeps login and certs", func(t *testing.T) {
		f := newLogoutFixture(t)
		err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{
			AllDevices: true,
			Confirm:    func(string) (bool, error) { return false, errPromptInterrupted },
		}, &bytes.Buffer{})
		if exitCode(err) != ExitInterrupted {
			t.Fatalf("interrupted: err=%v (exit %d)", err, exitCode(err))
		}
		if _, ok, _ := loadCredentials(f.cfgDir); !ok {
			t.Error("credentials deleted after Ctrl-C")
		}
		if got := revokedSerials(t, f.fake); len(got) != 0 {
			t.Fatalf("revoked after Ctrl-C: %v", got)
		}
	})

	t.Run("non-tty without --yes refused", func(t *testing.T) {
		f := newLogoutFixture(t)
		err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{
			AllDevices: true,
		}, &bytes.Buffer{})
		if exitCode(err) != ExitUsage || !strings.Contains(err.Error(), "--yes") {
			t.Fatalf("non-tty: err=%v (exit %d)", err, exitCode(err))
		}
		if _, ok, _ := loadCredentials(f.cfgDir); !ok {
			t.Error("credentials deleted when non-tty refused")
		}
		if got := revokedSerials(t, f.fake); len(got) != 0 {
			t.Fatalf("revoked when non-tty refused: %v", got)
		}
	})

	t.Run("confirmed revokes every device", func(t *testing.T) {
		f := newLogoutFixture(t)
		var out bytes.Buffer
		err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{
			AllDevices: true,
			Confirm:    func(string) (bool, error) { return true, nil },
		}, &out)
		if err != nil {
			t.Fatalf("confirmed: %v", err)
		}
		wantOut := "Logged out. Your SSH certificates on every device are revoked; connections they opened close within 30 seconds.\n"
		if out.String() != wantOut {
			t.Errorf("stdout = %q, want %q", out.String(), wantOut)
		}
		revoked := revokedSerials(t, f.fake)
		if !slices.Equal(revoked, []uint64{f.thisSerial, f.otherSerial}) {
			t.Fatalf("revoked serials = %v, want [%d %d]", revoked, f.thisSerial, f.otherSerial)
		}
	})

	t.Run("--all-devices --purge --yes revokes all and purges", func(t *testing.T) {
		f := newLogoutFixture(t)
		var out bytes.Buffer
		err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{
			AllDevices: true,
			Purge:      true,
			Yes:        true,
		}, &out)
		if err != nil {
			t.Fatalf("--all-devices --purge --yes: %v", err)
		}
		if _, err := os.Stat(f.sshDir); !os.IsNotExist(err) {
			t.Errorf("~/.ssh/repose still present: %v", err)
		}
		revoked := revokedSerials(t, f.fake)
		if !slices.Equal(revoked, []uint64{f.thisSerial, f.otherSerial}) {
			t.Fatalf("revoked serials = %v, want [%d %d]", revoked, f.thisSerial, f.otherSerial)
		}
	})

	t.Run("not logged in exits 3", func(t *testing.T) {
		home := loggedOutHome(t)
		cfgDir := filepath.Join(home, ".config", "repose")
		err := runLogout(context.Background(), cfgDir, defaultConfig(), http.DefaultClient, logoutOptions{
			AllDevices: true,
			Yes:        true,
		}, &bytes.Buffer{})
		if exitCode(err) != ExitNotLoggedIn {
			t.Fatalf("logged out --all-devices: err=%v (exit %d), want exit %d", err, exitCode(err), ExitNotLoggedIn)
		}
	})

	t.Run("offline --all-devices --yes still deletes local creds and warns", func(t *testing.T) {
		f := newLogoutFixture(t)
		closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closed.Close()
		f.cfg.APIURL = closed.URL + "/v1"

		var out bytes.Buffer
		err := runLogout(context.Background(), f.cfgDir, f.cfg, http.DefaultClient, logoutOptions{
			AllDevices: true,
			Yes:        true,
		}, &out)
		var errOut bytes.Buffer
		if code := exitCodeFor(err, &errOut); code != ExitGeneric || !strings.Contains(errOut.String(), "the SSH certificates were not revoked") || !strings.Contains(errOut.String(), "within 24 hours") {
			t.Fatalf("offline --all-devices: exit %d %q", code, errOut.String())
		}
		if _, ok, _ := loadCredentials(f.cfgDir); ok {
			t.Error("credentials kept after offline --all-devices")
		}
		if _, err := os.Stat(f.certPath); !os.IsNotExist(err) {
			t.Error("local cert kept after offline --all-devices")
		}
	})
}

func TestCertLiveAtBoundaries(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for _, tc := range []struct {
		name string
		cert *ssh.Certificate
		want bool
	}{
		{"nil", nil, false},
		{"zero serial", &ssh.Certificate{Serial: 0, ValidBefore: uint64(now.Add(time.Hour).Unix())}, false},
		{"serial above MaxInt64", &ssh.Certificate{Serial: uint64(math.MaxInt64) + 1, ValidBefore: uint64(now.Add(time.Hour).Unix())}, false},
		{"max int64 serial live", &ssh.Certificate{Serial: math.MaxInt64, ValidBefore: uint64(now.Add(time.Hour).Unix())}, true},
		{"infinity valid_before", &ssh.Certificate{Serial: 42, ValidBefore: ssh.CertTimeInfinity}, true},
		{"exact expiry boundary", &ssh.Certificate{Serial: 42, ValidBefore: uint64(now.Unix())}, false},
		{"expired", &ssh.Certificate{Serial: 42, ValidBefore: uint64(now.Add(-time.Second).Unix())}, false},
		{"live", &ssh.Certificate{Serial: 42, ValidBefore: uint64(now.Add(time.Second).Unix())}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := certLiveAt(tc.cert, now); got != tc.want {
				t.Errorf("certLiveAt = %v, want %v", got, tc.want)
			}
		})
	}
}

// End-to-end CLI command wiring: --purge is local, --all-devices needs -y off
// a terminal and revokes every device with -y.
func TestLogoutCommandWiring(t *testing.T) {
	t.Run("logout --purge via CLI", func(t *testing.T) {
		f := newLogoutFixture(t)
		stdout, stderr, code := runMain(t, "logout", "--purge")
		if code != ExitOK {
			t.Fatalf("logout --purge exit %d: stdout=%q stderr=%q", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "This laptop's SSH certificate is revoked") {
			t.Errorf("stdout = %q", stdout)
		}
		if got := revokedSerials(t, f.fake); !slices.Equal(got, []uint64{f.thisSerial}) {
			t.Fatalf("revoked = %v, want [%d]", got, f.thisSerial)
		}
	})

	t.Run("logout --all-devices refused without -y off terminal, works with -y", func(t *testing.T) {
		f := newLogoutFixture(t)
		_, stderr, code := runMain(t, "logout", "--all-devices")
		if code != ExitUsage || !strings.Contains(stderr, "--yes") {
			t.Fatalf("logout --all-devices without -y: exit %d stderr=%q", code, stderr)
		}
		if got := revokedSerials(t, f.fake); len(got) != 0 {
			t.Fatalf("revoked before -y: %v", got)
		}
		stdout, stderr, code := runMain(t, "logout", "--all-devices", "-y")
		if code != ExitOK {
			t.Fatalf("logout --all-devices -y: exit %d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "on every device are revoked") {
			t.Errorf("stdout = %q", stdout)
		}
		if got := revokedSerials(t, f.fake); !slices.Equal(got, []uint64{f.thisSerial, f.otherSerial}) {
			t.Fatalf("revoked = %v, want [%d %d]", got, f.thisSerial, f.otherSerial)
		}
	})
}
