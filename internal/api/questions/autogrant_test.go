package questions_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/questions"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// autoGrants resolves every ask as the connectors service does an ask for
// a machine's own GitHub repository, Auto as set, and records each issue.
type autoGrants struct {
	auto bool
	vias []string
}

func (g *autoGrants) ResolveAsk(_ context.Context, _ uuid.UUID, name, _ string, _ int) (questions.GrantAsk, error) {
	return questions.GrantAsk{ConnectorID: uuid.MustParse("00000000-0000-7000-8000-0000000000c1"), Connector: name, Kind: "github", Scope: "editor", DurationS: 3600, Auto: g.auto}, nil
}

func (g *autoGrants) IssueFromQuestion(_ context.Context, _, _, _ uuid.UUID, _ string, _ int, via string) (uuid.UUID, error) {
	g.vias = append(g.vias, via)
	return uuid.Nil, nil
}

// TestAutomaticGrantQuestionAsksNobody (DECISIONS I-1910): an automatic
// ask is answered at once and its grant issued as automatic, with no event,
// so no channel hears of it, and the owner's list leaves it out; a resend
// changes nothing. The same ask without Auto waits for a tap.
func TestAutomaticGrantQuestionAsksNobody(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := questions.New(pool, events.New(pool, metrics.NewNop(), log), nil, log)
	g := &autoGrants{auto: true}
	svc.Grants = g
	pid, gid := seed(t, pool, "auto")
	var uid uuid.UUID
	if err := pool.QueryRow(ctx, "select user_id from projects where id = $1", pid).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	row := func(qid string) (state, via string, events int) {
		t.Helper()
		var v *string
		if err := pool.QueryRow(ctx, "select q.state, q.answered_via, (select count(*) from events e where e.id = q.event_id) from questions q where q.id = $1", qid).Scan(&state, &v, &events); err != nil {
			t.Fatal(err)
		}
		if v != nil {
			via = *v
		}
		return state, via, events
	}

	qid := uuid.Must(uuid.NewV7()).String()
	ask := &hostdv1.AgentQuestion{GuestId: gid.String(), QuestionId: qid, Agent: "claude", Text: "push the fix", TimeoutS: 600, GrantConnector: "github"}
	for i := 0; i < 2; i++ { // the second is the host's resend
		if err := svc.OnQuestion(ctx, time.Now(), ask); err != nil {
			t.Fatal(err)
		}
		if st, via, n := row(qid); st != questions.StateAnswered || via != "automatic" || n != 0 {
			t.Fatalf("pass %d: state %s via %q events %d", i, st, via, n)
		}
		if len(g.vias) != 1 || g.vias[0] != "automatic" {
			t.Fatalf("pass %d: issued %v", i, g.vias)
		}
	}
	if list, err := svc.List(ctx, uid, nil, false, 50); err != nil || len(list) != 0 {
		t.Fatalf("the owner's list: %d (%v)", len(list), err)
	}

	g.auto = false
	qid2 := uuid.Must(uuid.NewV7()).String()
	if err := svc.OnQuestion(ctx, time.Now(), &hostdv1.AgentQuestion{GuestId: gid.String(), QuestionId: qid2, Agent: "claude", Text: "push", TimeoutS: 600, GrantConnector: "github"}); err != nil {
		t.Fatal(err)
	}
	if st, via, n := row(qid2); st != questions.StatePending || via != "" || n != 1 || len(g.vias) != 1 {
		t.Fatalf("an ask to tap: state %s via %q events %d issued %v", st, via, n, g.vias)
	}
}
