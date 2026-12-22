#!/usr/bin/env python3
"""Plays recorded agent events back over codex's, ACP's or pi's stdio protocol.

usage: replay_agent.py PROTOCOL PLAN LOG [agent arguments]

PLAN is JSON: {"compact": [fixture, ...], "turn": [fixture, ...]}. Each /compact
or other prompt plays the next fixture of its list, and the last one repeats.
A fixture is the agent's own output, one message a line, with $session,
$thread, $turn and $id filled in here. Three lines are ours:
  {"wait": "cancel"}      stop until Workspace cancels
  {"sleep": seconds}      take this long
  {"transcript": {...}}   append this row to agy's transcript
REPLAY_COMPACT_ANSWER_DELAY holds codex's answer to thread/compact/start back
by that many seconds.
LOG gets every request, one a line.
"""
import json, os, pathlib, sys, time

proto, plan_path, log_path = sys.argv[1:4]
if (proto != "pi" and not {"app-server", "acp", "--acp", "--experimental-acp"} & set(sys.argv[4:])) or json.load(open(plan_path)).get("turn") == ["exec"]:
    if "exec" in sys.argv and json.load(open(plan_path)).get("turn") == ["exec"]:
        # codex 0.172.0 `exec --json`: each run reports the whole thread's usage.
        total = 300 if "resume" in sys.argv else 200
        print(json.dumps({"type": "thread.started", "thread_id": "01a29c1f-0000-7000-8000-000000000001"}))
        print(json.dumps({"type": "item.completed", "item": {"id": "item_1", "type": "agent_message", "text": "ok"}}))
        print(json.dumps({"type": "turn.completed", "usage": {"input_tokens": 52000, "output_tokens": total}}))
        sys.exit(0)
    sys.exit(2)
plan = json.load(open(plan_path))
here = pathlib.Path(__file__).parent
played = {"compact": 0, "turn": 0}
SESSION = "01a29c14-0000-7000-8000-000000000001"


def out(msg):
    sys.stdout.write((msg if isinstance(msg, str) else json.dumps(msg)) + "\n")
    sys.stdout.flush()


def requests():
    for line in sys.stdin:
        msg = json.loads(line)
        with open(log_path, "a") as f:
            f.write(json.dumps(msg) + "\n")
        yield msg


def is_cancel(msg):
    return msg.get("method") in ("turn/interrupt", "session/cancel") or msg.get("type") == "abort"


def play(kind, rpc_id):
    names = plan[kind]
    name = names[min(played[kind], len(names) - 1)]
    played[kind] += 1
    turn = "turn-%s-%d" % (kind, played[kind])
    for line in (here / name).read_text().splitlines():
        ours = json.loads(line)
        if "wait" in ours:
            for msg in inbox:
                if is_cancel(msg):
                    if "id" in msg and proto == "codex":
                        out({"id": msg["id"], "result": {}})
                    break
            continue
        if "sleep" in ours:
            time.sleep(ours["sleep"])
            continue
        if "transcript" in ours:
            d = pathlib.Path(os.environ["HOME"], ".gemini/antigravity-cli/brain", SESSION, ".system_generated/logs")
            d.mkdir(parents=True, exist_ok=True)
            with open(d / "transcript.jsonl", "a") as f:
                f.write(json.dumps(ours["transcript"]) + "\n")
            continue
        for key, value in (("$session", SESSION), ("$thread", SESSION), ("$turn", turn)):
            line = line.replace(key, value)
        msg = json.loads(line)
        if msg.get("id") == "$id":
            msg["id"] = rpc_id
        if proto == "pi" and msg.get("type") == "response":
            msg["id"] = rpc_id
        out(msg)


inbox = requests()
for msg in inbox:
    if proto == "pi":
        if msg["type"] == "get_state":
            out({"id": msg["id"], "type": "response", "command": "get_state", "success": True, "data": {
                "sessionId": SESSION, "autoCompactionEnabled": True, "model": {"contextWindow": 1000000}}})
        elif msg["type"] in ("compact", "prompt"):
            play("compact" if msg["type"] == "compact" else "turn", msg["id"])
        continue
    method, rid = msg.get("method"), msg.get("id")
    if rid is None:
        continue
    params = msg.get("params") or {}
    if method == "thread/compact/start":
        time.sleep(float(os.environ.get("REPLAY_COMPACT_ANSWER_DELAY", 0)))
        out({"id": rid, "result": {}})
        play("compact", rid)
    elif method == "turn/start":
        out({"id": rid, "result": {"turn": {"id": "turn-turn-%d" % (played["turn"] + 1)}}})
        play("turn", rid)
    elif method == "session/prompt":
        play("compact" if params["prompt"][0]["text"].startswith("/compact") else "turn", rid)
    elif method in ("thread/start", "thread/resume"):
        out({"id": rid, "result": {"thread": {"id": SESSION}}})
    elif method == "initialize":
        out({"jsonrpc": "2.0", "id": rid, "result": {"protocolVersion": 1, "agentCapabilities": {"sessionCapabilities": {"resume": {}}}}})
    else:
        out({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": SESSION}})
