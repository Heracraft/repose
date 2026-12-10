package questions_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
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

type narrowGitHubGrants struct {
	cid   uuid.UUID
	scope string
}

func (g *narrowGitHubGrants) ResolveAsk(_ context.Context, _ uuid.UUID, name, scope string, _ int) (questions.GrantAsk, error) {
	if scope == "" {
		scope = g.scope
	}
	return questions.GrantAsk{ConnectorID: g.cid, Connector: name, Kind: "github", Scope: scope, DurationS: 3600}, nil
}

func (g *narrowGitHubGrants) IssueFromQuestion(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, string, int, string) (uuid.UUID, error) {
	return uuid.Nil, nil
}

// TestNarrowGitHubGrantHasNoPresetReach (DECISIONS I-2088): a narrow GitHub
// scope (repo:edit:acme/a,repo:edit:acme/b) already names its repositories in
// scope, so grantReach must return empty reach rather than "all N repositories"
// (on a remote-less project) or only the checkout repository.
func TestNarrowGitHubGrantHasNoPresetReach(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	send := &capture{}
	svc := questions.New(pool, events.New(pool, metrics.NewNop(), log), send, log)
	pid, gid := seed(t, pool, "narrow-reach")
	hid := store.NewID()
	if _, err := pool.Exec(ctx, "insert into hosts (id, name, state) values ($1, $2, 'ready')", hid, "h-"+hid.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update projects set host_id = $2, remote_url = null where id = $1", pid, hid); err != nil {
		t.Fatal(err)
	}
	var uid uuid.UUID
	if err := pool.QueryRow(ctx, "select user_id from projects where id = $1", pid).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	cid := store.NewID()
	repos := `[{"id":1,"name":"acme/repose","push":true},{"id":2,"name":"acme/repose-internal","push":true},{"id":3,"name":"acme/secret","push":true}]`
	if _, err := pool.Exec(ctx, `insert into connectors (id, user_id, name, kind, inputs, github_repos, status)
		values ($1, $2, 'github', 'github', '{"account":"acme"}'::jsonb, $3::jsonb, 'ok')`, cid, uid, repos); err != nil {
		t.Fatal(err)
	}
	scope := "repo:edit:acme/repose,repo:edit:acme/repose-internal"
	svc.Grants = &narrowGitHubGrants{cid: cid, scope: scope}

	qid := uuid.Must(uuid.NewV7())
	if err := svc.OnQuestion(ctx, time.Now(), &hostdv1.AgentQuestion{
		GuestId: gid.String(), QuestionId: qid.String(), Agent: "claude",
		Text: "push release", TimeoutS: 600, GrantConnector: "github", GrantScope: scope,
	}); err != nil {
		t.Fatal(err)
	}

	qs, err := svc.List(ctx, uid, &pid, true, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(qs) != 1 || qs[0].Grant == nil {
		t.Fatalf("questions = %+v", qs)
	}
	if qs[0].Grant.Repo != "" || qs[0].Grant.Repos != 0 {
		t.Fatalf("narrow grant must have empty reach, got repo=%q repos=%d", qs[0].Grant.Repo, qs[0].Grant.Repos)
	}
	var summary string
	if err := pool.QueryRow(ctx, "select summary from events where project_id = $1 and kind = 'agent_question' order by created_at desc limit 1", pid).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(summary, "all 3 repositories") || strings.Contains(summary, " on ") {
		t.Fatalf("narrow grant notification misreported reach: %q", summary)
	}
	if !strings.Contains(summary, "Grant github "+scope+" to ") {
		t.Fatalf("unexpected notification summary: %q", summary)
	}
}
