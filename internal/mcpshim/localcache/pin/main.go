// Command pin prints a kind's pinned local server as JSON, for
// ops/dev/connector-tool-cache.py: {command, args, env, key}.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/mcpshim/localcache"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: pin KIND")
		os.Exit(2)
	}
	d := connectors.Lookup(connectors.Kind(os.Args[1]))
	if d == nil || d.Local == nil {
		fmt.Fprintln(os.Stderr, "pin: no local server for", os.Args[1])
		os.Exit(1)
	}
	type env struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	out := struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
		Env     []env    `json:"env"`
		Key     string   `json:"key"`
	}{Command: d.Local.Command, Args: d.Local.Args, Env: []env{}, Key: localcache.Key(d.Local)}
	for _, e := range d.Local.Env {
		out.Env = append(out.Env, env{e.Name, e.Value})
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
}
