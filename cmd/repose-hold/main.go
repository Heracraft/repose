// Command repose-hold owns one agent CLI's pipes, so the CLI lives on while
// the Workspace daemon is replaced (internal/hold).
package main

import (
	"flag"
	"fmt"
	"os"
	"runtime/debug"

	"github.com/heracraft/repose/internal/hold"
)

func main() {
	hold.Gate(os.Args[1:])
	dir := flag.String("dir", "", "where the journal and the socket live, on a tmpfs")
	agent := flag.String("agent", "", "name of the CLI")
	own := flag.Int64("cap", 64<<20, "bytes this agent's journal may take")
	all := flag.Int64("cap-all", 256<<20, "bytes the journals of all agents may take")
	flag.Parse()
	if *dir == "" || flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: repose-hold --dir DIR [--agent NAME] [--cap BYTES] [--cap-all BYTES] -- COMMAND...")
		os.Exit(2)
	}
	debug.SetGCPercent(25) // one a holder, and most of them idle
	os.Exit(hold.Main(hold.Options{Dir: *dir, Agent: *agent, CapOwn: *own, CapAll: *all, Argv: flag.Args(), Say: os.Stdout}))
}
