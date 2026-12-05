package httpapi_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/api/slack"
	"github.com/heracraft/repose/internal/api/store"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/obs"
)

const (
	slackBotToken = "xoxb-test-bot-token-0123456789"
	slackSecret   = "signing-secret-for-tests"
	slackTeam     = "T0TEST"
	slackOwner    = "U0OWNER"
)

// fakeSlackAPI answers the Web API methods repose calls and records them.
type fakeSlackAPI struct {
	mu    sync.Mutex
	calls []string
	posts []map[string]any
	said  []map[string]any // response_url posts
	srv   *httptest.Server
}

func newFakeSlackAPI(t *testing.T) *fakeSlackAPI {
	f := &fakeSlackAPI{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/")
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, method)
		f.mu.Unlock()
		if strings.HasPrefix(method, "respond/") {
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			f.mu.Lock()
			f.said = append(f.said, m)
			f.mu.Unlock()
			return
		}
		if method != "oauth.v2.access" && r.Header.Get("Authorization") != "Bearer "+slackBotToken {
			_, _ = io.WriteString(w, `{"ok":false,"error":"invalid_auth"}`)
			return
		}
		switch method {
		case "oauth.v2.access":
			_, _ = io.WriteString(w, `{"ok":true,"access_token":"`+slackBotToken+`","token_type":"bot","app_id":"A0APP","bot_user_id":"B0BOT","team":{"id":"`+slackTeam+`","name":"Acme"},"authed_user":{"id":"`+slackOwner+`"}}`)
		case "chat.postMessage", "chat.update":
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			f.mu.Lock()
			f.posts = append(f.posts, m)
			f.mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true,"channel":"D0DM","ts":"1700000000.000100"}`)
		case "conversations.list":
			_, _ = io.WriteString(w, `{"ok":true,"channels":[{"id":"C0GENERAL1","name":"general"},{"id":"G0PRIVATE1","name":"ops","is_private":true,"is_member":false}],"response_metadata":{"next_cursor":""}}`)
		case "conversations.info":
			_ = r.ParseForm()
			if r.Form.Get("channel") == "C0GENERAL1" {
				_, _ = io.WriteString(w, `{"ok":true,"channel":{"id":"C0GENERAL1","name":"general"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"ok":false,"error":"channel_not_found"}`)
		default:
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSlackAPI) called(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == method {
			n++
		}
	}
	return n
}

type slackEnv struct {
	*env
	fake *fakeSlackAPI
	svc  *slack.Service
	ob   *notify.Outbox
	tok  string
	uid  uuid.UUID
}

func newSlackEnv(t *testing.T) *slackEnv {
	fake := newFakeSlackAPI(t)
	var svc *slack.Service
	var ob *notify.Outbox
	e := newEnvWith(t, nil, func(d *httpapi.Deps) {
		svc = slack.NewService(d.Pool, d.Secrets, slack.Config{ClientID: "1.2", ClientSecret: "client-secret", SigningSecret: slackSecret,
			APIBase: "https://api.test", Dashboard: "https://dash.test", WebAPI: fake.srv.URL}, obs.Nop(obs.ComponentAPI))
		svc.Pace = time.Millisecond
		d.Slack = svc
		ob = notify.New(d.Pool, map[string]notify.Sender{"slack": &notify.Slack{Svc: svc}, "email": notify.SenderFunc(func(context.Context, notify.Message) error { return nil })}, d.Metrics, d.Log)
		ob.QuestionCardPosted = d.Questions.ReplyIfClosed
		d.Outbox = ob
	})
	se := &slackEnv{env: e, fake: fake, svc: svc, ob: ob}
	se.tok = e.signIn(t, "sub-slack", "slacker")
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select id from users where logto_sub = 'sub-slack'").Scan(&se.uid); err != nil {
		t.Fatal(err)
	}
	return se
}

// install runs Add to Slack: the install route's link, then Slack's
// redirect back with a code.
func (se *slackEnv) install(t *testing.T) {
	t.Helper()
	r := se.do(t, se.tok, "POST", "/me/slack/install", nil)
	if r.status != 200 {
		t.Fatalf("install: %d %s", r.status, r.raw)
	}
	u, err := url.Parse(r.body["url"].(string))
	if err != nil || u.Host != "slack.com" || u.Query().Get("client_id") != "1.2" || u.Query().Get("redirect_uri") != "https://api.test/v1/slack/oauth" ||
		!strings.Contains(u.Query().Get("scope"), "chat:write") {
		t.Fatalf("install url: %s", r.raw)
	}
	res := se.get(t, "/slack/oauth?code=abc&state="+url.QueryEscape(u.Query().Get("state")))
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "https://dash.test/settings/notifications?slack=connected" {
		t.Fatalf("oauth: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
}

func (se *slackEnv) get(t *testing.T, path string) *http.Response {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Get(se.api.URL + "/v1" + path)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res
}

// signed posts body to a Slack route with a signature made at ts.
func (se *slackEnv) signed(t *testing.T, path string, body []byte, ts time.Time, secret string) resp {
	t.Helper()
	stamp, sig := slack.Sign(secret, ts, body)
	return se.doRaw(t, "POST", path, body, map[string]string{"X-Slack-Request-Timestamp": stamp, "X-Slack-Signature": sig, "Content-Type": "application/x-www-form-urlencoded"})
}

func (se *slackEnv) interact(t *testing.T, payload map[string]any) resp {
	t.Helper()
	b, _ := json.Marshal(payload)
	return se.signed(t, "/slack/interactivity", []byte(url.Values{"payload": {string(b)}}.Encode()), time.Now(), slackSecret)
}

// ask raises a question on a project of the user's through the host
// stream's entry, as a guest's repose-ask does.
func (se *slackEnv) ask(t *testing.T, options []string) uuid.UUID {
	t.Helper()
	u, err := store.GetUser(se.h.Ctx, se.h.Pool, se.uid)
	if err != nil {
		t.Fatal(err)
	}
	var pid uuid.UUID
	err = se.h.Pool.QueryRow(se.h.Ctx, "select id from projects where user_id = $1 limit 1", se.uid).Scan(&pid)
	if err != nil {
		pid = se.h.NewProject(u, "todo-app", "large").ID
	}
	gid := uuid.New()
	if _, err := se.h.Pool.Exec(se.h.Ctx, "update projects set guest_id = $2, state = 'running' where id = $1", pid, gid); err != nil {
		t.Fatal(err)
	}
	qid := uuid.Must(uuid.NewV7())
	if err := se.h.Questions.OnQuestion(se.h.Ctx, time.Now(), &hostdv1.AgentQuestion{GuestId: gid.String(), QuestionId: qid.String(), Agent: "claude", Text: "Drop the legacy table?", Options: options, TimeoutS: 600}); err != nil {
		t.Fatal(err)
	}
	return qid
}

func (se *slackEnv) question(t *testing.T, qid uuid.UUID) (state, answer, via string) {
	t.Helper()
	var a, v *string
	if err := se.h.Pool.QueryRow(se.h.Ctx, "select state, answer, answered_via from questions where id = $1", qid).Scan(&state, &a, &v); err != nil {
		t.Fatal(err)
	}
	if a != nil {
		answer = *a
	}
	if v != nil {
		via = *v
	}
	return
}

// Add to Slack stores the bot token as ciphertext and nothing returns or
// logs it; GET /me shows the workspace and a DM (DECISIONS I-1800).
func TestSlackInstall(t *testing.T) {
	se := newSlackEnv(t)
	if r := se.do(t, se.tok, "GET", "/me", nil); r.body["notify"].(map[string]any)["slack"] != nil {
		t.Fatalf("slack before install: %s", r.raw)
	}
	se.install(t)
	r := se.do(t, se.tok, "GET", "/me", nil)
	sl, _ := r.body["notify"].(map[string]any)["slack"].(map[string]any)
	if sl == nil || sl["workspace"] != "Acme" || sl["channel"] != nil || sl["broken_at"] != nil {
		t.Fatalf("slack after install: %s", r.raw)
	}
	var ct []byte
	if err := se.h.Pool.QueryRow(se.h.Ctx, "select ciphertext from slack_installs where user_id = $1", se.uid).Scan(&ct); err != nil || strings.Contains(string(ct), slackBotToken) {
		t.Fatalf("token stored in the clear (%v)", err)
	}
	if strings.Contains(string(r.raw), slackBotToken) || strings.Contains(se.logs.String(), slackBotToken) {
		t.Fatal("the bot token reached an answer or a log line")
	}
	// A forged or expired state is refused without storing anything.
	res := se.get(t, "/slack/oauth?code=abc&state=forged.state")
	if !strings.HasSuffix(res.Header.Get("Location"), "slack=expired") {
		t.Fatalf("forged state: %s", res.Header.Get("Location"))
	}
	if res := se.get(t, "/slack/oauth?error=access_denied&state=x"); !strings.HasSuffix(res.Header.Get("Location"), "slack=cancelled") {
		t.Fatalf("cancel: %s", res.Header.Get("Location"))
	}
	// A channel: by name, then a private one the bot is not in, then DM.
	if r := se.do(t, se.tok, "PATCH", "/me", map[string]any{"notify": map[string]any{"slack_channel": "#general"}}); r.status != 200 ||
		r.body["notify"].(map[string]any)["slack"].(map[string]any)["channel"].(map[string]any)["id"] != "C0GENERAL1" {
		t.Fatalf("channel: %d %s", r.status, r.raw)
	}
	if r := se.do(t, se.tok, "PATCH", "/me", map[string]any{"notify": map[string]any{"slack_channel": "nope"}}); r.status != 400 {
		t.Fatalf("unknown channel: %d %s", r.status, r.raw)
	}
	if r := se.do(t, se.tok, "PATCH", "/me", map[string]any{"notify": map[string]any{"slack_channel": "dm"}}); r.status != 200 ||
		r.body["notify"].(map[string]any)["slack"].(map[string]any)["channel"] != nil {
		t.Fatalf("dm: %d %s", r.status, r.raw)
	}
	if r := se.do(t, se.tok, "PATCH", "/me", map[string]any{"notify": map[string]any{"slack": "on"}}); r.status != 400 {
		t.Fatalf("slack: on through PATCH: %d %s", r.status, r.raw)
	}
	// Remove: uninstalled in Slack, gone here.
	if r := se.do(t, se.tok, "PATCH", "/me", map[string]any{"notify": map[string]any{"slack": nil}}); r.status != 200 || r.body["notify"].(map[string]any)["slack"] != nil {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}
	if se.fake.called("apps.uninstall") != 1 {
		t.Fatal("remove did not uninstall the app")
	}
}

// Requests that do not carry Slack's signature, or carry an old one, are
// refused before anything is read from them.
func TestSlackForged(t *testing.T) {
	se := newSlackEnv(t)
	body := []byte(`{"type":"url_verification","challenge":"c123"}`)
	if r := se.signed(t, "/slack/events", body, time.Now(), slackSecret); r.status != 200 || string(r.raw) != "c123" {
		t.Fatalf("challenge: %d %s", r.status, r.raw)
	}
	if r := se.signed(t, "/slack/events", body, time.Now(), "wrong-secret"); r.status != 401 {
		t.Fatalf("bad signature: %d", r.status)
	}
	if r := se.signed(t, "/slack/events", body, time.Now().Add(-6*time.Minute), slackSecret); r.status != 401 {
		t.Fatalf("old timestamp: %d", r.status)
	}
	if r := se.doRaw(t, "POST", "/slack/interactivity", []byte("payload={}"), nil); r.status != 401 {
		t.Fatalf("unsigned: %d", r.status)
	}
}

// A button answers the question as answered_via slack, only for the Slack
// user who added the app; anyone else is told so, privately.
func TestSlackButtons(t *testing.T) {
	se := newSlackEnv(t)
	se.install(t)
	qid := se.ask(t, []string{"yes", "no"})
	press := func(user string, opt string) resp {
		return se.interact(t, map[string]any{"type": "block_actions", "team": map[string]any{"id": slackTeam}, "user": map[string]any{"id": user},
			"response_url": se.fake.srv.URL + "/respond/1", "actions": []any{map[string]any{"action_id": "answer_" + opt, "value": qid.String() + ":" + opt}}})
	}
	if r := press("U0STRANGER", "0"); r.status != 200 {
		t.Fatalf("stranger: %d", r.status)
	}
	if st, _, _ := se.question(t, qid); st != "pending" {
		t.Fatalf("a stranger's press answered: %s", st)
	}
	se.fake.mu.Lock()
	said := len(se.fake.said) == 1 && se.fake.said[0]["response_type"] == "ephemeral" && strings.Contains(se.fake.said[0]["text"].(string), "Only the person who added Repose")
	se.fake.mu.Unlock()
	if !said {
		t.Fatalf("no ephemeral refusal: %v", se.fake.said)
	}
	if r := press(slackOwner, "1"); r.status != 200 {
		t.Fatalf("owner: %d", r.status)
	}
	if st, a, via := se.question(t, qid); st != "answered" || a != "no" || via != "slack" {
		t.Fatalf("after the owner's press: %s %s %s", st, a, via)
	}
	// A second press is told how it closed.
	_ = press(slackOwner, "0")
	if st, a, _ := se.question(t, qid); st != "answered" || a != "no" {
		t.Fatalf("second press changed it: %s %s", st, a)
	}
}

// A free question's Answer opens the dialog; its submission answers, and
// a stranger's is refused inside the dialog.
func TestSlackModal(t *testing.T) {
	se := newSlackEnv(t)
	se.install(t)
	qid := se.ask(t, nil)
	r := se.interact(t, map[string]any{"type": "block_actions", "trigger_id": "trig", "team": map[string]any{"id": slackTeam}, "user": map[string]any{"id": slackOwner},
		"actions": []any{map[string]any{"action_id": "write", "value": qid.String()}}})
	if r.status != 200 || se.fake.called("views.open") != 1 {
		t.Fatalf("answer button: %d, views.open %d", r.status, se.fake.called("views.open"))
	}
	submit := func(user, text string) resp {
		return se.interact(t, map[string]any{"type": "view_submission", "team": map[string]any{"id": slackTeam}, "user": map[string]any{"id": user},
			"view": map[string]any{"callback_id": "repose_answer", "private_metadata": qid.String(),
				"state": map[string]any{"values": map[string]any{"answer": map[string]any{"text": map[string]any{"value": text}}}}}})
	}
	if r := submit("U0STRANGER", "drop it"); r.status != 200 || !strings.Contains(string(r.raw), "Only the person who added Repose") {
		t.Fatalf("stranger submit: %d %s", r.status, r.raw)
	}
	if r := submit(slackOwner, "  "); !strings.Contains(string(r.raw), "Write an answer first") {
		t.Fatalf("empty submit: %s", r.raw)
	}
	if r := submit(slackOwner, "keep it, archive instead"); r.status != 200 || len(r.raw) != 0 {
		t.Fatalf("submit: %d %s", r.status, r.raw)
	}
	if st, a, via := se.question(t, qid); st != "answered" || a != "keep it, archive instead" || via != "slack" {
		t.Fatalf("after submit: %s %q %s", st, a, via)
	}
	if strings.Contains(se.logs.String(), "archive instead") {
		t.Fatal("a log line carries the answer")
	}
}

// app_uninstalled marks the install broken once and writes one email;
// nothing is queued for Slack after.
func TestSlackUninstalled(t *testing.T) {
	se := newSlackEnv(t)
	se.install(t)
	ev := []byte(`{"type":"event_callback","team_id":"` + slackTeam + `","event":{"type":"app_uninstalled"}}`)
	for range 2 {
		if r := se.signed(t, "/slack/events", ev, time.Now(), slackSecret); r.status != 200 {
			t.Fatalf("event: %d", r.status)
		}
	}
	var broken *time.Time
	var mails int
	if err := se.h.Pool.QueryRow(se.h.Ctx, "select broken_at from slack_installs where user_id = $1", se.uid).Scan(&broken); err != nil || broken == nil {
		t.Fatalf("not broken: %v", err)
	}
	if err := se.h.Pool.QueryRow(se.h.Ctx, "select count(*) from events where user_id = $1 and kind = 'notify_channel_broken' and summary like '%slack%'", se.uid).Scan(&mails); err != nil || mails != 1 {
		t.Fatalf("broken emails: %d %v", mails, err)
	}
	r := se.do(t, se.tok, "GET", "/me", nil)
	if sl := r.body["notify"].(map[string]any)["slack"].(map[string]any); sl["broken_at"] == nil {
		t.Fatalf("GET /me: %s", r.raw)
	}
}

// A question's Slack message is recorded when it posts; answered on the
// dashboard, the message is updated in place to say so and loses its
// buttons; `notify test` reaches Slack (DECISIONS I-1800).
func TestSlackCloseUpdatesMessage(t *testing.T) {
	se := newSlackEnv(t)
	se.install(t)
	qid := se.ask(t, []string{"yes", "no"})
	if _, err := se.ob.Once(se.h.Ctx); err != nil {
		t.Fatal(err)
	}
	if se.fake.called("chat.postMessage") != 1 {
		t.Fatalf("posts: %v", se.fake.calls)
	}
	se.fake.mu.Lock()
	post, _ := json.Marshal(se.fake.posts[0])
	se.fake.mu.Unlock()
	if !strings.Contains(string(post), `"channel":"`+slackOwner+`"`) || !strings.Contains(string(post), `"answer_1"`) {
		t.Fatalf("post: %s", post)
	}
	var ts string
	if err := se.h.Pool.QueryRow(se.h.Ctx, "select ts from slack_messages where question_id = $1", qid).Scan(&ts); err != nil || ts == "" {
		t.Fatalf("message not recorded: %v", err)
	}
	var pid uuid.UUID
	_ = se.h.Pool.QueryRow(se.h.Ctx, "select project_id from questions where id = $1", qid).Scan(&pid)
	if r := se.do(t, se.tok, "POST", "/projects/"+pid.String()+"/questions/"+qid.String()+"/answer", map[string]any{"answer": "yes"}); r.status != 200 {
		t.Fatalf("dashboard answer: %d %s", r.status, r.raw)
	}
	if _, err := se.ob.Once(se.h.Ctx); err != nil {
		t.Fatal(err)
	}
	if se.fake.called("chat.update") != 1 {
		t.Fatalf("no update: %v", se.fake.calls)
	}
	se.fake.mu.Lock()
	upd, _ := json.Marshal(se.fake.posts[len(se.fake.posts)-1])
	se.fake.mu.Unlock()
	if !strings.Contains(string(upd), "Answered yes from the dashboard") || strings.Contains(string(upd), `"actions"`) || !strings.Contains(string(upd), `"ts":"1700000000.000100"`) {
		t.Fatalf("update: %s", upd)
	}
	if r := se.do(t, se.tok, "POST", "/me/notify-test", nil); r.status != 200 || r.body["slack"] != "ok" {
		t.Fatalf("notify test: %d %s", r.status, r.raw)
	}
	// Broken: nothing more is queued for Slack.
	se.svc.MarkBroken(se.h.Ctx, se.uid, "test")
	_ = se.ask(t, []string{"a", "b"})
	var n int
	if err := se.h.Pool.QueryRow(se.h.Ctx, "select count(*) from events_outbox where channel = 'slack'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("slack rows while broken: %d %v", n, err)
	}
}
