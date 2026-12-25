// Command repose-layer takes repose's own layer into a machine while it
// runs, and back out when it is bad (DECISIONS I-2686).
// docs/interfaces/guest-layer.md is the contract.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/heracraft/repose/internal/layer"
	"github.com/heracraft/repose/internal/layer/updater"
)

var version = "dev" // -ldflags

func main() {
	if len(os.Args) != 2 {
		usage()
	}
	u := updater.New(runtime.GOARCH)
	var err error
	switch os.Args[1] {
	case "version":
		fmt.Println("repose-layer", version)
	case "units":
		err = json.NewEncoder(os.Stdout).Encode(updater.OwnUnits())
	case "selfcheck":
		err = u.Selfcheck()
	case "install":
		err = u.Install()
	case "start":
		err = u.Start()
	case "judge":
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGTERM, syscall.SIGINT)
		go func() { <-c; u.Stopping.Store(true) }()
		err = u.Judge()
	case "serve":
		if !updater.FromHost(0) {
			os.Exit(1)
		}
		err = u.Serve(version, os.Stdin, os.Stdout)
	case "probe":
		os.Exit(u.Probe())
	case "status":
		var a layer.Answer
		if a, err = u.Answer(version); err == nil {
			e := json.NewEncoder(os.Stdout)
			e.SetIndent("", "  ")
			err = e.Encode(a)
		}
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "repose-layer:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: repose-layer status|version|units|selfcheck|install|start|judge|serve|probe")
	os.Exit(64)
}
