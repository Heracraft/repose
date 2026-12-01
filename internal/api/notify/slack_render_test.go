package notify_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/api/notify"
)

// RenderSlack draws tenant text as plain_text only, a question's options
// as buttons that act in Slack, a secret as one URL button to the
// dashboard (a value never passes through Slack), and a close with no
// buttons at all (DECISIONS I-1800).
func TestRenderSlack(t *testing.T) {
	fx := fixtures()
	q := fx["agent_question"]
	b, _ := json.Marshal(notify.RenderSlack(q))
	s := string(b)
	if strings.Contains(s, `"mrkdwn"`) {
		t.Fatal("tenant text as mrkdwn")
	}
	if !strings.Contains(s, `"action_id":"answer_0"`) || !strings.Contains(s, `"value":"`+q.Question.ID.String()+`:0"`) || strings.Contains(s, `"url":"https://api.repose.run/v1/questions/reply`) {
		t.Fatalf("option buttons: %s", s)
	}
	free := fx["agent_question_free"]
	if b, _ := json.Marshal(notify.RenderSlack(free)); !strings.Contains(string(b), `"action_id":"write"`) {
		t.Fatalf("free question: %s", b)
	}
	sec := q
	sec.Question = &notify.QuestionLinks{ID: q.Question.ID, Secret: "OPENAI_API_KEY", Expires: q.Question.Expires}
	b, _ = json.Marshal(notify.RenderSlack(sec))
	if !strings.Contains(string(b), `"text":"Enter OPENAI_API_KEY"`) || !strings.Contains(string(b), "?answer="+q.Question.ID.String()) || strings.Contains(string(b), `"action_id":"write"`) {
		t.Fatalf("secret: %s", b)
	}
	closed := notify.Message{Kind: notify.QuestionClosedKind, Project: "todo-app", Agent: "claude", Summary: "Answered yes from the dashboard",
		Question: &notify.QuestionLinks{ID: q.Question.ID, Text: "Drop it?"}}
	b, _ = json.Marshal(notify.RenderSlack(closed))
	if strings.Contains(string(b), `"actions"`) || !strings.Contains(string(b), "Answered yes from the dashboard") || !strings.Contains(string(b), "Drop it?") {
		t.Fatalf("closed: %s", b)
	}
	done := fx["agent_done"]
	if b, _ := json.Marshal(notify.RenderSlack(done)); strings.Contains(string(b), `"actions"`) {
		t.Fatalf("a kind with nothing to do got a button: %s", b)
	}
	link := fx["agent_message"]
	link.Link.URL, link.Link.Label = "https://example.com/pr/1", "PR"
	if b, _ := json.Marshal(notify.RenderSlack(link)); !strings.Contains(string(b), `"url":"https://example.com/pr/1"`) {
		t.Fatalf("link: %s", b)
	}
}

// A written answer's text never reaches Slack's update (I-1800).
func TestSlackCloseLine(t *testing.T) {
	for in, want := range map[string]string{
		"Answered from the dashboard: billing@acme.example": "Answered from the dashboard",
		"Answered in Slack: a: b":                           "Answered in Slack",
		"Answered yes from the dashboard":                   "Answered yes from the dashboard",
		"Answered in the terminal":                          "Answered in the terminal",
		"Withdrawn by the agent":                            "Withdrawn by the agent",
	} {
		if got := notify.SlackCloseLine(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// A grant whose scope is approved on the dashboard (DECISIONS I-1876):
// every channel shows Deny and a button to the dashboard's row.
func TestGrantConfirmButtonInEveryChannel(t *testing.T) {
	q := fixtures()["agent_question"]
	url := "https://repose.run/questions#q-" + q.Question.ID.String()
	q.Question = &notify.QuestionLinks{ID: q.Question.ID, Options: []string{"Deny"}, Replies: []string{"https://api.repose.run/v1/questions/reply?token=x"},
		Expires: q.Question.Expires, ConfirmURL: url}
	slack, _ := json.Marshal(notify.RenderSlack(q))
	gchat, _ := json.Marshal(notify.RenderGChat(q))
	email, err := notify.Render(q)
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{"slack": string(slack), "gchat": string(gchat), "email": email.HTML} {
		if !strings.Contains(s, url) || !strings.Contains(s, notify.ConfirmLabel) {
			t.Errorf("%s has no dashboard button: %s", name, s)
		}
	}
}
