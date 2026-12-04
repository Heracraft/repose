package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/api/questions"
	"github.com/heracraft/repose/internal/api/slack"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/obs"
)

// Slack (DECISIONS I-1800). The user adds the app from the dashboard or
// `repose notify set --slack on`, both of which ask POST /me/slack/install
// for Slack's page; Slack sends the browser back to GET /slack/oauth.
// Slack itself calls the interactivity and events routes, which carry no
// bearer token and are trusted only when their signature checks out.

func (s *Server) slackOn() error {
	if !s.d.Slack.Enabled() {
		return errf("unavailable", "Slack is not set up on this server")
	}
	return nil
}

// slackJSON is GET /me's notify.slack: the workspace and where messages
// go, never the token.
func (s *Server) slackJSON(ctx context.Context, u *store.User) (any, error) {
	if s.d.Slack == nil {
		return nil, nil
	}
	in, err := s.d.Slack.Get(ctx, u.ID)
	if errors.Is(err, slack.ErrNotConnected) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ch, broken any
	if in.ChannelID != "" {
		ch = map[string]any{"id": in.ChannelID, "name": in.ChannelName}
	}
	if in.BrokenAt != nil {
		broken = in.BrokenAt.UTC()
	}
	return map[string]any{"workspace": in.TeamName, "team_id": in.TeamID, "channel": ch, "broken_at": broken}, nil
}

// slackInstall is POST /me/slack/install: Slack's "Add to Slack" page for
// this user, a link that works for 15 minutes.
func (s *Server) slackInstall(w http.ResponseWriter, r *http.Request) error {
	if err := s.slackOn(); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": s.d.Slack.Config().InstallURL(userFrom(r.Context()).ID, time.Now())})
	return nil
}

// slackChannels is GET /me/slack/channels: where the user can send.
func (s *Server) slackChannels(w http.ResponseWriter, r *http.Request) error {
	if err := s.slackOn(); err != nil {
		return err
	}
	chs, err := s.d.Slack.Channels(r.Context(), userFrom(r.Context()).ID)
	if err != nil {
		return slackRefusal(err)
	}
	out := make([]map[string]any, 0, len(chs))
	for _, c := range chs {
		out = append(out, map[string]any{"id": c.ID, "name": c.Name, "private": c.Private})
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": out})
	return nil
}

// slackRefusal is an error from the Slack service in the api's words.
func slackRefusal(err error) error {
	switch {
	case errors.Is(err, slack.ErrNotConnected):
		return errf("conflict", "Slack is not connected: add it first")
	case errors.Is(err, slack.ErrNoChannel):
		return errf("invalid", "Slack has no channel by that name that repose can post in")
	case errors.Is(err, slack.ErrPrivateChannel):
		return errf("invalid", "that channel is private: invite the Repose app to it in Slack first")
	case slack.Broken(err):
		return errf("conflict", "Slack refused repose (%s): add Slack again", slack.ErrCode(err))
	}
	var ae *slack.APIError
	if errors.As(err, &ae) {
		return errf("unavailable", "Slack answered %s", ae.Code)
	}
	return err
}

// setSlack is PATCH /me's notify.slack (null removes the app) and
// notify.slack_channel ("" or "dm" for a DM, else a channel id or name).
func (s *Server) setSlack(ctx context.Context, u *store.User, slackRaw, channelRaw json.RawMessage) error {
	if len(slackRaw) > 0 {
		var v any
		if err := json.Unmarshal(slackRaw, &v); err != nil || v != nil {
			return errf("invalid", "slack takes only null, which removes it; add Slack with POST /me/slack/install")
		}
		if s.d.Slack == nil {
			return nil
		}
		return s.d.Slack.Remove(ctx, u.ID)
	}
	if len(channelRaw) > 0 {
		var ch *string
		if err := json.Unmarshal(channelRaw, &ch); err != nil {
			return errf("invalid", "slack_channel must be a string or null")
		}
		if err := s.slackOn(); err != nil {
			return err
		}
		ref := ""
		if ch != nil {
			ref = strings.TrimSpace(*ch)
		}
		if strings.EqualFold(ref, "dm") {
			ref = ""
		}
		if _, err := s.d.Slack.SetChannel(ctx, u.ID, ref); err != nil {
			return slackRefusal(err)
		}
	}
	return nil
}

// slackOAuth is GET /slack/oauth, where Slack sends the browser after
// "Add to Slack". It stores the install and sends the browser on to the
// dashboard's notification settings, with slack=connected or why not.
func (s *Server) slackOAuth(w http.ResponseWriter, r *http.Request) error {
	back := func(result string) error {
		dash := "https://repose.run"
		if s.d.Slack != nil && s.d.Slack.Config().Dashboard != "" {
			dash = strings.TrimRight(s.d.Slack.Config().Dashboard, "/")
		}
		http.Redirect(w, r, dash+"/settings/notifications?slack="+url.QueryEscape(result), http.StatusFound)
		return nil
	}
	if !s.d.Slack.Enabled() {
		return back("unavailable")
	}
	q := r.URL.Query()
	if q.Get("error") != "" {
		return back("cancelled") // the user pressed Cancel on Slack's page
	}
	userID, err := s.d.Slack.Config().VerifyState(q.Get("state"), time.Now())
	if err != nil {
		return back("expired")
	}
	code := q.Get("code")
	if code == "" || len(code) > 512 {
		return back("failed")
	}
	a, err := s.d.Slack.Client.Exchange(r.Context(), code)
	if err != nil {
		obs.Logger(r.Context(), s.d.Log).Warn("slack install refused", "event", "slack_install", "user_id", userID.String(), "err", slack.ErrCode(err))
		return back("failed")
	}
	if err := s.d.Slack.Save(r.Context(), userID, a); err != nil {
		return err
	}
	obs.Logger(r.Context(), s.d.Log).Info("slack installed", "event", "slack_install", "user_id", userID.String(), "team_id", a.Team.ID)
	return back("connected")
}

// slackBody reads a request from Slack and checks its signature. A
// request that fails is answered 401 with nothing else.
func (s *Server) slackBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if !s.d.Slack.Enabled() {
		http.Error(w, "", http.StatusServiceUnavailable)
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "", http.StatusRequestEntityTooLarge)
		return nil, false
	}
	if err := slack.Verify(s.d.Slack.Config().SigningSecret, r.Header.Get("X-Slack-Request-Timestamp"), r.Header.Get("X-Slack-Signature"), body, time.Now()); err != nil {
		obs.Logger(r.Context(), s.d.Log).Warn("slack request refused", "event", "slack_refused", "err", err.Error())
		http.Error(w, "", http.StatusUnauthorized)
		return nil, false
	}
	return body, true
}

// slackEvents is POST /slack/events: the URL check Slack makes when the
// app's manifest is saved, and the two events that end an install.
func (s *Server) slackEvents(w http.ResponseWriter, r *http.Request) error {
	body, ok := s.slackBody(w, r)
	if !ok {
		return nil
	}
	var e struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
		TeamID    string `json:"team_id"`
		Event     struct {
			Type   string `json:"type"`
			Tokens struct {
				Bot []string `json:"bot"`
			} `json:"tokens"`
		} `json:"event"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		http.Error(w, "", http.StatusBadRequest)
		return nil
	}
	switch e.Type {
	case "url_verification":
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, e.Challenge)
		return nil
	case "event_callback":
		switch e.Event.Type {
		case "app_uninstalled":
			s.d.Slack.MarkTeamBroken(r.Context(), e.TeamID, nil, "app_uninstalled")
		case "tokens_revoked":
			if len(e.Event.Tokens.Bot) > 0 {
				s.d.Slack.MarkTeamBroken(r.Context(), e.TeamID, e.Event.Tokens.Bot, "tokens_revoked")
			}
		}
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

// slackPayload is the part of an interaction repose reads.
type slackPayload struct {
	Type        string `json:"type"`
	TriggerID   string `json:"trigger_id"`
	ResponseURL string `json:"response_url"`
	Team        struct {
		ID string `json:"id"`
	} `json:"team"`
	User struct {
		ID string `json:"id"`
	} `json:"user"`
	Actions []struct {
		ActionID string `json:"action_id"`
		Value    string `json:"value"`
	} `json:"actions"`
	View struct {
		CallbackID      string `json:"callback_id"`
		PrivateMetadata string `json:"private_metadata"`
		State           struct {
			Values map[string]map[string]struct {
				Value string `json:"value"`
			} `json:"values"`
		} `json:"state"`
	} `json:"view"`
}

// Refusals a Slack user reads, in an ephemeral message only they see.
const (
	slackNotYours = "Only the person who added Repose to Slack can answer this question."
	slackGone     = "This question is gone."
)

// slackInteractivity is POST /slack/interactivity: a button pressed or the
// answer dialog submitted. Only the Slack user who added the app, in the
// workspace they added it to, can answer; anyone else gets an ephemeral
// refusal. The answer goes in as answered_via slack, and the close path
// updates the message wherever it was answered.
func (s *Server) slackInteractivity(w http.ResponseWriter, r *http.Request) error {
	body, ok := s.slackBody(w, r)
	if !ok {
		return nil
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		http.Error(w, "", http.StatusBadRequest)
		return nil
	}
	var p slackPayload
	if err := json.Unmarshal([]byte(form.Get("payload")), &p); err != nil {
		http.Error(w, "", http.StatusBadRequest)
		return nil
	}
	switch p.Type {
	case "block_actions":
		s.slackAction(w, r, &p)
	case "view_submission":
		s.slackSubmit(w, r, &p)
	default:
		w.WriteHeader(http.StatusOK)
	}
	return nil
}

// slackTell posts an ephemeral line to the presser, after the 200.
func (s *Server) slackTell(ctx context.Context, p *slackPayload, text string) {
	if p.ResponseURL == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.d.Slack.Client.Respond(ctx, p.ResponseURL, map[string]any{"response_type": "ephemeral", "replace_original": false, "text": text}); err != nil {
		obs.Logger(ctx, s.d.Log).Warn("slack ephemeral", "event", "slack_action", "err", slack.ErrCode(err))
	}
}

func (s *Server) slackAction(w http.ResponseWriter, r *http.Request, p *slackPayload) {
	if len(p.Actions) == 0 || s.d.Questions == nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	a := p.Actions[0]
	id, opt := a.ActionID, -1
	var qid uuid.UUID
	switch {
	case strings.HasPrefix(id, notify.SlackActionOption+"_"):
		qs, os, ok := strings.Cut(a.Value, ":")
		n, err := strconv.Atoi(os)
		q, perr := uuid.Parse(qs)
		if !ok || err != nil || perr != nil {
			w.WriteHeader(http.StatusOK)
			return
		}
		qid, opt = q, n
	case id == notify.SlackActionWrite:
		q, err := uuid.Parse(a.Value)
		if err != nil {
			w.WriteHeader(http.StatusOK)
			return
		}
		qid = q
	default:
		w.WriteHeader(http.StatusOK) // a URL button: Slack opened the link already
		return
	}
	ctx := r.Context()
	userID, mine, err := s.d.Slack.Owner(ctx, qid, p.Team.ID, p.User.ID)
	log := obs.Logger(ctx, s.d.Log)
	if err != nil {
		log.Error("slack action owner", "event", "slack_action", "question_id", qid.String(), "err", err.Error())
		w.WriteHeader(http.StatusOK)
		s.slackTell(ctx, p, "Repose could not take that answer. Try again, or answer on the dashboard.")
		return
	}
	if !mine {
		log.Info("slack action refused", "event", "slack_action", "question_id", qid.String(), "reason", "not_installer")
		w.WriteHeader(http.StatusOK)
		s.slackTell(ctx, p, slackNotYours)
		return
	}
	if opt < 0 {
		s.slackOpenAnswer(w, r, p, userID, qid)
		return
	}
	w.WriteHeader(http.StatusOK)
	q, err := s.d.Questions.AnswerOption(ctx, qid, opt, "slack")
	switch {
	case err == nil:
		log.Info("slack answer", "event", "slack_action", "question_id", qid.String(), "user_id", userID.String())
	case errors.Is(err, questions.ErrClosed):
		s.slackTell(ctx, p, capitalise(questions.Describe(q))+".")
	case errors.Is(err, questions.ErrNotOption):
		s.slackTell(ctx, p, slackGone)
	default:
		log.Error("slack answer", "event", "slack_action", "question_id", qid.String(), "err", err.Error())
		s.slackTell(ctx, p, "Repose could not take that answer. Try again, or answer on the dashboard.")
	}
}

// slackOpenAnswer opens the answer dialog for a free question. It has to
// happen within three seconds of the press, so it runs before the 200.
func (s *Server) slackOpenAnswer(w http.ResponseWriter, r *http.Request, p *slackPayload, userID, qid uuid.UUID) {
	ctx := r.Context()
	q, err := s.d.Questions.Get(ctx, &userID, qid)
	if err != nil {
		w.WriteHeader(http.StatusOK)
		s.slackTell(ctx, p, slackGone)
		return
	}
	if q.State != questions.StatePending || !q.ExpiresAt.After(time.Now()) {
		w.WriteHeader(http.StatusOK)
		s.slackTell(ctx, p, capitalise(questions.Describe(q))+".")
		return
	}
	view := notify.SlackAnswerDialog(q.Project, q.Agent, q.Text, qid)
	_, tok, err := s.d.Slack.TokenFor(ctx, userID)
	if err == nil {
		err = s.d.Slack.Client.Call(ctx, tok, "views.open", map[string]any{"trigger_id": p.TriggerID, "view": view}, nil)
	}
	w.WriteHeader(http.StatusOK)
	if err != nil {
		obs.Logger(ctx, s.d.Log).Warn("slack views.open", "event", "slack_action", "question_id", qid.String(), "err", slack.ErrCode(err))
		s.slackTell(ctx, p, "Repose could not open the answer box. Answer on the dashboard instead.")
	}
}

// slackSubmit is the answer dialog's submission. An error goes back into
// the dialog under the field; success closes it. The text is never
// posted to the channel.
func (s *Server) slackSubmit(w http.ResponseWriter, r *http.Request, p *slackPayload) {
	ctx := r.Context()
	fail := func(msg string) {
		writeJSON(w, http.StatusOK, map[string]any{"response_action": "errors", "errors": map[string]string{notify.SlackAnswerBlock: msg}})
	}
	if p.View.CallbackID != notify.SlackAnswerView || s.d.Questions == nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	qid, err := uuid.Parse(p.View.PrivateMetadata)
	if err != nil {
		fail(slackGone)
		return
	}
	userID, mine, err := s.d.Slack.Owner(ctx, qid, p.Team.ID, p.User.ID)
	if err != nil {
		obs.Logger(ctx, s.d.Log).Error("slack submit owner", "event", "slack_action", "question_id", qid.String(), "err", err.Error())
		fail("Repose could not take that answer. Try again.")
		return
	}
	if !mine {
		obs.Logger(ctx, s.d.Log).Info("slack submit refused", "event", "slack_action", "question_id", qid.String(), "reason", "not_installer")
		fail(slackNotYours)
		return
	}
	answer := p.View.State.Values[notify.SlackAnswerBlock][notify.SlackAnswerInput].Value
	q, err := s.d.Questions.Answer(ctx, &userID, qid, answer, "slack")
	switch {
	case err == nil:
		obs.Logger(ctx, s.d.Log).Info("slack answer", "event", "slack_action", "question_id", qid.String(), "user_id", userID.String())
		w.WriteHeader(http.StatusOK)
	case errors.Is(err, questions.ErrClosed):
		fail(capitalise(questions.Describe(q)) + ".")
	case errors.Is(err, questions.ErrEmpty):
		fail("Write an answer first.")
	case errors.Is(err, questions.ErrGrantConfirm):
		fail("Approve this grant on the dashboard: " + s.grantConfirmURL(q))
	case errors.Is(err, questions.ErrNotOption):
		fail("The answer must be one of: " + strings.Join(q.Options, ", "))
	default:
		obs.Logger(ctx, s.d.Log).Error("slack submit", "event", "slack_action", "question_id", qid.String(), "err", err.Error())
		fail("Repose could not take that answer. Try again.")
	}
}
