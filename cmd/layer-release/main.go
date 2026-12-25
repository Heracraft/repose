// Command layer-release makes the signed core layer from a guest root
// (images/guest/build.sh leaves one): the manifest, its signature, the
// contents, and the pack that is published (DECISIONS I-2686).
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/heracraft/repose/internal/layer"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "layer-release:", err)
		os.Exit(1)
	}
}

func run() error {
	root := flag.String("root", "", "the guest root, unpacked")
	spec := flag.String("spec", "images/guest/layer.json", "what of it is the layer")
	version := flag.String("version", "", "the layer's version, as 2026.12.24.1")
	arch := flag.String("arch", "", "amd64 or arm64")
	keyFile := flag.String("key", "", "the signing key, PEM")
	out := flag.String("out", "", "directory for the layer")
	trusted := flag.Bool("trusted", false, "fail unless machines and hosts trust the key")
	flag.Parse()
	b, err := os.ReadFile(*spec)
	if err != nil {
		return err
	}
	var s layer.Spec
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("%s: %w", *spec, err)
	}
	kb, err := os.ReadFile(*keyFile)
	if err != nil {
		return err
	}
	key, err := layer.ParsePrivateKey(kb)
	if err != nil {
		return err
	}
	r, err := layer.Build(*root, *out, s, layer.Manifest{Version: *version, Arch: *arch}, key)
	if err != nil {
		return err
	}
	if *trusted {
		if err := layer.ReleaseReady(); err != nil {
			return err
		}
		if _, err := layer.OpenRelease(*out, layer.TrustedKeys()); err != nil {
			return err
		}
	}
	f, err := os.Create(filepath.Join(*out, "layer-"+*arch+".pack"))
	if err != nil {
		return err
	}
	if err := errors.Join(r.WritePack(f, nil), f.Close()); err != nil {
		return err
	}
	st, err := os.Stat(f.Name())
	if err != nil {
		return err
	}
	fmt.Printf("version=%s arch=%s files=%d pack=%d\n", *version, *arch, len(r.Manifest.Files), st.Size())
	return nil
}
