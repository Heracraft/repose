package workspace

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// A message sent with steer_or_queue goes into the running turn when the agent
// can take it, and waits in the queue when it cannot. It never ends the turn.
func TestSteerOrQueueNeverEndsTheTurn(t *testing.T) {
	srv := NewServer(Config{Mode: "dev", HomeDir: t.TempDir(), ThreadsDir: t.TempDir(), NoGuestdRelay: true})
	defer srv.Close()
	r, m := srv.runner, srv.fleet.LocalSlug()
	ctx := context.Background()
	td, err := r.CreateThread(ctx, m, CreateThreadRequest{Title: "Steer", Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	k := threadKey(m, td.ID)
	cancelled := false
	act := &activeRun{turnID: "t1", cancel: func() { cancelled = true }}
	r.mu.Lock()
	r.managed[k].Status = "working"
	r.managed[k].Turns = []Turn{{ID: "t1", Prompt: "first", Streaming: true}}
	r.active[k] = act
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.active, k)
		r.mu.Unlock()
	}()

	send := func(mode, text string, soft bool) {
		t.Helper()
		if _, err := r.SendMessageCompact(ctx, m, td.ID, SendMessageRequest{Text: text, Mode: mode, SteerOrQueue: soft}); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (prompts, queue string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		var p, q []string
		for _, turn := range r.managed[k].Turns {
			p = append(p, turn.Prompt)
		}
		for _, qm := range r.managed[k].Queue {
			q = append(q, qm.Text)
		}
		return strings.Join(p, "|"), strings.Join(q, "|")
	}
	want := func(when, prompts, queue string) {
		t.Helper()
		var p, q string
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if p, q = state(); p == prompts && q == queue {
				break
			}
		}
		if p != prompts || q != queue || cancelled {
			t.Fatalf("%s: turns %q, queue %q, cancelled %v; want %q and %q", when, p, q, cancelled, prompts, queue)
		}
	}

	// The agent still starts: it takes no message yet.
	send("queue", "after", false)
	send("steer", "one", true)
	send("send", "two", true)
	want("while the agent starts", "first", "after|one|two")

	// An approval waits: output of something else does not let them in.
	var got []string
	r.mu.Lock()
	act.injectLive = func(in liveMessageInput) error { got = append(got, in.Text); return nil }
	r.managed[k].PendingApprovals = []PendingApproval{{ID: "a", Status: "pending"}}
	r.mu.Unlock()
	r.emitDelta(m, td.ID, "t1", "x")
	send("steer", "three", true)
	want("while an approval waits", "first", "after|one|two|three")

	r.mu.Lock()
	r.managed[k].PendingApprovals = nil
	r.mu.Unlock()
	r.emitStep(m, td.ID, "t1", ToolStep{ID: "s", Kind: "bash", Status: "running"})
	want("once the agent goes on", "first|one|two|three", "after")
	if strings.Join(got, "|") != "one|two|three" {
		t.Fatalf("the agent got %q", got)
	}

	send("steer", "four", true)
	want("live", "first|one|two|three|four", "after")

	// The agent refuses the next one: it waits for the end of the turn.
	r.mu.Lock()
	act.injectLive = func(liveMessageInput) error { return io.ErrClosedPipe }
	r.mu.Unlock()
	send("steer", "five", true)
	want("after a refusal", "first|one|two|three|four", "after|five")
}

const fakeClaudeWithReceipts = `#!/usr/bin/env python3
import json, os, sys, threading, time
pid, sid = os.getpid(), "11111111-1111-4111-8111-111111111111"
withdraws = False
lock, queue, wake, stop = threading.Lock(), [], threading.Event(), threading.Event()
def emit(o):
    with lock:
        print(json.dumps(o), flush=True)
def say(text):
    emit({"type": "assistant", "session_id": sid, "message": {"id": f"m-{time.time_ns()}", "content": [{"type": "text", "text": text}]}})
def work():
    while True:
        wake.wait()
        if not queue:
            wake.clear()
            continue
        msg = queue.pop(0)
        text = msg["message"]["content"][0]["text"]
        stop.clear()
        emit({"type": "system", "subtype": "init", "session_id": sid})
        emit({"type": "user", "isReplay": True, "uuid": msg.get("uuid", "own"), "session_id": sid, "message": {"role": "user", "content": msg["message"]["content"]}})
        if "LAST_WORDS" in text:
            say("WRITING")
            end = time.time() + 5
            while not queue and not stop.is_set() and time.time() < end:
                time.sleep(0.01)
            if "THEN_STOP" in text:
                stop.wait(5)
        say(f"PID={pid} ECHO={text}")
        emit({"type": "result", "session_id": sid, "is_error": stop.is_set(), "result": f"PID={pid} ECHO={text}"})
        time.sleep(0.05)
threading.Thread(target=work, daemon=True).start()
for raw in sys.stdin:
    msg = json.loads(raw)
    if msg.get("type") == "user":
        withdraws = withdraws or "WITHDRAWS" in raw
        queue.append(msg)
        wake.set()
    elif (msg.get("request") or {}).get("subtype") == "cancel_async_message":
        if withdraws:
            queue[:] = [q for q in queue if q.get("uuid") != msg["request"]["message_uuid"]]
            emit({"type": "control_response", "response": {"subtype": "success", "request_id": msg["request_id"], "response": {"cancelled": True}}})
        else:
            emit({"type": "control_response", "response": {"subtype": "error", "request_id": msg["request_id"], "error": "unknown request"}})
    elif (msg.get("request") or {}).get("subtype") == "interrupt":
        emit({"type": "control_response", "response": {"subtype": "success", "request_id": msg["request_id"]}})
        stop.set()
time.sleep(1)
`

func steeredInLastWords(t *testing.T, prompt string) (*ThreadRunner, string, string, func(int) ThreadDetail) {
	t.Helper()
	installFakePersistentClaude(t, fakeClaudeWithReceipts)
	r := newTestRunnerForHardening(t, false)
	t.Cleanup(r.Close)
	m := r.fleet.LocalSlug()
	ctx := context.Background()
	td, err := r.CreateThread(ctx, m, CreateThreadRequest{Agent: AgentClaude, AccessMode: AccessFull, Prompt: prompt})
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if d, _ := r.GetThread(ctx, m, td.ID); len(d.Turns) == 1 && strings.Contains(d.Turns[0].AssistantMD, "WRITING") {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the first turn never wrote")
		}
	}
	if _, err := r.SendMessage(ctx, m, td.ID, SendMessageRequest{Text: "STEER", Mode: "steer", SteerOrQueue: true}); err != nil {
		t.Fatal(err)
	}
	idle := func(turns int) ThreadDetail {
		t.Helper()
		waitForRunnerThreadIdle(t, r, m, td.ID, 8*time.Second)
		d, _ := r.GetThread(ctx, m, td.ID)
		if len(d.Turns) != turns {
			t.Fatalf("%d turns, want %d", len(d.Turns), turns)
		}
		return d
	}
	return r, m, td.ID, idle
}

func pidIn(md string) string {
	_, rest, _ := strings.Cut(md, "PID=")
	pid, _, _ := strings.Cut(rest, " ")
	return pid
}

// Claude reads a steer between steps. One that comes during the last words of a
// reply is answered after that reply's result, and the turn stays open for it.
func TestClaudeAnswersASteerSentDuringItsLastWords(t *testing.T) {
	r, m, id, idle := steeredInLastWords(t, "LAST_WORDS")
	d := idle(2)
	if !strings.Contains(d.Turns[1].AssistantMD, "ECHO=STEER") {
		t.Fatalf("the steer has no answer: %q", d.Turns[1].AssistantMD)
	}
	if n := strings.Count(d.Turns[0].AssistantMD+d.Turns[1].AssistantMD, "ECHO=LAST_WORDS"); n != 1 {
		t.Fatalf("the first reply shows %d times", n)
	}
	if _, err := r.SendMessage(context.Background(), m, id, SendMessageRequest{Text: "NEXT", Mode: "send"}); err != nil {
		t.Fatal(err)
	}
	if next := idle(3).Turns[2].AssistantMD; !strings.Contains(next, "ECHO=NEXT") || strings.Contains(next, "STEER") || pidIn(next) != pidIn(d.Turns[1].AssistantMD) {
		t.Fatalf("the next turn: %q", next)
	}
}

// After an interrupt Claude goes on to a steer it has not read. Stop takes it
// back first, and ends the process of a Claude that cannot give it back.
func TestStopEndsAnUnreadSteerToo(t *testing.T) {
	for _, withdraws := range []bool{true, false} {
		prompt := "LAST_WORDS THEN_STOP"
		if withdraws {
			prompt += " WITHDRAWS"
		}
		r, m, id, idle := steeredInLastWords(t, prompt)
		proc := func() *claudeStreamProc {
			r.claudeStream.mu.Lock()
			defer r.claudeStream.mu.Unlock()
			return r.claudeStream.procs[threadKey(m, id)]
		}
		before := proc()
		if _, err := r.CancelTurn(context.Background(), m, id); err != nil {
			t.Fatal(err)
		}
		idle(2)
		if _, err := r.SendMessage(context.Background(), m, id, SendMessageRequest{Text: "NEXT", Mode: "send"}); err != nil {
			t.Fatal(err)
		}
		if next := idle(3).Turns[2].AssistantMD; !strings.Contains(next, "NEXT") || strings.Contains(next, "ECHO=STEER") {
			t.Fatalf("withdraws %v: the next turn: %q", withdraws, next)
		}
		if same := proc() == before; same != withdraws {
			t.Fatalf("withdraws %v: the same process served the next turn: %v", withdraws, same)
		}
	}
}

// Codex takes a steer into its running turn, one sent while it starts included.
// One it refuses waits for the turn to end.
func TestCodexTakesASteerIntoItsTurn(t *testing.T) {
	bin := t.TempDir()
	writeFakeExecutable(t, bin, "codex", `#!/usr/bin/env python3
import json,sys
n=0; tid=""
def out(x): print(json.dumps({"jsonrpc":"2.0",**x}),flush=True)
def say(text): out({"method":"item/agentMessage/delta","params":{"threadId":tid,"turnId":"t%d"%n,"itemId":"m%d"%n,"delta":text}})
def done(): out({"method":"turn/completed","params":{"threadId":tid,"turn":{"id":"t%d"%n,"status":"completed"}}})
for raw in sys.stdin:
    if not raw.strip(): continue
    m=json.loads(raw); me=m.get("method",""); i=m.get("id"); p=m.get("params") or {}
    if i is None: continue
    if me in("thread/start","thread/resume"): tid=p.get("threadId") or "cx"; out({"id":i,"result":{"thread":{"id":tid}}})
    elif me=="turn/start":
        n+=1; text=json.dumps(p["input"]); out({"id":i,"result":{"turn":{"id":"t%d"%n}}}); say("STARTED ")
        if "LONG" not in text: say("NEXT=" + text); done()
    elif me=="turn/steer":
        text=json.dumps(p["input"])
        if "REFUSED" in text: out({"id":i,"error":{"code":-32600,"message":"no active turn to steer"}}); done()
        elif p["expectedTurnId"]=="t%d"%n: out({"id":i,"result":{}}); say("STEERED=" + text)
    else: out({"id":i,"result":{}})
`)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	r := newTestRunnerForHardening(t, false)
	defer r.Close()
	m, ctx := r.fleet.LocalSlug(), context.Background()
	td, err := r.CreateThread(ctx, m, CreateThreadRequest{Agent: AgentCodex, AccessMode: AccessFull, Prompt: "LONG"})
	if err != nil {
		t.Fatal(err)
	}
	send := func(text string) {
		t.Helper()
		if _, err := r.SendMessage(ctx, m, td.ID, SendMessageRequest{Text: text, Mode: "steer", SteerOrQueue: true}); err != nil {
			t.Fatal(err)
		}
	}
	turnHas := func(i int, want string) {
		t.Helper()
		var d ThreadDetail
		for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if d, _ = r.GetThread(ctx, m, td.ID); len(d.Turns) > i && strings.Contains(d.Turns[i].AssistantMD, want) {
				return
			}
		}
		t.Fatalf("turn %d never said %q: %+v", i, want, d.Turns)
	}
	send("EARLY")
	turnHas(1, "EARLY")
	send("LIVE")
	turnHas(2, "LIVE")
	send("REFUSED")
	turnHas(3, "NEXT=")
	waitForRunnerThreadIdle(t, r, m, td.ID, 5*time.Second)
}
