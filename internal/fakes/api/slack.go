package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// Slack (DECISIONS I-1800), as the CLI and the dashboard see it: the
// install link, the channel list and PATCH /me's slack and slack_channel,
// with the real api's refusals word for word.

type fakeSlack struct {
	Workspace string
	TeamID    string
	Channel   *slackChannelView
	BrokenAt  *time.Time
}

type slackChannelView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// slackView is notify.slack: the workspace and where messages go, never
// the token.
type slackView struct {
	Workspace string            `json:"workspace"`
	TeamID    string            `json:"team_id"`
	Channel   *slackChannelView `json:"channel"`
	BrokenAt  *time.Time        `json:"broken_at"`
}

// fakeSlackChannels is the fake workspace: two public channels and a
// private one the app was not invited to.
var fakeSlackChannels = []struct {
	slackChannelView
	Private, Member bool
}{
	{slackChannelView{"C0GENERAL1", "general"}, false, false},
	{slackChannelView{"C0AGENTS01", "agents"}, false, false},
	{slackChannelView{"G0SECRET01", "private-ops"}, true, false},
}

func (f *Fake) slackInstall(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	u.SlackPending = true
	writeJSON(w, http.StatusOK, map[string]any{"url": "https://slack.com/oauth/v2/authorize?client_id=fake&state=" + u.ID})
	return nil
}

func (f *Fake) slackChannels(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	if u.Slack == nil {
		return errf("conflict", "Slack is not connected: add it first")
	}
	out := []map[string]any{}
	for _, c := range fakeSlackChannels {
		if c.Private && !c.Member {
			continue
		}
		out = append(out, map[string]any{"id": c.ID, "name": c.Name, "private": c.Private})
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": out})
	return nil
}

func (f *Fake) setSlack(u *userRec, slackRaw, channelRaw json.RawMessage) *apiError {
	if len(slackRaw) > 0 {
		var v any
		if err := json.Unmarshal(slackRaw, &v); err != nil || v != nil {
			return invalid("slack takes only null, which removes it; add Slack with POST /me/slack/install")
		}
		u.Slack, u.SlackPending = nil, false
		return nil
	}
	if len(channelRaw) == 0 {
		return nil
	}
	var ch *string
	if err := json.Unmarshal(channelRaw, &ch); err != nil {
		return invalid("slack_channel must be a string or null")
	}
	if u.Slack == nil {
		return errf("conflict", "Slack is not connected: add it first")
	}
	ref := ""
	if ch != nil {
		ref = strings.TrimSpace(*ch)
	}
	if strings.EqualFold(ref, "dm") || ref == "" {
		u.Slack.Channel, u.Slack.BrokenAt = nil, nil
		return nil
	}
	name := strings.TrimLeft(ref, "#")
	for _, c := range fakeSlackChannels {
		if c.ID == ref || c.Name == name {
			if c.Private && !c.Member {
				return invalid("that channel is private: invite the Repose app to it in Slack first")
			}
			v := c.slackChannelView
			u.Slack.Channel, u.Slack.BrokenAt = &v, nil
			return nil
		}
	}
	return invalid("Slack has no channel by that name that repose can post in")
}

func (f *Fake) slackOAuth(w http.ResponseWriter, r *http.Request) *apiError {
	http.Redirect(w, r, "https://repose.run/settings/notifications?slack=unavailable", http.StatusFound)
	return nil
}

func (f *Fake) slackUnconfigured(w http.ResponseWriter, r *http.Request) *apiError {
	http.Error(w, "", http.StatusServiceUnavailable)
	return nil
}
