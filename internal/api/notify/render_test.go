package notify_test

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/msglink"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata/<kind>.html and .txt from the fixtures")

const (
	dash    = "https://repose.run"
	unsubTo = "https://api.repose.run/v1/notify/unsubscribe?token=abc.def"
)

var (
	fixtureProject = uuid.MustParse("01a0c14a-f7e3-7926-be1c-75e7728878a1")
	fixtureQ       = uuid.MustParse("01a0c14a-fdb3-78af-9c30-5abd8fce0a84")
	fixtureExpires = time.Date(2026, 9, 28, 18, 30, 0, 0, time.UTC)
)

// fixtures is one message per kind: every account kind of I-291 with the
// payload its producer writes (docs/features/notifications.md), every
// user notice, and every agent and platform kind with realistic copy.
func fixtures() map[string]notify.Message {
	agent := func(kind, summary string) notify.Message {
		return notify.Message{Kind: kind, Agent: "claude", Project: "todo-app", Summary: summary, Email: "u@example.com", Dashboard: dash, ProjectID: fixtureProject, Unsubscribe: unsubTo}
	}
	platform := func(kind, summary string) notify.Message {
		return notify.Message{Kind: kind, Project: "todo-app", Summary: summary, Email: "u@example.com", Dashboard: dash, ProjectID: fixtureProject, Unsubscribe: unsubTo}
	}
	notice := func(kind, summary string) notify.Message {
		return notify.Message{Kind: kind, Summary: summary, Email: "u@example.com", Dashboard: dash, Unsubscribe: unsubTo}
	}
	account := func(kind string, payload any) notify.Message {
		s := ""
		if payload != nil {
			b, _ := json.Marshal(payload)
			s = string(b)
		}
		return notify.Message{Kind: kind, Summary: s, Email: "u@example.com", Dashboard: dash}
	}
	q := agent("agent_question", "Drop the legacy sessions table? It has 3 rows, all from 2024.")
	q.Question = &notify.QuestionLinks{ID: fixtureQ, Options: []string{"yes", "no"}, Replies: []string{
		"https://api.repose.run/v1/questions/reply?token=aaa.bbb&via=email",
		"https://api.repose.run/v1/questions/reply?token=ccc.ddd&via=email",
	}, Expires: fixtureExpires}
	q.Window, q.At = "main", fixtureExpires.Add(-30*time.Minute)

	free := agent("agent_question", "Which address should the invoices go to?")
	free.Window, free.At = "main", fixtureExpires.Add(-30*time.Minute)
	free.Question = &notify.QuestionLinks{ID: fixtureQ, Options: []string{}, Expires: fixtureExpires}

	secretQ := agent("agent_question", "Paste the webhook signing secret from Stripe dashboard > Webhooks.")
	secretQ.Window, secretQ.At = "main", fixtureExpires.Add(-30*time.Minute)
	secretQ.Question = &notify.QuestionLinks{ID: fixtureQ, Secret: "STRIPE_WEBHOOK_SECRET", Expires: fixtureExpires}

	done := agent("agent_done", "Billing export is in place: 14 tests pass, committed on branch export.\nLook at docs/export.md first.")
	done.Window, done.At = "main", fixtureExpires

	prLink, _ := msglink.Check("https://github.com/acme/todo-app/pull/412", "Review PR #412")
	doneLink := done
	doneLink.Link = prLink

	msg := agent("agent_message", "Deploy to staging is green.")
	msg.Window, msg.At = "main", fixtureExpires

	return map[string]notify.Message{
		"completed":                   agent("completed", "Added the auth flow, 14 tests green, committed 3f9e2a1."),
		"error":                       agent("error", "npm test exited 1: 3 failures in auth.test.ts"),
		"agent_message":               msg,
		"agent_question":              q,
		"agent_question_free":         free,
		"agent_question_secret":       secretQ,
		"agent_done":                  done,
		"agent_done_link":             doneLink,
		"idle_running":                agent("idle_running", "todo-app (large) has run 24h with no session, no tmux client and no agent working. Stop it in Workspace or with `repose stop todo-app` if you are done."),
		"temp_expiring":               platform("temp_expiring", "todo-app is temporary: it is destroyed in 1h, with no snapshot kept. `repose keep todo-app` keeps it."),
		"temp_destroyed":              platform("temp_destroyed", "todo-app was temporary and has been destroyed with no snapshot."),
		"trigger_failed":              platform("trigger_failed", "The nightly-tests trigger failed (run 01a0c14a): claude exited 1 after 12m."),
		"grant_extended":              agent("grant_extended", "Auto-extended aws (s3:edit:acme/staging) by 30m until 19:00 UTC."),
		"base_updated":                platform("base_updated", "Platform base 2026.09.27.1 is running on this machine."),
		"base_update_failed":          platform("base_update_failed", "Platform base 2026.09.27.1 did not build with your configuration; the machine stays on 2026.09.20.3. See the build log on the dashboard."),
		"personal_failed":             platform("personal_failed", "Your machine.nix did not apply on todo-app; the previous system stays active."),
		"boot_failed":                 platform("boot_failed", "The new system did not boot on todo-app; the machine is back on its previous system."),
		"snapshot_failed":             platform("snapshot_failed", "The nightly snapshot failed: the volume was busy. The next one runs tonight."),
		"host_moved":                  platform("host_moved", "todo-app was restored onto another server from its snapshot of 2026-09-27 02:00 UTC."),
		"destroy_failed":              platform("destroy_failed", "The destroy did not finish: the host did not answer. It is retried."),
		"notifications_paused":        platform("notifications_paused", "30+ events in the last hour; notifications for this project are paused until the top of the hour. See the dashboard."),
		"billing_stopped":             platform("billing_stopped", "Your payment has been failing for three days, so todo-app was snapshotted and stopped."),
		"abuse_stopped":               platform("abuse_stopped", "xmrig was running at full CPU on todo-app; the machine was stopped."),
		"abuse_stopped_trial_cpu":     platform("abuse_stopped", "frozen: sustained unattended CPU above 90% for 30m on your free cloud trial; thaw in Workspace or upgrade to keep running."),
		"oom_stopped":                 platform("oom_stopped", "stopped: your host mini-1 ran out of memory, so repose stopped todo-app to keep the others running. `repose start todo-app` starts it again."),
		"wake_failed":                 platform("wake_failed", "todo-app did not wake from its frozen image; its memory is kept for another try."),
		"machine_crashed":             platform("machine_crashed", "todo-app crashed three times in 10 minutes and stays stopped until you inspect it."),
		"console_blocked":             platform("console_blocked", "todo-app hangs on its console and needs a restart."),
		"connector_broken":            notice("connector_broken", "GitHub refused the token for connector github. Reconnect it under Connectors."),
		"host_disk_high":              notice("host_disk_high", "Your host mini-1 is at 84% disk (420 GB of 500 GB). At 90%, repose stops the machine filling it."),
		"host_offline":                notice("host_offline", "Your host mini-1 stopped answering 5 minutes ago. Running machines on it are unreachable until it reconnects."),
		"host_back":                   notice("host_back", "Your host mini-1 is answering again."),
		"welcome":                     account("welcome", nil),
		"waitlist_joined":             account("waitlist_joined", map[string]any{"position": 7}),
		"waitlist_invited":            account("waitlist_invited", map[string]any{"hold_until": "2026-09-30T14:00:00Z"}),
		"waitlist_expired":            account("waitlist_expired", map[string]any{}),
		"trial_ending":                account("trial_ending", map[string]any{"plan": "solo", "amount_cents": 2900, "charge_at": "2026-10-04T14:00:00Z"}),
		"own_trial_ending":            account("own_trial_ending", map[string]any{"plan": "own", "amount_cents": 1000, "ends_at": "2026-12-14T14:00:00Z"}),
		"own_trial_ended":             account("own_trial_ended", map[string]any{"plan": "own", "amount_cents": 1000, "ends_at": "2026-12-14T14:00:00Z", "stopped": 2}),
		"pass_granted":                account("pass_granted", map[string]any{"plan": "plus", "days": 14, "ends_at": "2026-12-27T14:00:00Z"}),
		"pass_ending":                 account("pass_ending", map[string]any{"plan": "plus", "amount_cents": 5500, "ends_at": "2026-12-27T14:00:00Z"}),
		"pass_ending_trial":           account("pass_ending", map[string]any{"plan": "solo", "amount_cents": 2900, "ends_at": "2026-12-27T14:00:00Z", "trial": true}),
		"pass_ended":                  account("pass_ended", map[string]any{"plan": "plus", "amount_cents": 5500, "ends_at": "2026-12-27T14:00:00Z", "retention_until": "2027-01-26T14:00:00Z", "stopped": 1}),
		"pass_ended_trial":            account("pass_ended", map[string]any{"plan": "solo", "amount_cents": 2900, "ends_at": "2026-12-27T14:00:00Z", "retention_until": "2027-01-26T14:00:00Z", "stopped": 1, "trial": true}),
		"egress_stopped_pass":         account("egress_stopped", map[string]any{"plan": "solo", "egress_gb": 251.4, "limit_gb": 250, "until": "2026-12-27T14:00:00Z", "pass": true}),
		"egress_stopped_trial":        account("egress_stopped", map[string]any{"plan": "solo", "egress_gb": 25.4, "limit_gb": 25, "until": "2026-12-27T14:00:00Z", "pass": true, "trial": true}),
		"payment_failed":              account("payment_failed", map[string]any{"plan": "pro", "amount_cents": 10900, "portal_url": "https://polar.sh/repose/portal?customer_session_token=polar_cst_abc"}),
		"subscription_cancelled":      account("subscription_cancelled", map[string]any{"plan": "solo", "ends_at": "2026-10-27T14:00:00Z"}),
		"subscription_ended":          account("subscription_ended", map[string]any{"plan": "solo", "ended_at": "2026-10-27T14:00:00Z", "retention_until": "2026-11-26T14:00:00Z"}),
		"plan_changed":                account("plan_changed", map[string]any{"from_plan": "solo", "to_plan": "pro", "effective_at": "2026-09-27T15:04:00Z"}),
		"egress_stopped":              account("egress_stopped", map[string]any{"plan": "solo", "egress_gb": 4002.4, "limit_gb": 1000, "until": "2026-10-27T14:00:00Z"}),
		"disk_over_plan":              account("disk_over_plan", map[string]any{"plan": "solo", "held_gb": 112.4, "limit_gb": 100}),
		"machines_restarted":          machinesRestarted(),
		"test":                        {Kind: notify.TestKind, Summary: "This is a test from repose.", Email: "u@example.com", Dashboard: dash},
		"notify_channel_broken":       account("notify_channel_broken", map[string]any{"channel": "gchat", "space": "AAAAx1yZ", "since": "2026-10-12T09:30:00Z"}),
		"notify_channel_broken_slack": account("notify_channel_broken", map[string]any{"channel": "slack", "space": "Repose", "since": "2026-11-30T09:30:00Z"}),
	}
}

// machinesRestarted is the user notice of DECISIONS I-645, as the resume
// tick writes it: no project, the whole text in the summary.
func machinesRestarted() notify.Message {
	return notify.Message{Kind: "machines_restarted", Summary: "The server running your machines restarted; it was back at 05:46 UTC.\n" +
		"api: not started: Your Solo plan runs 8 GB at once and todo-app is using it. Stop it, or upgrade at https://repose.run/billing. `repose start api` starts it.\n" +
		"todo-app: running again; its last agent turn was interrupted.",
		Email: "u@example.com", Dashboard: dash, Unsubscribe: unsubTo}
}

// TestNtfyGolden pins the ntfy push of the user notices: title, priority,
// tags, click and body (DECISIONS I-645).
func TestNtfyGolden(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = "Title: " + r.Header.Get("Title") + "\nPriority: " + r.Header.Get("Priority") + "\nTags: " + r.Header.Get("Tags") + "\nClick: " + r.Header.Get("Click") + "\n\n" + string(b) + "\n"
		w.WriteHeader(200)
	}))
	defer srv.Close()
	m := machinesRestarted()
	m.NtfyURL = srv.URL + "/topic"
	if err := (&notify.Ntfy{HTTP: srv.Client()}).Send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "machines_restarted.ntfy")
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if string(want) != got {
		t.Fatalf("ntfy differs from the golden file\n--- got ---\n%s", got)
	}
}

// TestGoldenEmails pins the HTML and text of every kind (DECISIONS I-291).
// `go test ./internal/api/notify -run TestGoldenEmails -update` rewrites
// the files after a template change; read the diff before committing it.
func TestGoldenEmails(t *testing.T) {
	fx := fixtures()
	for k := range events.AccountKinds {
		if _, ok := fx[k]; !ok {
			t.Errorf("account kind %s has no fixture", k)
		}
	}
	for k := range events.UserNoticeKinds {
		if _, ok := fx[k]; !ok {
			t.Errorf("user notice kind %s has no fixture", k)
		}
	}
	names := make([]string, 0, len(fx))
	for k := range fx {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, kind := range names {
		m := fx[kind]
		r, err := notify.Render(m)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if strings.ContainsAny(r.Text, "!—–") || strings.ContainsAny(strings.TrimPrefix(r.HTML, "<!doctype html>"), "!—–") {
			t.Errorf("%s: an exclamation mark or a dash in the copy", kind)
		}
		for ext, got := range map[string]string{".html": r.HTML, ".txt": r.Text} {
			path := filepath.Join("testdata", kind+ext)
			if *updateGolden {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%s: %v (run with -update)", kind, err)
			}
			if string(want) != got {
				t.Errorf("%s%s differs from the golden file (run with -update and read the diff)\n--- got ---\n%s", kind, ext, got)
			}
		}
		// The test message is sent straight to the user, without the
		// outbox's unsubscribe link.
		transactional := events.AccountKinds[m.Kind] || kind == notify.TestKind
		if strings.Contains(r.Text, "Stop these emails") != !transactional || strings.Contains(r.HTML, "Stop these emails") != !transactional {
			t.Errorf("%s: unsubscribe line present=%v, transactional=%v", kind, !transactional, transactional)
		}
		if !strings.Contains(r.HTML, ">repose</a>") || !strings.Contains(r.HTML, `<a href="`+dash+`"`) || !strings.Contains(r.HTML, dash+"/workspace") || !strings.Contains(r.Text, dash) {
			t.Errorf("%s: header word, workspace link or dashboard link missing", kind)
		}
		if strings.Contains(r.HTML, "<img") {
			t.Errorf("%s: an image", kind)
		}
	}
}

// Tenant text is data: a summary with markup is escaped in the HTML and
// left alone in the text.
func TestRenderEscapesTenantText(t *testing.T) {
	m := notify.Message{Kind: "completed", Agent: "claude", Project: "<b>todo</b>", Summary: `<script>alert("x")</script> & done`, Email: "u@example.com", Dashboard: dash}
	r, err := notify.Render(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.HTML, "<script>") || strings.Contains(r.HTML, "<b>todo</b>") || !strings.Contains(r.HTML, "&lt;script&gt;") || !strings.Contains(r.HTML, "&amp; done") {
		t.Fatalf("html not escaped:\n%s", r.HTML)
	}
	if !strings.Contains(r.Text, `<script>alert("x")</script> & done`) {
		t.Fatalf("text altered:\n%s", r.Text)
	}
	// A payload field with markup is escaped too, and a missing field
	// renders without it.
	m = notify.Message{Kind: "trial_ending", Summary: `{"plan":"<i>solo</i>"}`, Email: "u@example.com", Dashboard: dash}
	if r, err = notify.Render(m); err != nil || strings.Contains(r.HTML, "<i>") || !strings.Contains(r.Text, "At the end of your free week") {
		t.Fatalf("payload: %v\n%s", err, r.HTML)
	}
	// A summary that is not JSON at all still renders.
	m = notify.Message{Kind: "payment_failed", Summary: "not json", Email: "u@example.com", Dashboard: dash}
	if r, err = notify.Render(m); err != nil || !strings.Contains(r.Text, "your plan") {
		t.Fatalf("non-JSON payload: %v\n%s", err, r.Text)
	}
}

// One Resend call carries html and text of the same content, and the
// subject is the rendered subject with nothing before it (I-934).
func TestEmailSendsHTMLAndText(t *testing.T) {
	var got struct {
		Subject string `json:"subject"`
		HTML    string `json:"html"`
		Text    string `json:"text"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	e := &notify.Email{APIKey: "re_test", URL: srv.URL}
	if err := e.Send(context.Background(), fixtures()["trial_ending"]); err != nil {
		t.Fatal(err)
	}
	if got.Subject != "Your free week ends soon" {
		t.Fatalf("subject %q", got.Subject)
	}
	if !strings.HasPrefix(got.HTML, "<!doctype html>") || !strings.Contains(got.HTML, "$29.00") || !strings.Contains(got.Text, "$29.00") || !strings.Contains(got.Text, "4 October 2026 at 14:00 UTC") {
		t.Fatalf("html:\n%s\ntext:\n%s", got.HTML, got.Text)
	}
}

// TestMetaInTheUsersZone: the question and done emails print times in the
// user's zone, as the pause notice does, and in UTC when none is set.
func TestMetaInTheUsersZone(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no tzdata")
	}
	at := time.Date(2026, 9, 28, 18, 0, 0, 0, time.UTC)
	m := notify.Message{Kind: "agent_question", Agent: "claude", Window: "main", Project: "todo-app", Summary: "ok?", Email: "u@example.com", Dashboard: dash, At: at, Loc: berlin,
		Question: &notify.QuestionLinks{ID: uuid.New(), Expires: at.Add(30 * time.Minute)}}
	r, err := notify.Render(m)
	if err != nil {
		t.Fatal(err)
	}
	if want := "claude · main · asked 28 Sep 20:00 CEST · open until 20:30 CEST"; !strings.Contains(r.Text, want) {
		t.Fatalf("no %q in\n%s", want, r.Text)
	}
}

// TestOutboxPassesTheUsersZone: the outbox hands the user's tz to the
// message.
func TestOutboxPassesTheUsersZone(t *testing.T) {
	h := newOutboxEnv(t)
	if _, err := h.pool.Exec(h.ctx, "update users set tz = 'Europe/Berlin'"); err != nil {
		t.Fatal(err)
	}
	h.insert("agent_done", "main")
	h.pass(h.now.Add(time.Second))
	if len(h.sent.sent) != 1 || h.sent.sent[0].Loc == nil || h.sent.sent[0].Loc.String() != "Europe/Berlin" {
		t.Fatalf("sent %+v", h.sent.sent)
	}
}

func TestCloudTrialEmailCopy(t *testing.T) {
	cases := []struct {
		name        string
		kind        string
		payload     map[string]any
		wantSubject string
		wantInText  string
	}{
		{
			name:        "trial_ending",
			kind:        "pass_ending",
			payload:     map[string]any{"plan": "solo", "amount_cents": 2900, "ends_at": "2026-12-27T14:00:00Z", "trial": true},
			wantSubject: "Your repose free trial ends soon",
			wantInText:  "Your Solo free trial ends 27 December 2026",
		},
		{
			name:        "trial_ended",
			kind:        "pass_ended",
			payload:     map[string]any{"plan": "solo", "amount_cents": 2900, "ends_at": "2026-12-27T14:00:00Z", "retention_until": "2027-01-26T14:00:00Z", "stopped": 1, "trial": true},
			wantSubject: "Your repose free trial ended",
			wantInText:  "Your Solo free trial ended",
		},
		{
			name:        "trial_egress_stopped",
			kind:        "egress_stopped",
			payload:     map[string]any{"plan": "solo", "egress_gb": 25.4, "limit_gb": 25, "until": "2026-12-27T14:00:00Z", "pass": true, "trial": true},
			wantSubject: "Your machines were stopped: egress limit",
			wantInText:  "your Solo free trial's 25 GB cap",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := json.Marshal(tc.payload)
			m := notify.Message{Kind: tc.kind, Summary: string(b), Email: "u@example.com", Dashboard: dash}
			if got := notify.Subject(m); got != tc.wantSubject {
				t.Fatalf("Subject = %q, want %q", got, tc.wantSubject)
			}
			r, err := notify.Render(m)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(r.Text, tc.wantInText) || !strings.Contains(strings.ReplaceAll(r.HTML, "&#39;", "'"), tc.wantInText) {
				t.Fatalf("missing %q in text/html:\n%s", tc.wantInText, r.Text)
			}
			if strings.ContainsAny(r.Text, "!—–") || strings.ContainsAny(strings.TrimPrefix(r.HTML, "<!doctype html>"), "!—–") {
				t.Fatalf("copy contains forbidden punctuation:\n%s", r.Text)
			}
		})
	}
}
