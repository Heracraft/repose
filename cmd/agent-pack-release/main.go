// Command agent-pack-release builds and signs a per-agent pack from a staged
// agent directory (DECISIONS I-2777).
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/heracraft/repose/internal/layer"
)

type envFlags map[string]string

func (e envFlags) String() string { return "" }
func (e envFlags) Set(s string) error {
	k, v, ok := strings.Cut(s, "=")
	if !ok || k == "" {
		return fmt.Errorf("env %q must be KEY=VALUE", s)
	}
	e[k] = v
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "agent-pack-release:", err)
		os.Exit(1)
	}
}

func run() error {
	agent := flag.String("agent", "", "canonical agent name (claude|codex|agy|gemini|opencode|pi)")
	version := flag.String("version", "", "upstream agent version (e.g. 2.1.358)")
	arch := flag.String("arch", "", "amd64 or arm64")
	dir := flag.String("dir", "", "staged agent directory")
	entrypoint := flag.String("entrypoint", "", "relative entrypoint path inside -dir")
	runtime := flag.String("runtime", "", "optional runtime interpreter (empty or node)")
	selfcheck := flag.String("selfcheck", "--version", "space-separated args for selfcheck before activation")
	keyFile := flag.String("key", "", "ECDSA P-256 signing key PEM")
	out := flag.String("out", "", "output directory")
	trusted := flag.Bool("trusted", false, "fail unless machines and hosts trust the signing key")
	envs := envFlags{}
	flag.Var(envs, "env", "KEY=VALUE exported by the agent shim (repeatable)")
	flag.Parse()

	kb, err := os.ReadFile(*keyFile)
	if err != nil {
		return err
	}
	key, err := layer.ParsePrivateKey(kb)
	if err != nil {
		return err
	}
	var envMap map[string]string
	if len(envs) > 0 {
		envMap = map[string]string(envs)
	}
	var checkArgs []string
	if strings.TrimSpace(*selfcheck) != "" {
		checkArgs = strings.Fields(*selfcheck)
	}
	m := layer.AgentManifest{
		Agent:      *agent,
		Version:    *version,
		Arch:       *arch,
		Entrypoint: *entrypoint,
		Runtime:    *runtime,
		Env:        envMap,
		Selfcheck:  checkArgs,
	}
	r, err := layer.BuildAgentRelease(*dir, *out, m, key)
	if err != nil {
		return err
	}
	if *trusted {
		if err := layer.ReleaseReady(); err != nil {
			return err
		}
		if _, err := layer.OpenAgentRelease(*out, layer.TrustedKeys()); err != nil {
			return err
		}
	}
	packPath := filepath.Join(*out, fmt.Sprintf("agent-%s-%s.pack", *agent, *arch))
	f, err := os.Create(packPath)
	if err != nil {
		return err
	}
	if err := errors.Join(r.WritePack(f, nil), f.Close()); err != nil {
		return err
	}
	st, err := os.Stat(packPath)
	if err != nil {
		return err
	}
	fmt.Printf("agent=%s version=%s arch=%s files=%d pack=%d\n", *agent, *version, *arch, len(r.Manifest.Files), st.Size())
	return nil
}
