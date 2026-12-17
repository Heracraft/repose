package app

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/hostd/register"
)

func TestParkSetupKeyAPI(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	hostID := uuid.New()
	stateDir := t.TempDir()
	d := &Daemon{
		id: &register.Identity{
			Host: register.HostJSON{HostID: hostID.String()},
		},
		dialer: &rotatingDialer{},
	}

	cfg, deps := d.parkSetup(Options{
		StateDir: stateDir,
		Park: ParkOptions{
			Enabled: true,
			KeyAPI:  true,
		},
	}, nil, nil, log)
	if !cfg.Enabled {
		t.Fatal("cfg.Enabled = false, want true")
	}
	if _, ok := deps.Sealer.(*park.APISealer); !ok {
		t.Fatalf("deps.Sealer type = %T, want *park.APISealer", deps.Sealer)
	}

	// KeyFile path remains untouched.
	keyFile := filepath.Join(t.TempDir(), "park.pem")
	cfgFile, depsFile := d.parkSetup(Options{
		StateDir: stateDir,
		Park: ParkOptions{
			Enabled: true,
			KeyFile: keyFile,
		},
	}, nil, nil, log)
	if !cfgFile.Enabled {
		t.Fatal("cfgFile.Enabled = false, want true")
	}
	if _, ok := depsFile.Sealer.(*park.FileKey); !ok {
		t.Fatalf("depsFile.Sealer type = %T, want *park.FileKey", depsFile.Sealer)
	}
}
