#!/usr/bin/env python3
"""Regenerate the tool lists the connector shim ships for the pinned local
servers (internal/mcpshim/localcache/KIND.json, DECISIONS I-1846).

Run it whenever a Local pin in internal/connectors/<kind>.go moves;
TestLocalCacheMatchesThePin fails until it has. It starts each pinned server
as the shim would, asks initialize and tools/list, and writes what
came back with the pin it came from. Needs uv, node and the network; no
credential: mcp-grafana and the Azure MCP server list their tools without
a login, and the AWS MCP Server answers the list methods unsigned
(--skip-auth). Set UV_CACHE_DIR and npm_config_cache off the root disk.

usage: ops/dev/connector-tool-cache.py [KIND...]   (default: grafana aws azure)
"""
import json, os, subprocess, sys

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(HERE))
OUT = os.path.join(ROOT, "internal", "mcpshim", "localcache")


def pin(kind):
    """The Local command and args of internal/connectors/KIND.go, read by Go."""
    out = subprocess.run(["go", "run", "./internal/mcpshim/localcache/pin", kind], cwd=ROOT, check=True,
                         capture_output=True, text=True).stdout
    return json.loads(out)


def ask(argv, env):
    p = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, env=env)
    def call(i, method, params=None):
        m = {"jsonrpc": "2.0", "id": i, "method": method}
        if params is not None:
            m["params"] = params
        p.stdin.write(json.dumps(m) + "\n"); p.stdin.flush()
        while True:
            line = p.stdout.readline()
            if not line:
                raise SystemExit(f"{argv[1]} exited before answering {method}")
            r = json.loads(line)
            if r.get("id") == i:
                return r["result"]
    init = call(1, "initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "repose-mcp", "version": "1"}})
    p.stdin.write(json.dumps({"jsonrpc": "2.0", "method": "notifications/initialized"}) + "\n"); p.stdin.flush()
    tools, cursor = [], None
    for i in range(2, 102):
        res = call(i, "tools/list", {"cursor": cursor} if cursor else None)
        tools += res.get("tools", [])
        cursor = res.get("nextCursor")
        if not cursor:
            break
    p.stdin.close(); p.terminate()
    return init, tools


def main():
    kinds = sys.argv[1:] or ["grafana", "aws", "azure"]
    for kind in kinds:
        spec = pin(kind)
        env = dict(os.environ)
        args = [a.replace("{region}", "us-east-1") for a in spec["args"]]
        for e in spec["env"]:
            env[e["name"]] = e["value"].replace("{name}", kind)
        if kind == "aws":
            args.append("--skip-auth")
            for k in ("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE"):
                env.pop(k, None)
        init, tools = ask([spec["command"]] + args, env)
        doc = {"pin": spec["key"], "protocolVersion": init.get("protocolVersion", ""), "initialize": init, "tools": tools}
        os.makedirs(OUT, exist_ok=True)
        with open(os.path.join(OUT, kind + ".json"), "w") as f:
            json.dump(doc, f, indent=1, sort_keys=True)
            f.write("\n")
        print(f"{kind}: {len(tools)} tools from {spec['key']}")


if __name__ == "__main__":
    main()
