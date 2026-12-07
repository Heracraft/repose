package questions_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/questions"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

type refusal string

func (r refusal) Error() string   { return string(r) }
func (r refusal) Refusal() string { return string(r) }

// refusingGrants refuses an ask with refused set, and a tap with tapErr.
type refusingGrants struct {
	refused string
	tapErr  error
}

func (g *refusingGrants) ResolveAsk(_ context.Context, _ uuid.UUID, name, _ string, _ int) (questions.GrantAsk, error) {
	if g.refused != "" {
		return questions.GrantAsk{Unknown: true, Refused: g.refused}, nil
	}
	return questions.GrantAsk{ConnectorID: uuid.MustParse("00000000-0000-7000-8000-0000000000c1"), Connector: name, Kind: "github", Scope: "repo:edit:acme/infra", DurationS: 3600}, nil
}

func (g *refusingGrants) IssueFromQuestion(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, string, int, string) (uuid.UUID, error) {
	return uuid.Nil, g.tapErr
}

// ENG-388, I-1948: an ask the connector cannot serve closes at once as
// no_connector with the reason, and a tap whose grant is refused closes
// cancelled with the refusal's words; both reach the machine. A failure
// on repose's side, and a Deny, carry none.
func TestRefusedGrantQuestionTellsTheAskerWhy(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	send := &capture{}
	svc := questions.New(pool, events.New(pool, metrics.NewNop(), log), send, log)
	g := &refusingGrants{}
	svc.Grants = g
	pid, gid := seed(t, pool, "refused")
	hid := store.NewID()
	if _, err := pool.Exec(ctx, "insert into hosts (id, name, state) values ($1, $2, 'ready')", hid, "h-"+hid.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update projects set host_id = $2 where id = $1", pid, hid); err != nil {
		t.Fatal(err)
	}
	var uid uuid.UUID
	_ = pool.QueryRow(ctx, "select user_id from projects where id = $1", pid).Scan(&uid)
	ask := func() uuid.UUID {
		t.Helper()
		qid := uuid.Must(uuid.NewV7())
		if err := svc.OnQuestion(ctx, time.Now(), &hostdv1.AgentQuestion{GuestId: gid.String(), QuestionId: qid.String(), Agent: "claude", Text: "edit infra", TimeoutS: 600, GrantConnector: "github"}); err != nil {
			t.Fatal(err)
		}
		return qid
	}
	delivered := func(qid uuid.UUID) *hostdv1.AnswerQuestion {
		t.Helper()
		if err := svc.Once(ctx); err != nil {
			t.Fatal(err)
		}
		for _, a := range send.all() {
			if a.GetQuestionId() == qid.String() {
				return a
			}
		}
		t.Fatalf("question %s was not delivered", qid)
		return nil
	}

	const why = "acme/infra is not a repository the repose app reaches. Check the name, or add it under Change repositories on the GitHub connector's page."
	g.refused = why
	q1 := ask()
	if a := delivered(q1); a.GetStatus() != questions.StateNoConnector || a.GetAnswer() != why {
		t.Fatalf("refused ask delivered %s %q", a.GetStatus(), a.GetAnswer())
	}

	g.refused, g.tapErr = "", refusal("You cannot push to acme/infra, so a grant can only read it (repo:read:acme/infra).")
	q2 := ask()
	if _, err := svc.Answer(ctx, &uid, q2, questions.GrantYes, "dashboard"); err == nil {
		t.Fatal("a refused tap answered no error")
	}
	if a := delivered(q2); a.GetStatus() != questions.StateCancelled || a.GetAnswer() != g.tapErr.Error() {
		t.Fatalf("refused tap delivered %s %q", a.GetStatus(), a.GetAnswer())
	}
	q, err := svc.Get(ctx, &uid, q2)
	if err != nil || questions.CloseLine(q) != "Not granted: "+g.tapErr.Error() {
		t.Fatalf("close line %q (%v)", questions.CloseLine(q), err)
	}

	g.tapErr = errors.New("database is down")
	q3 := ask()
	_, _ = svc.Answer(ctx, &uid, q3, questions.GrantYes, "dashboard")
	if a := delivered(q3); a.GetStatus() != questions.StateCancelled || a.GetAnswer() != "" {
		t.Fatalf("failed tap delivered %s %q", a.GetStatus(), a.GetAnswer())
	}

	q4 := ask()
	if _, err := svc.Answer(ctx, &uid, q4, questions.GrantNo, "dashboard"); err != nil {
		t.Fatal(err)
	}
	if a := delivered(q4); a.GetStatus() != questions.StateCancelled || a.GetAnswer() != "" {
		t.Fatalf("deny delivered %s %q", a.GetStatus(), a.GetAnswer())
	}
}
