package slack

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/db"
)

// Install is a slack_installs row without its token: what GET /me shows
// and what the interactivity route checks a press against.
type Install struct {
	UserID      uuid.UUID
	TeamID      string
	TeamName    string
	AppID       string
	BotUserID   string
	Installer   string // the Slack user who added the app; only their answers count
	ChannelID   string // "" is a DM to the installer
	ChannelName string
	BrokenAt    *time.Time
}

// ErrNotConnected is a user with no Slack install.
var ErrNotConnected = errors.New("slack: not connected")

// tokenAAD binds a token's ciphertext to its account, in a form no
// project secret uses (secrets.SealValue binds to "project id" and name).
func tokenAAD(userID uuid.UUID) (projectID, name string) {
	return "slack-install:" + userID.String(), "bot_token"
}

// Service is the Slack channel: installs, sends and updates.
type Service struct {
	Pool   *db.Pool
	Sec    *secrets.Store
	Client *Client
	Log    *slog.Logger
	Now    func() time.Time
	// Pace is the least gap between two posts to one channel; 0 is one a
	// second, Slack's own limit for chat.postMessage.
	Pace time.Duration

	mu   sync.Mutex
	next map[string]time.Time
}

// NewService builds the service.
func NewService(pool *db.Pool, sec *secrets.Store, cfg Config, log *slog.Logger) *Service {
	return &Service{Pool: pool, Sec: sec, Client: &Client{Config: cfg}, Log: log.With("component", "api"), Now: time.Now}
}

// Config is the app's configuration.
func (s *Service) Config() Config { return s.Client.Config }

// Enabled says the app's credentials are set.
func (s *Service) Enabled() bool { return s != nil && s.Client.Config.Enabled() }

const installCols = `user_id, team_id, team_name, app_id, bot_user_id, installer, coalesce(channel_id, ''), coalesce(channel_name, ''), broken_at`

func scanInstall(row interface{ Scan(...any) error }) (*Install, error) {
	var in Install
	if err := row.Scan(&in.UserID, &in.TeamID, &in.TeamName, &in.AppID, &in.BotUserID, &in.Installer, &in.ChannelID, &in.ChannelName, &in.BrokenAt); err != nil {
		if db.IsNoRows(err) {
			return nil, ErrNotConnected
		}
		return nil, err
	}
	return &in, nil
}

// Get is the user's install.
func (s *Service) Get(ctx context.Context, userID uuid.UUID) (*Install, error) {
	return scanInstall(s.Pool.QueryRow(ctx, "select "+installCols+" from slack_installs where user_id = $1", userID))
}

// token is the user's install and its bot token.
func (s *Service) token(ctx context.Context, userID uuid.UUID) (*Install, string, error) {
	var ct, wrapped []byte
	var version string
	var in Install
	err := s.Pool.QueryRow(ctx, "select "+installCols+", ciphertext, dek_wrapped, kv_key_version from slack_installs where user_id = $1", userID).
		Scan(&in.UserID, &in.TeamID, &in.TeamName, &in.AppID, &in.BotUserID, &in.Installer, &in.ChannelID, &in.ChannelName, &in.BrokenAt, &ct, &wrapped, &version)
	if db.IsNoRows(err) {
		return nil, "", ErrNotConnected
	}
	if err != nil {
		return nil, "", err
	}
	p, n := tokenAAD(userID)
	v, err := s.Sec.OpenValue(ctx, wrapped, version, p, n, ct)
	if err != nil {
		return nil, "", err
	}
	return &in, string(v), nil
}

// Save stores an install from oauth.v2.access. A new install replaces the
// account's old one; installing again into the same workspace keeps the
// chosen channel. Either way the broken mark is cleared.
func (s *Service) Save(ctx context.Context, userID uuid.UUID, a *Access) error {
	return db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		p, n := tokenAAD(userID)
		ct, wrapped, version, err := s.Sec.SealValue(ctx, tx, userID.String(), p, n, []byte(a.AccessToken))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into slack_installs (user_id, team_id, team_name, app_id, bot_user_id, installer, ciphertext, dek_wrapped, kv_key_version)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			on conflict (user_id) do update set
				channel_id = case when slack_installs.team_id = excluded.team_id then slack_installs.channel_id end,
				channel_name = case when slack_installs.team_id = excluded.team_id then slack_installs.channel_name end,
				team_id = excluded.team_id, team_name = excluded.team_name, app_id = excluded.app_id, bot_user_id = excluded.bot_user_id,
				installer = excluded.installer, ciphertext = excluded.ciphertext, dek_wrapped = excluded.dek_wrapped,
				kv_key_version = excluded.kv_key_version, broken_at = null`,
			userID, a.Team.ID, a.Team.Name, a.AppID, a.BotUserID, a.AuthedUser.ID, ct, wrapped, version)
		return err
	})
}

// Remove deletes the user's install, drops what was queued for Slack and
// uninstalls the app from the workspace, best effort, so the token stops
// working there too.
func (s *Service) Remove(ctx context.Context, userID uuid.UUID) error {
	_, tok, err := s.token(ctx, userID)
	if errors.Is(err, ErrNotConnected) {
		return events.DropQueued(ctx, s.Pool, userID, events.ChannelSlack)
	}
	if err == nil {
		uctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if uerr := s.Client.Uninstall(uctx, tok); uerr != nil {
			s.Log.Info("slack uninstall on remove", "event", "slack_remove", "user_id", userID.String(), "err", errCode(uerr))
		}
		cancel()
	}
	if _, err := s.Pool.Exec(ctx, "delete from slack_installs where user_id = $1", userID); err != nil {
		return err
	}
	return events.DropQueued(ctx, s.Pool, userID, events.ChannelSlack)
}

// ErrPrivateChannel is a private channel the bot is not in.
var ErrPrivateChannel = errors.New("slack: the bot is not in that private channel")

// ErrNoChannel is a channel name or id Slack does not know.
var ErrNoChannel = errors.New("slack: no such channel")

// Channels lists where the user can send.
func (s *Service) Channels(ctx context.Context, userID uuid.UUID) ([]Channel, error) {
	_, tok, err := s.token(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.Client.Channels(ctx, tok)
}

// SetChannel sends to a channel (by id, or by name with or without "#"),
// or to the installer's DM when ref is "". It clears the broken mark,
// since a missing channel is one way to break.
func (s *Service) SetChannel(ctx context.Context, userID uuid.UUID, ref string) (*Install, error) {
	_, tok, err := s.token(ctx, userID)
	if err != nil {
		return nil, err
	}
	if ref == "" {
		if _, err := s.Pool.Exec(ctx, "update slack_installs set channel_id = null, channel_name = null, broken_at = null where user_id = $1", userID); err != nil {
			return nil, err
		}
		return s.Get(ctx, userID)
	}
	var ch *Channel
	if isChannelID(ref) {
		ch, err = s.Client.ChannelInfo(ctx, tok, ref)
		var ae *APIError
		if errors.As(err, &ae) && (ae.Code == "channel_not_found" || ae.Code == "is_archived") {
			return nil, ErrNoChannel
		}
		if err != nil {
			return nil, err
		}
	} else {
		name := trimHash(ref)
		all, err := s.Client.Channels(ctx, tok)
		if err != nil {
			return nil, err
		}
		for i := range all {
			if all[i].Name == name {
				ch = &all[i]
				break
			}
		}
		if ch == nil {
			return nil, ErrNoChannel
		}
	}
	if ch.Private && !ch.Member {
		return nil, ErrPrivateChannel
	}
	if _, err := s.Pool.Exec(ctx, "update slack_installs set channel_id = $2, channel_name = $3, broken_at = null where user_id = $1", userID, ch.ID, ch.Name); err != nil {
		return nil, err
	}
	return s.Get(ctx, userID)
}

func isChannelID(s string) bool {
	if len(s) < 9 || (s[0] != 'C' && s[0] != 'G') {
		return false
	}
	for _, r := range s {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func trimHash(s string) string {
	for len(s) > 0 && s[0] == '#' {
		s = s[1:]
	}
	return s
}

// MarkBroken records, once, that Slack refused the user's install: it sets
// broken_at and writes one notify_channel_broken account email in the same
// transaction (I-692's rule). Nothing is sent to Slack while it is set.
func (s *Service) MarkBroken(ctx context.Context, userID uuid.UUID, why string) {
	now := s.Now()
	marked := false
	err := db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		var team string
		err := tx.QueryRow(ctx, "update slack_installs set broken_at = $2 where user_id = $1 and broken_at is null returning team_name", userID, now).Scan(&team)
		if db.IsNoRows(err) {
			return nil // already marked, or gone: one email per break
		}
		if err != nil {
			return err
		}
		marked = true
		_, err = events.InsertAccount(ctx, tx, userID, now, events.KindChannelBroken, map[string]any{"channel": events.ChannelSlack, "space": team, "since": now.UTC().Format(time.RFC3339)})
		return err
	})
	if err != nil {
		s.Log.Error("mark channel broken", "event", "notify_fail", "channel", "slack", "err", err.Error())
		return
	}
	if !marked {
		return
	}
	s.Log.Warn("notification channel refused", "event", "notify_fail", "channel", "slack", "user_id", userID.String(), "reason", why)
}

// MarkTeamBroken is an app_uninstalled (every install in the workspace) or
// tokens_revoked (the installs whose bot is in botIDs) event.
func (s *Service) MarkTeamBroken(ctx context.Context, teamID string, botIDs []string, why string) {
	q := "select user_id from slack_installs where team_id = $1 and broken_at is null"
	args := []any{teamID}
	if botIDs != nil {
		q += " and bot_user_id = any($2)"
		args = append(args, botIDs)
	}
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		s.Log.Error("slack event lookup", "event", "notify_fail", "channel", "slack", "err", err.Error())
		return
	}
	var users []uuid.UUID
	for rows.Next() {
		var u uuid.UUID
		if rows.Scan(&u) == nil {
			users = append(users, u)
		}
	}
	rows.Close()
	for _, u := range users {
		s.MarkBroken(ctx, u, why)
	}
}

// ClearBroken is a test that got through.
func (s *Service) ClearBroken(ctx context.Context, userID uuid.UUID) {
	if _, err := s.Pool.Exec(ctx, "update slack_installs set broken_at = null where user_id = $1", userID); err != nil {
		s.Log.Error("clear channel broken", "event", "notify_fail", "channel", "slack", "err", err.Error())
	}
}

// pace reserves the next slot for a channel and waits for it.
func (s *Service) pace(ctx context.Context, key string) error {
	gap := s.Pace
	if gap == 0 {
		gap = 1100 * time.Millisecond
	}
	now := time.Now()
	s.mu.Lock()
	if s.next == nil {
		s.next = map[string]time.Time{}
	}
	at := s.next[key]
	if at.Before(now) {
		at = now
	}
	s.next[key] = at.Add(gap)
	for k, t := range s.next {
		if t.Before(now) {
			delete(s.next, k)
		}
	}
	s.mu.Unlock()
	d := at.Sub(now)
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Send posts msg (text and blocks) for the user: to the chosen channel, or
// to the installer's DM. A question's message is recorded so it can be
// updated when the question closes. A refusal that means the install is
// gone marks it broken before the error goes back.
func (s *Service) Send(ctx context.Context, userID uuid.UUID, msg map[string]any, questionID uuid.UUID) error {
	return s.send(ctx, userID, msg, questionID, false)
}

// Test is `repose notify test`'s send: tried on a broken install too, and
// one that gets through clears the mark (I-692's rule).
func (s *Service) Test(ctx context.Context, userID uuid.UUID, msg map[string]any) error {
	return s.send(ctx, userID, msg, uuid.Nil, true)
}

func (s *Service) send(ctx context.Context, userID uuid.UUID, msg map[string]any, questionID uuid.UUID, test bool) error {
	in, tok, err := s.token(ctx, userID)
	if err != nil {
		return err
	}
	if in.BrokenAt != nil && !test {
		return ErrNotConnected
	}
	target := in.ChannelID
	if target == "" {
		target = in.Installer // chat.postMessage to a user id opens the app's DM with them
	}
	if err := s.pace(ctx, in.TeamID+"/"+target); err != nil {
		return err
	}
	body := map[string]any{"channel": target, "unfurl_links": false, "unfurl_media": false}
	for k, v := range msg {
		body[k] = v
	}
	ch, ts, err := s.Client.Post(ctx, tok, body)
	if Broken(err) {
		s.MarkBroken(ctx, userID, errCode(err))
	}
	if err != nil {
		return err
	}
	if test && in.BrokenAt != nil {
		s.ClearBroken(ctx, userID)
	}
	if questionID != uuid.Nil {
		if _, err := s.Pool.Exec(ctx, `insert into slack_messages (question_id, user_id, channel, ts) values ($1, $2, $3, $4)
			on conflict (question_id) do update set channel = excluded.channel, ts = excluded.ts`, questionID, userID, ch, ts); err != nil {
			s.Log.Error("slack message record", "event", "notify_fail", "channel", "slack", "question_id", questionID.String(), "err", err.Error())
		}
	}
	return nil
}

// Update replaces a question's message in place (chat.update): how it
// closed, and no buttons. A question that never reached Slack, or an
// install that is gone, has nothing to update.
func (s *Service) Update(ctx context.Context, userID, questionID uuid.UUID, msg map[string]any) error {
	var ch, ts string
	err := s.Pool.QueryRow(ctx, "select channel, ts from slack_messages where question_id = $1 and user_id = $2", questionID, userID).Scan(&ch, &ts)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	in, tok, err := s.token(ctx, userID)
	if errors.Is(err, ErrNotConnected) {
		return nil
	}
	if err != nil {
		return err
	}
	if in.BrokenAt != nil {
		return nil
	}
	if err := s.pace(ctx, in.TeamID+"/"+ch); err != nil {
		return err
	}
	body := map[string]any{"channel": ch, "ts": ts}
	for k, v := range msg {
		body[k] = v
	}
	err = s.Client.Call(ctx, tok, "chat.update", body, nil)
	var ae *APIError
	if errors.As(err, &ae) && (ae.Code == "message_not_found" || ae.Code == "cant_update_message" || ae.Code == "edit_window_closed") {
		return nil // deleted in Slack, or too old: nothing left to say it on
	}
	if Broken(err) {
		s.MarkBroken(ctx, userID, errCode(err))
	}
	return err
}

// Owner is who may answer a question in Slack: the install of the
// question's project's owner. ok is false when the press is not theirs
// (another Slack user, another workspace, or an account with no install).
func (s *Service) Owner(ctx context.Context, questionID uuid.UUID, teamID, slackUser string) (userID uuid.UUID, ok bool, err error) {
	err = s.Pool.QueryRow(ctx, `select p.user_id from questions q join projects p on p.id = q.project_id where q.id = $1`, questionID).Scan(&userID)
	if db.IsNoRows(err) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	in, err := s.Get(ctx, userID)
	if errors.Is(err, ErrNotConnected) {
		return userID, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	return userID, in.TeamID == teamID && in.Installer == slackUser, nil
}

// errCode is an error's Slack code, or a few words: what a log line may carry.
func errCode(err error) string {
	var ae *APIError
	var st *StatusError
	switch {
	case errors.As(err, &ae):
		return ae.Code
	case errors.As(err, &st):
		return st.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "could not connect"
}

// ErrCode is errCode for the http layer's log lines.
func ErrCode(err error) string { return errCode(err) }

// TokenFor is the user's install and bot token, for a call the http layer
// makes itself (views.open, which must answer a press within 3 seconds).
func (s *Service) TokenFor(ctx context.Context, userID uuid.UUID) (*Install, string, error) {
	return s.token(ctx, userID)
}
