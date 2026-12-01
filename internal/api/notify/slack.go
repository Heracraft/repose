package notify

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/slack"
)

// Slack is the fourth channel (DECISIONS I-1800): a bot app the user adds
// to a workspace. It DMs the user who added it, or posts in the channel
// they chose. A question's options are buttons that answer in Slack, a
// free question has an Answer button that opens a dialog, and a question
// for a secret has one link button to the dashboard: a secret value never
// passes through Slack. When a question closes by any route, its message
// is updated in place to say how, and loses its buttons.
type Slack struct {
	Svc *slack.Service
}

// Action ids the interactivity route reads. A button's value carries the
// question id, and an option button's also the option's index.
const (
	SlackActionOption = "answer" // value "<question id>:<option index>"
	SlackActionWrite  = "write"  // value "<question id>": opens the answer dialog
	SlackActionLink   = "link"   // a URL button; Slack still sends a payload, which is ignored
	SlackAnswerView   = "repose_answer"
)

// Send implements Sender.
func (s *Slack) Send(ctx context.Context, m Message) error {
	if s == nil || !s.Svc.Enabled() {
		return Permanent{ErrNotConfigured}
	}
	msg := RenderSlack(m)
	var err error
	switch {
	case m.Kind == QuestionClosedKind && m.Question != nil:
		err = s.Svc.Update(ctx, m.UserID, m.Question.ID, msg)
	case m.Kind == TestKind:
		err = s.Svc.Test(ctx, m.UserID, msg)
	default:
		qid := uuid.Nil
		if m.Question != nil {
			qid = m.Question.ID
		}
		err = s.Svc.Send(ctx, m.UserID, msg, qid)
	}
	return slackErr(err)
}

// slackErr sorts a send's error: retried (a 429 or a 5xx, a network
// error) or permanent (anything Slack refused). A refusal that means the
// install is gone was marked broken by the service already.
func slackErr(err error) error {
	if err == nil {
		return nil
	}
	var rl *slack.RateLimited
	var st *slack.StatusError
	var ae *slack.APIError
	switch {
	case errors.Is(err, slack.ErrNotConnected):
		return Permanent{err}
	case errors.As(err, &rl):
		return &statusError{"slack", 429, ""}
	case errors.As(err, &st):
		if st.Code >= 500 {
			return &statusError{"slack", st.Code, ""}
		}
		return Permanent{&statusError{"slack", st.Code, ""}}
	case errors.As(err, &ae):
		return Permanent{err}
	}
	return err
}

// slackText is a plain_text object; Slack shows it as written, so a tenant
// cannot add a link or markup.
func slackText(s string, n int) map[string]any {
	s = gchatPlain(strings.TrimSpace(s), n)
	if s == "" {
		s = " "
	}
	return map[string]any{"type": "plain_text", "text": s, "emoji": false}
}

func slackButton(text, actionID, value, url string) map[string]any {
	b := map[string]any{"type": "button", "text": slackText(text, 75), "action_id": actionID}
	if value != "" {
		b["value"] = value
	}
	if url != "" {
		b["url"] = url
	}
	return b
}

// RenderSlack is a message as Slack's text (what a phone's notification
// shows) and blocks: a header with the project and what happened, the
// tenant's text as plain text, when a question stays open, and its
// buttons. A closed question's update keeps the question and says how it
// closed, with no buttons.
func RenderSlack(m Message) map[string]any {
	head, body := gchatHeading(m)
	title := head.Title
	if head.Subtitle != "" {
		title += " · " + head.Subtitle
	}
	if m.Kind == QuestionClosedKind {
		return renderSlackClosed(m)
	}
	blocks := []map[string]any{{"type": "header", "text": slackText(title, 150)}}
	if b := strings.TrimSpace(body); b != "" {
		blocks = append(blocks, map[string]any{"type": "section", "text": slackText(b, 2900)})
	}
	if q := m.Question; q != nil && !q.Expires.IsZero() {
		blocks = append(blocks, map[string]any{"type": "context", "elements": []any{slackText("Open until "+expiryAt(m.At, q.Expires, m.Location()), 150)}})
	}
	if bs := slackButtons(m); len(bs) > 0 {
		blocks = append(blocks, map[string]any{"type": "actions", "block_id": "repose", "elements": bs})
	}
	fallback := title
	if b := strings.TrimSpace(body); b != "" {
		fallback += ": " + b
	}
	return map[string]any{"text": gchatPlain(fallback, 400), "blocks": blocks}
}

// renderSlackClosed is the update of a question's message: who asked, the
// question, and the close line ("Answered yes from the dashboard").
func renderSlackClosed(m Message) map[string]any {
	title := m.Project
	if m.Agent != "" {
		title += " · " + m.Agent + " asks"
		if q := m.Question; q != nil && q.Secret != "" {
			title += " for " + q.Secret
		}
	}
	var blocks []map[string]any
	if strings.TrimSpace(title) != "" {
		blocks = append(blocks, map[string]any{"type": "header", "text": slackText(title, 150)})
	}
	if q := m.Question; q != nil && strings.TrimSpace(q.Text) != "" {
		blocks = append(blocks, map[string]any{"type": "section", "text": slackText(q.Text, 2900)})
	}
	blocks = append(blocks, map[string]any{"type": "context", "elements": []any{slackText(m.Summary, 300)}})
	return map[string]any{"text": gchatPlain(m.Summary, 400), "blocks": blocks}
}

// slackButtons follow gchatButtons (I-1096): a question's own buttons,
// then the agent's link; otherwise the link, then the kind's one act. An
// option and Answer act in Slack; Enter NAME, the link and Your plan are
// URL buttons.
func slackButtons(m Message) []any {
	var link []any
	if m.Link.Set() {
		link = []any{slackButton(m.Link.ButtonFit(64), SlackActionLink+"_agent", "", m.Link.URL)}
	}
	if q := m.Question; q != nil {
		var bs []any
		switch {
		case q.Secret != "":
			bs = append(bs, slackButton("Enter "+q.Secret, SlackActionLink+"_secret", "", m.AnswerURL()))
		case len(q.Options) > 0:
			for i, o := range q.Options {
				bs = append(bs, slackButton(o, SlackActionOption+"_"+itoa(i), q.ID.String()+":"+itoa(i), ""))
			}
			if q.ConfirmURL != "" {
				bs = append(bs, slackButton(ConfirmLabel, SlackActionLink+"_confirm", "", q.ConfirmURL))
			}
		default:
			bs = append(bs, slackButton("Answer", SlackActionWrite, q.ID.String(), ""))
		}
		return append(bs, link...)
	}
	if m.Kind == "billing_stopped" {
		link = append(link, slackButton("Your plan", SlackActionLink+"_plan", "", strings.TrimRight(m.Dashboard, "/")+"/billing"))
	}
	return link
}

func itoa(i int) string {
	if i >= 0 && i < 10 {
		return string(rune('0' + i))
	}
	return "x"
}

// The answer dialog's ids: SlackAnswerBlock and SlackAnswerInput name the
// text field the interactivity route reads.
const (
	SlackAnswerBlock = "answer"
	SlackAnswerInput = "text"
)

// SlackAnswerDialog is the modal a free question's Answer button opens
// (views.open): who asks, the question, and one text field. Its submission
// answers the question; the text is never posted to a channel.
func SlackAnswerDialog(project, agent, question string, questionID uuid.UUID) map[string]any {
	return map[string]any{
		"type":             "modal",
		"callback_id":      SlackAnswerView,
		"private_metadata": questionID.String(),
		"title":            slackText("Answer", 24),
		"submit":           slackText("Send", 24),
		"close":            slackText("Cancel", 24),
		"blocks": []any{
			map[string]any{"type": "context", "elements": []any{slackText(project+" · "+agent+" asks", 150)}},
			map[string]any{"type": "section", "text": slackText(question, 2900)},
			map[string]any{"type": "input", "block_id": SlackAnswerBlock, "label": slackText("Your answer", 48),
				"element": map[string]any{"type": "plain_text_input", "action_id": SlackAnswerInput, "multiline": true, "max_length": 3000}},
		},
	}
}

// SlackCloseLine is a close line without a written answer's text:
// "Answered from the dashboard: use the new table" becomes "Answered
// from the dashboard". Option answers and the other closes are as they
// are.
func SlackCloseLine(line string) string {
	if strings.HasPrefix(line, "Answered ") {
		if i := strings.Index(line, ": "); i > 0 {
			return line[:i]
		}
	}
	return line
}
