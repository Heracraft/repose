//go:build !desktopd

package cli

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/ntfyurl"
)

// setNtfyURL builds the **string PatchMeRequest.Notify.NtfyURL (and
// GChatURL) needs to tell "not touching it" (nil outer pointer, omitted)
// from "clearing it" (non-nil outer pointer to a nil inner one, marshals
// to JSON null) from "setting it" (both non-nil).
func setNtfyURL(v string) **string {
	if v == "off" || v == "none" { // "none" is the old spelling (I-619)
		var inner *string
		return &inner
	}
	inner := &v
	return &inner
}

// ParseHold reads `--hold off|<duration>` (I-1282): how long a report
// waits while you are at the machine. "off" and "0" are no hold.
func ParseHold(v string) (int, error) {
	if v == "off" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("--hold is off or a duration like 2m, got %q", v)
	}
	if d < 0 || d > time.Hour {
		return 0, fmt.Errorf("--hold is between 0 and 1h, got %s", v)
	}
	return int(d.Seconds()), nil
}

// NotifySetCmd implements `repose notify set --email on|off --ntfy
// <url>|off --gchat <url>|off --slack on|off|dm|CHANNEL --hold
// off|<duration>` (I-8, I-692, I-1282, I-1802). Each is nil when that flag
// was not given.
func NotifySetCmd(ctx context.Context, e *Env, email *bool, ntfy, gchat, slack *string, hold *int) error {
	patch := PatchMeRequest{Notify: &NotifyPatch{}}
	if slack != nil {
		switch v := strings.TrimSpace(*slack); v {
		case "on":
			if email != nil || ntfy != nil || gchat != nil || hold != nil {
				return exitf(ExitUsage, "--slack on opens Slack in the browser; give the other flags in a command of their own.")
			}
			return slackAdd(ctx, e)
		case "off":
			patch.Notify.Slack = &SlackRemove{}
		case "dm":
			dm := ""
			patch.Notify.SlackChannel = &dm
		default:
			patch.Notify.SlackChannel = &v
		}
	}
	if email != nil {
		patch.Notify.Email = email
	}
	if ntfy != nil {
		patch.Notify.NtfyURL = setNtfyURL(*ntfy)
	}
	if gchat != nil {
		patch.Notify.GChatURL = setNtfyURL(*gchat)
	}
	if hold != nil {
		patch.Notify.HoldSeconds = hold
	}
	me, err := e.Client.PatchMe(ctx, patch)
	if err != nil {
		return err
	}
	writeNotifySettings(e, me)
	return nil
}

// NotifyShowCmd is bare `repose notify` (I-622): where notifications go.
func NotifyShowCmd(ctx context.Context, e *Env) error {
	me, err := e.Client.GetMe(ctx)
	if err != nil {
		return err
	}
	if e.JSON {
		return writeJSONOut(e.Out, me.Notify)
	}
	writeNotifySettings(e, me)
	return nil
}

// ntfyFaultClause names what is wrong with a URL saved before the api
// refused it (I-2040's day-2 amendment): nothing else tells its owner,
// and it costs them notices others can read. The sender already posts
// to ntfy.sh over https, so that URL is judged as sent.
func ntfyFaultClause(raw string) string {
	switch ntfyurl.CheckString(ntfyurl.Sendable(raw)) {
	case ntfyurl.Plain:
		return " (over http, so your notices cross the network unencrypted; save an https:// URL)"
	case ntfyurl.ShortTopic:
		return fmt.Sprintf(" (anyone who can guess this short topic reads your notices; save a random topic of %d characters or more)", ntfyurl.MinTopic)
	}
	return ""
}

func writeNotifySettings(e *Env, me *Me) {
	email := onOff(me.Notify.Email)
	if me.Notify.Email && me.Email != "" {
		email += ", to " + me.Email
	}
	ntfyURL := "off"
	if me.Notify.NtfyURL != nil {
		ntfyURL = *me.Notify.NtfyURL + ntfyFaultClause(*me.Notify.NtfyURL)
	}
	_, _ = fmt.Fprintf(e.Out, "email: %s\nntfy: %s\ngchat: %s\nslack: %s\nbrowser: %s\nhold: %s\n", email, ntfyURL, gchatLine(me.Notify.GChat), slackLine(me.Notify.Slack), pushLine(me.Notify.Push), holdLine(me.Notify.HoldSeconds))
}

// pushLine is browser notifications in a few words: the browsers that
// have them on (I-1926). They are turned on in a browser, so the CLI only
// shows them.
func pushLine(p *PushState) string {
	if p == nil || len(p.Devices) == 0 {
		return "off"
	}
	if len(p.Devices) > 3 {
		return fmt.Sprintf("on in %d browsers", len(p.Devices))
	}
	labels := make([]string, 0, len(p.Devices))
	for _, d := range p.Devices {
		l := d.Label
		if l == "" {
			l = "a browser"
		}
		labels = append(labels, l)
	}
	return "on, " + strings.Join(labels, ", ")
}

// slackLine is the Slack channel in a few words: the workspace and where
// messages go, never the token (I-1800).
func slackLine(s *SlackChannel) string {
	switch {
	case s == nil:
		return "off"
	case s.BrokenAt != nil:
		return "broken since " + s.BrokenAt.Local().Format("2006-01-02") + " (Slack refused repose)"
	case s.Channel != nil:
		return "on, workspace " + s.Workspace + ", #" + s.Channel.Name
	}
	return "on, workspace " + s.Workspace + ", DM"
}

// slackPoll is how often `--slack on` asks whether the install is done,
// and slackWait how long it waits: the install link's own lifetime.
var (
	slackPoll = 2 * time.Second
	slackWait = 15 * time.Minute
)

// slackAdd is `repose notify set --slack on` (I-1802): it opens Slack's
// page that adds the app, prints the link for a machine with no browser,
// and waits until the install shows up or the link expires.
func slackAdd(ctx context.Context, e *Env) error {
	before, err := e.Client.GetMe(ctx)
	if err != nil {
		return err
	}
	link, err := e.Client.SlackInstall(ctx)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(e.ErrOut, "Add Repose to Slack in the browser:\n  %s\n", link)
	if browserAvailable(false, os.Getenv("REPOSE_PROJECT") != "", os.Getenv("DISPLAY"), runtime.GOOS) {
		_ = openBrowser(link)
	}
	deadline := time.Now().Add(slackWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(slackPoll):
		}
		me, err := e.Client.GetMe(ctx)
		if err != nil {
			continue
		}
		if s := me.Notify.Slack; s != nil && s.BrokenAt == nil && !sameSlack(before.Notify.Slack, s) {
			writeNotifySettings(e, me)
			return nil
		}
	}
	return exitf(ExitGeneric, "Slack was not added within 15 minutes. Run repose notify set --slack on again.")
}

// sameSlack says an install is the one that was there before: a new one
// replaces a broken or another workspace's.
func sameSlack(a, b *SlackChannel) bool {
	return a != nil && b != nil && a.BrokenAt == nil && a.TeamID == b.TeamID
}

// holdLine is the presence hold in a word: how long a report waits while
// you are at the machine (I-1282).
func holdLine(seconds int) string {
	if seconds <= 0 {
		return "off"
	}
	return (time.Duration(seconds) * time.Second).String()
}

// gchatLine is the Google Chat channel in a few words: its space, never
// the webhook URL, which is a credential (I-692).
func gchatLine(g *GChatChannel) string {
	switch {
	case g == nil:
		return "off"
	case g.BrokenAt != nil:
		return "broken since " + g.BrokenAt.Local().Format("2006-01-02") + " (Google refused the webhook)"
	}
	return "on, space " + g.Space
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// NotifyTestCmd implements `repose notify test`. It exits 1 when any
// channel that is on failed (I-622), and says why when the api does.
func NotifyTestCmd(ctx context.Context, e *Env) error {
	res, err := e.Client.NotifyTest(ctx)
	if err != nil {
		return err
	}
	if res.Email == "" && res.Ntfy == "" && res.GChat == "" && res.Slack == "" && res.WebPush == "" {
		return exitf(ExitGeneric, "Every channel is off; nothing was sent. `repose notify set --email on`, `--ntfy URL`, `--gchat 'URL'` or `--slack on` turns one on; browser notifications are turned on in the dashboard, under Settings → Notifications.")
	}
	failed := false
	word := func(result, why string) string {
		switch result {
		case "":
			return "off"
		case "ok":
			return "sent"
		}
		failed = true
		if why != "" {
			return "failed: " + why
		}
		return "failed"
	}
	_, _ = fmt.Fprintf(e.Out, "email: %s\nntfy: %s\ngchat: %s\nslack: %s\nbrowser: %s\n", word(res.Email, ""), word(res.Ntfy, res.NtfyError), word(res.GChat, res.GChatError), word(res.Slack, res.SlackError), word(res.WebPush, res.WebPushError))
	if failed {
		return silent(ExitGeneric)
	}
	return nil
}
