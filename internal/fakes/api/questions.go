package api

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	cn "github.com/heracraft/repose/internal/connectors"
)

// Question is a repose-ask question as docs/interfaces/api.md
// "Questions" shows it (DECISIONS I-245).
type Question struct {
	ID          string     `json:"id"`
	ProjectID   string     `json:"project_id"`
	Project     string     `json:"project"`
	Agent       string     `json:"agent"`
	Window      string     `json:"window,omitempty"`
	Text        string     `json:"text"`
	Options     []string   `json:"options"`
	State       string     `json:"state"`
	Answer      *string    `json:"answer"`
	AnsweredVia *string    `json:"answered_via"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	AnsweredAt  *time.Time `json:"answered_at"`
	// Secret is the named secret the question asks for (DECISIONS I-929).
	Secret string `json:"secret,omitempty"`
	// Link is the agent's `--link` (DECISIONS I-931).
	Link map[string]string `json:"link,omitempty"`
	// Grant is a `repose-ask --grant` (DECISIONS I-1852).
	Grant *QuestionGrant `json:"grant,omitempty"`
}

// QuestionGrant is what a grant question asks for, as the api shows it.
type QuestionGrant struct {
	ConnectorID      string `json:"connector_id"`
	Connector        string `json:"connector"`
	Kind             string `json:"kind"`
	Scope            string `json:"scope"`
	ScopeDescription string `json:"scope_description,omitempty"`
	DurationS        int    `json:"duration_s"`
	Repeat           bool   `json:"repeat"`
	Confirm          bool   `json:"confirm"`
	RecentGrants     int    `json:"recent_grants"`
	// Repo and Repos: what a GitHub grant reaches, as the api says it
	// (DECISIONS I-1882).
	Repo  string `json:"repo,omitempty"`
	Repos int    `json:"repos,omitempty"`
}

// AddGrantQuestion has the project's guest ask for a grant of the
// account's connector, as `repose-ask --grant NAME --scope S --for D
// REASON` would (DECISIONS I-1852): a repeat of a grant this project had
// gets Grant and Deny as its options, a first none (the dashboard
// confirms it). An unknown connector is an error, which the api answers
// no_connector.
func (f *Fake) AddGrantQuestion(projectID, agent, connector, scope string, durationS int, text string, timeout time.Duration) (Question, error) {
	f.mu.Lock()
	p, ok := f.projects[projectID]
	if !ok {
		f.mu.Unlock()
		return Question{}, fmt.Errorf("project %s not found", projectID)
	}
	c := f.connectorByName(p.owner, connector)
	if c == nil {
		f.mu.Unlock()
		return Question{}, fmt.Errorf("no connector %s", connector)
	}
	if e := f.ghModeOff(c); e != nil {
		f.mu.Unlock()
		return Question{}, fmt.Errorf("%s: %s", e.Code, e.Message)
	}
	d := cn.Lookup(cn.Kind(c.Kind))
	if scope == "" {
		for _, sc := range d.Scopes {
			if d.ScopeUsable(sc.Name, c.Inputs) {
				scope = sc.Name
				break
			}
		}
	}
	if durationS == 0 {
		durationS = cn.DefaultGrantSeconds
	}
	g := &QuestionGrant{ConnectorID: c.ID, Connector: c.Name, Kind: c.Kind, Scope: scope, DurationS: durationS}
	for _, sc := range d.Scopes {
		if sc.Name == scope {
			g.ScopeDescription = sc.Description
		}
	}
	g.Confirm = d.Confirms(scope)
	g.Repeat = !g.Confirm
	if c.Kind == string(cn.KindGitHub) && !d.IsNarrow(scope) {
		var refs []cn.RepoRef
		for _, r := range c.Repositories {
			refs = append(refs, cn.RepoRef{Name: r.Name, Push: r.Push})
		}
		repo, _, n := cn.GitHubReach(p.RemoteURL, scope, refs)
		if repo != "" {
			g.Repo = repo
		} else {
			g.Repos = n
		}
	}
	for _, x := range f.cstate().grants {
		if x.ConnectorID == c.ID && x.ProjectID == p.ID {
			if x.StartsAt.After(time.Now().Add(-30 * 24 * time.Hour)) {
				g.RecentGrants++
			}
		}
	}
	// As the api: a second ask while one is open closes duplicate; a
	// Deny closes only its own question (I-2051).
	closeAs := ""
	for _, q := range f.questions {
		if q.Grant != nil && q.ProjectID == p.ID && q.Grant.ConnectorID == c.ID && f.pendingNow(q) {
			closeAs = "duplicate"
		}
	}
	// As the api (I-2051): the sixth counted grant ask in a minute is
	// closed rate_limited, its answer the seconds to wait, with no event
	// and never listed.
	if closeAs == "" {
		if wait := f.grantAskWait(p.ID); wait > 0 {
			now := f.now()
			a := strconv.Itoa(wait)
			if agent == "" {
				agent = "shell"
			}
			q := &Question{ID: f.nextID(), ProjectID: p.ID, Project: p.Slug, Agent: agent, Window: agent, Text: text, Options: []string{},
				State: "rate_limited", Answer: &a, CreatedAt: now, ExpiresAt: now, AnsweredAt: &now, Grant: g}
			f.questions = append(f.questions, q)
			f.mu.Unlock()
			return *q, nil
		}
	}
	f.mu.Unlock()
	// As the api (I-1876): one tap for every grant, Deny alone for a
	// Confirm scope.
	opts := []string{"Grant", "Deny"}
	if g.Confirm {
		opts = []string{"Deny"}
	}
	q, err := f.AddQuestion(projectID, agent, text, opts, timeout)
	if err != nil {
		return q, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, x := range f.questions {
		if x.ID == q.ID {
			x.Grant = g
			if closeAs != "" {
				now := f.now()
				x.State, x.AnsweredAt = closeAs, &now
			}
			return *x, nil
		}
	}
	return q, nil
}

// AddQuestion has the project's guest ask a question, as a repose-ask in
// it would: a pending question and its agent_question event. A zero
// timeout is 30 minutes.
func (f *Fake) AddQuestion(projectID, agent, text string, options []string, timeout time.Duration) (Question, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.projects[projectID]
	if !ok || p.destroyed {
		return Question{}, fmt.Errorf("project %s not found", projectID)
	}
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	if agent == "" {
		agent = "shell"
	}
	if options == nil {
		options = []string{}
	}
	now := f.now()
	q := &Question{ID: f.nextID(), ProjectID: p.ID, Project: p.Slug, Agent: agent, Window: agent, Text: text, Options: options,
		State: "pending", CreatedAt: now, ExpiresAt: now.Add(timeout)}
	f.questions = append(f.questions, q)
	f.event(p, "agent_question", agent, text)
	return *q, nil
}

// AddSecretQuestion has the project's guest ask for the named secret, as
// `repose-ask --secret NAME REASON` would (DECISIONS I-929).
func (f *Fake) AddSecretQuestion(projectID, agent, name, text string, timeout time.Duration) (Question, error) {
	if !secretNameRe.MatchString(name) {
		return Question{}, fmt.Errorf("%q is not a secret name", name)
	}
	q, err := f.AddQuestion(projectID, agent, text, nil, timeout)
	if err != nil {
		return q, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.questions {
		if c.ID == q.ID {
			c.Secret = name
			return *c, nil
		}
	}
	return q, nil
}

// SecretAnswer is the value a secret question's answer stored, as bytes,
// and whether one did: the fake keeps it so a test can check what the
// dashboard sent. The real api keeps no value outside the secrets table.
func (f *Fake) SecretAnswer(questionID string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.secretAnswers[questionID]
	return v, ok
}

// CloseQuestion closes a pending question from the guest's side, as
// guestd's close with a reason does (DECISIONS I-690): state is
// cancelled (the default) or expired; reason terminal makes it answered
// with no answer via terminal, withdrawn makes it cancelled via agent,
// any other reason is a plain close. A question no longer pending is
// left as it is. Reason terminal on a grant question is refused: guestd
// leaves a grant ask open on a prompt (DECISIONS I-2068).
func (f *Fake) CloseQuestion(questionID, state, reason string) (Question, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, q := range f.questions {
		if q.ID != questionID {
			continue
		}
		if !f.pendingNow(q) {
			return *q, nil
		}
		if state == "" {
			state = "cancelled"
		}
		if state != "cancelled" && state != "expired" {
			return Question{}, fmt.Errorf("state %q is not cancelled or expired", state)
		}
		if reason == "terminal" && q.Grant != nil {
			return Question{}, fmt.Errorf("question %s is a grant ask, which a prompt never closes", questionID)
		}
		now := f.now()
		q.State = state
		switch reason {
		case "terminal":
			via := "terminal"
			q.State, q.AnsweredVia, q.AnsweredAt = "answered", &via, &now
		case "withdrawn":
			via := "agent"
			q.AnsweredVia, q.AnsweredAt = &via, &now
		}
		return *q, nil
	}
	return Question{}, fmt.Errorf("question %s not found", questionID)
}

// Questions returns every question the fake holds, oldest first.
func (f *Fake) Questions() []Question {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Question, 0, len(f.questions))
	for _, q := range f.questions {
		out = append(out, *q)
	}
	return out
}

// ReplyToken is the fake's reply-link token for option opt of a question:
// unsigned, since only the real api signs.
func ReplyToken(questionID string, opt int) string { return fmt.Sprintf("fake.%s.%d", questionID, opt) }

// grantAskWait mirrors the api's ask limit (I-2051): 0 when the project
// may ask for another grant, else the whole seconds until the oldest of
// its last 5 counted grant asks is a minute old. Counted: asks put to the
// owner, in any state since; not duplicate, no_connector or rate_limited.
func (f *Fake) grantAskWait(projectID string) int {
	const limit, window = 5, time.Minute
	now := f.now()
	var times []time.Time
	for i := len(f.questions) - 1; i >= 0; i-- {
		q := f.questions[i]
		if q.Grant == nil || q.ProjectID != projectID || !q.CreatedAt.After(now.Add(-window)) {
			continue
		}
		switch q.State {
		case "pending", "answered", "cancelled", "expired":
			times = append(times, q.CreatedAt)
		}
	}
	if len(times) < limit {
		return 0
	}
	sort.Slice(times, func(i, j int) bool { return times[i].After(times[j]) })
	left := times[limit-1].Add(window).Sub(now)
	if wait := int((left + time.Second - 1) / time.Second); wait > 1 {
		return wait
	}
	return 1
}

func (f *Fake) pendingNow(q *Question) bool {
	if q.State == "pending" && !q.ExpiresAt.After(f.now()) {
		q.State = "expired"
	}
	return q.State == "pending"
}

func (f *Fake) listOf(u *userRec, projectID string, pendingOnly bool, limit int) []Question {
	out := []Question{}
	for i := len(f.questions) - 1; i >= 0; i-- {
		q := f.questions[i]
		p := f.projects[q.ProjectID]
		if p == nil || p.owner != u.ID || p.destroyed || (projectID != "" && q.ProjectID != projectID) {
			continue
		}
		pending := f.pendingNow(q)
		if (pendingOnly && !pending) || q.State == "rate_limited" {
			continue
		}
		out = append(out, *q)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].State == "pending" && out[j].State != "pending" })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (f *Fake) listQuestions(w http.ResponseWriter, r *http.Request) *apiError {
	writeJSON(w, http.StatusOK, map[string]any{"questions": f.listOf(userFrom(r), "", r.URL.Query().Get("state") != "all", 50)})
	return nil
}

func (f *Fake) listProjectQuestions(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.projectAny(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	writeJSON(w, http.StatusOK, map[string]any{"questions": f.listOf(userFrom(r), p.ID, r.URL.Query().Get("state") == "pending", 20)})
	return nil
}

func (f *Fake) findQuestion(u *userRec, projectID, qid string) (*Question, *apiError) {
	if _, e := f.projectAny(u, projectID); e != nil {
		return nil, e
	}
	for _, q := range f.questions {
		if q.ID == qid && q.ProjectID == projectID {
			return q, nil
		}
	}
	return nil, notFound("question")
}

func describe(q *Question) string {
	via := ""
	if q.AnsweredVia != nil {
		via = *q.AnsweredVia
	}
	switch q.State {
	case "answered":
		if q.Secret != "" && via != "terminal" {
			return "already answered: " + q.Secret + " is saved"
		}
		if via == "terminal" || q.Answer == nil {
			return "answered in the terminal"
		}
		return "already answered: " + *q.Answer
	case "expired":
		return "this question has expired"
	case "cancelled":
		if via == "agent" {
			return "withdrawn by the agent"
		}
		return "this question was cancelled"
	}
	return "this question was closed"
}

// answer applies the documented rules: pending only, options enforced
// case-insensitively, first answer wins.
func (f *Fake) answer(q *Question, answer, via string) *apiError {
	if !f.pendingNow(q) {
		return errf("conflict", "%s", describe(q)).withDetail(map[string]any{"question": *q})
	}
	if q.Secret != "" {
		return invalid("this question asks for the secret %s: send its value", q.Secret).withDetail(map[string]any{"secret": q.Secret})
	}
	if q.Grant != nil {
		return f.answerGrant(q, answer, via)
	}
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return invalid("answer is required")
	}
	if len(q.Options) > 0 {
		match := ""
		for _, o := range q.Options {
			if strings.EqualFold(o, answer) {
				match = o
			}
		}
		if match == "" {
			return invalid("the answer must be one of the options").withDetail(map[string]any{"options": q.Options})
		}
		answer = match
	}
	now := f.now()
	q.State, q.Answer, q.AnsweredVia, q.AnsweredAt = "answered", &answer, &via, &now
	return nil
}

func (f *Fake) answerQuestion(w http.ResponseWriter, r *http.Request) *apiError {
	q, e := f.findQuestion(userFrom(r), r.PathValue("id"), r.PathValue("qid"))
	if e != nil {
		return e
	}
	var body struct {
		Answer string  `json:"answer"`
		Value  *string `json:"value"`
		Via    string  `json:"via"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	via := body.Via
	if via != "cli" {
		via = "dashboard"
	}
	// As the api: no API token answers a grant question (I-1852).
	if q.Grant != nil && tokenFrom(r) != nil {
		return errf("forbidden", "An API token cannot answer a grant question. Log in for that.").withDetail(map[string]any{"reason": "token_never"})
	}
	if body.Value != nil {
		if e := f.answerSecret(q, *body.Value, via); e != nil {
			return e
		}
		writeJSON(w, http.StatusOK, *q)
		return nil
	}
	if e := f.answer(q, body.Answer, via); e != nil {
		return e
	}
	writeJSON(w, http.StatusOK, *q)
	return nil
}

// answerSecret stores a secret question's value as the project's secret
// of its name and closes the question with no answer text, as the api's
// AnswerSecret does.
func (f *Fake) answerSecret(q *Question, encoded, via string) *apiError {
	if q.Secret == "" {
		return invalid("this question takes a written answer, not a secret")
	}
	if !f.pendingNow(q) {
		return errf("conflict", "%s", describe(q)).withDetail(map[string]any{"question": *q})
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return invalid("value must be base64")
	}
	if len(raw) == 0 {
		return invalid("value is required")
	}
	if len(raw) > 64<<10 {
		return invalid("value exceeds 64 KB")
	}
	p := f.projects[q.ProjectID]
	now := f.now()
	if s, ok := p.secrets[q.Secret]; ok {
		s.UpdatedAt = now
	} else {
		p.secrets[q.Secret] = &SecretMeta{Name: q.Secret, CreatedAt: now, UpdatedAt: now}
	}
	if f.secretAnswers == nil {
		f.secretAnswers = map[string][]byte{}
	}
	f.secretAnswers[q.ID] = raw
	f.event(p, "secret.updated", "", "secret "+q.Secret+" set")
	q.State, q.Answer, q.AnsweredVia, q.AnsweredAt = "answered", nil, &via, &now
	return nil
}

// holdQuestion is POST /projects/:id/questions/:qid/hold (I-1242): the
// owner is answering, so expires_at moves to now + 5 minutes when that is
// later, at most once per 30 s, never past created_at + 24 h + 5 min. The
// fake records each hold the dashboard sent (Holds).
func (f *Fake) holdQuestion(w http.ResponseWriter, r *http.Request) *apiError {
	q, e := f.findQuestion(userFrom(r), r.PathValue("id"), r.PathValue("qid"))
	if e != nil {
		return e
	}
	if !f.pendingNow(q) {
		return errf("conflict", "%s", describe(q)).withDetail(map[string]any{"question": *q})
	}
	now := f.now()
	until := now.Add(5 * time.Minute)
	if capAt := q.CreatedAt.Add(24*time.Hour + 5*time.Minute); until.After(capAt) {
		until = capAt
	}
	if !q.ExpiresAt.After(until.Add(-30 * time.Second)) {
		q.ExpiresAt = until
	}
	f.holds = append(f.holds, q.ID)
	writeJSON(w, http.StatusOK, *q)
	return nil
}

// Holds lists the question ids the dashboard held, in order, repeats kept.
func (f *Fake) Holds() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.holds...)
}

func (f *Fake) cancelQuestion(w http.ResponseWriter, r *http.Request) *apiError {
	q, e := f.findQuestion(userFrom(r), r.PathValue("id"), r.PathValue("qid"))
	if e != nil {
		return e
	}
	if !f.pendingNow(q) {
		return errf("conflict", "%s", describe(q)).withDetail(map[string]any{"question": *q})
	}
	var body struct {
		Via string `json:"via"`
	}
	if e := decodeBody(r, &body, true); e != nil {
		return e
	}
	now := f.now()
	via := "dashboard"
	if body.Via == "cli" {
		via = "cli"
	}
	if tokenFrom(r) != nil {
		via = "token" // how the request authenticated, as the api records it
	}
	q.State, q.AnsweredVia, q.AnsweredAt = "cancelled", &via, &now
	writeJSON(w, http.StatusOK, *q)
	return nil
}

// replyQuestion serves both reply-link methods with the fake's unsigned
// token (ReplyToken): GET shows a button, POST answers.
func (f *Fake) replyQuestion(w http.ResponseWriter, r *http.Request) *apiError {
	parts := strings.Split(r.FormValue("token"), ".")
	var q *Question
	opt := -1
	if len(parts) == 3 && parts[0] == "fake" {
		_, _ = fmt.Sscan(parts[2], &opt)
		for _, c := range f.questions {
			if c.ID == parts[1] {
				q = c
			}
		}
	}
	if q == nil || opt < 0 || opt >= len(q.Options) {
		w.WriteHeader(http.StatusBadRequest)
		return nil
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodGet {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "<form method=\"post\"><button>Answer %s</button></form>", q.Options[opt])
		return nil
	}
	via := r.FormValue("via")
	if via != "email" && via != "gchat" {
		via = "ntfy"
	}
	if e := f.answer(q, q.Options[opt], via); e != nil {
		w.WriteHeader(http.StatusConflict)
		_, _ = fmt.Fprint(w, describe(q))
		return nil
	}
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, "Answered: %s", *q.Answer)
	return nil
}

// answerGrant mirrors the api's grant answers (DECISIONS I-1852): Grant or
// Deny only; a first grant only from the dashboard; Grant issues the grant
// and answers "granted", Deny cancels.
func (f *Fake) answerGrant(q *Question, answer, via string) *apiError {
	answer = strings.TrimSpace(answer)
	yes, no := strings.EqualFold(answer, "Grant"), strings.EqualFold(answer, "Deny")
	if !yes && !no {
		return invalid("Answer Grant or Deny.").withDetail(map[string]any{"options": []string{"Grant", "Deny"}})
	}
	now := f.now()
	if no {
		denied := "denied"
		q.State, q.Answer, q.AnsweredVia, q.AnsweredAt = "cancelled", &denied, &via, &now
		return nil
	}
	if q.Grant.Confirm && via != "dashboard" {
		return errf("forbidden", "%s", "Approve this grant on the dashboard: https://repose.run/questions#q-"+q.ID)
	}
	// As the api: a connector gone or broken grants nothing.
	var conn *FakeConnector
	for _, list := range f.cstate().byUser {
		for _, c := range list {
			if c.ID == q.Grant.ConnectorID {
				conn = c
			}
		}
	}
	if conn == nil {
		return errf("not_found", "No connector by that name.")
	}
	if e := f.ghModeOff(conn); e != nil {
		return e
	}
	if conn.Status == cn.StatusBroken {
		return errf("connector_broken", "The %s connector is not working. Fix it at %s/%s first.", conn.Name, cn.SettingsURL, conn.Name)
	}
	p := f.projects[q.ProjectID]
	g := &FakeGrant{ID: f.nextUUID(), Connector: q.Grant.Connector, ConnectorID: q.Grant.ConnectorID, Kind: q.Grant.Kind, ProjectID: q.ProjectID, Project: p.Name, GuestID: q.ProjectID,
		Scope: q.Grant.Scope, State: cn.GrantLive, StartsAt: now, ExpiresAt: now.Add(time.Duration(q.Grant.DurationS) * time.Second), GrantedVia: via}
	if via != "dashboard" && via != "cli" {
		g.GrantedVia = "link"
	}
	f.endGrants(func(x *FakeGrant) bool { return x.ConnectorID == g.ConnectorID && x.ProjectID == p.ID }, cn.EndRevoked)
	f.cstate().grants = append(f.cstate().grants, g)
	granted := "granted"
	q.State, q.Answer, q.AnsweredVia, q.AnsweredAt = "answered", &granted, &via, &now
	return nil
}
