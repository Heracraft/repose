package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db"
)

// ErrProvisionFailed is `internal: identity provider unavailable` at first
// sign-in: no user row was created.
var ErrProvisionFailed = errors.New("identity provider unavailable")

// Identity is what the Management API tells us about a subject.
type Identity struct {
	Email       string
	GithubLogin string
	Username    string
	// Immutable GitHub account metadata from Logto's GitHub identity
	// (DECISIONS I-2361). Zero/nil when the user did not sign in with
	// GitHub or when the connector did not provide the field.
	GithubUserID         int64
	GithubCreatedAt      *time.Time
	GithubPublicRepos    *int
	GithubPublicActivity *int
	// GithubType is GitHub's userInfo.type ("User", "Bot", "Organization").
	GithubType string
}

// IdentitySource looks a subject up; the real one is Logto's Management
// API with client credentials.
type IdentitySource interface {
	Lookup(ctx context.Context, sub string) (Identity, error)
}

// LogtoManagement is the Management API client.
type LogtoManagement struct {
	issuer       string
	clientID     string
	clientSecret string
	http         *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
}

// NewLogtoManagement builds a client with M2M credentials.
func NewLogtoManagement(issuer, clientID, clientSecret string, client *http.Client) *LogtoManagement {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &LogtoManagement{issuer: strings.TrimRight(issuer, "/"), clientID: clientID, clientSecret: clientSecret, http: client}
}

func (m *LogtoManagement) accessToken(ctx context.Context) (string, error) {
	m.mu.Lock()
	if m.token != "" && time.Now().Before(m.expires.Add(-time.Minute)) {
		t := m.token
		m.mu.Unlock()
		return t, nil
	}
	m.mu.Unlock()
	form := url.Values{"grant_type": {"client_credentials"}, "resource": {"https://default.logto.app/api"}, "scope": {"all"}, "client_id": {m.clientID}, "client_secret": {m.clientSecret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.issuer+"/oidc/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := m.http.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }() // drained below
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("logto token: status %d", resp.StatusCode)
	}
	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return "", errors.New("logto token: malformed response")
	}
	m.mu.Lock()
	m.token, m.expires = tr.AccessToken, time.Now().Add(time.Duration(tr.ExpiresIn)*time.Second)
	m.mu.Unlock()
	return tr.AccessToken, nil
}

// Lookup implements IdentitySource.
func (m *LogtoManagement) Lookup(ctx context.Context, sub string) (Identity, error) {
	tok, err := m.accessToken(ctx)
	if err != nil {
		return Identity{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.issuer+"/api/users/"+url.PathEscape(sub), nil)
	if err != nil {
		return Identity{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := m.http.Do(req)
	if err != nil {
		return Identity{}, err
	}
	defer func() { _ = resp.Body.Close() }() // drained below
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Identity{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Identity{}, fmt.Errorf("logto users: status %d", resp.StatusCode)
	}
	var u struct {
		PrimaryEmail string `json:"primaryEmail"`
		Username     string `json:"username"`
		Identities   map[string]struct {
			UserID  string         `json:"userId"`
			Details map[string]any `json:"details"`
		} `json:"identities"`
	}
	if err := json.Unmarshal(body, &u); err != nil {
		return Identity{}, fmt.Errorf("logto users: %w", err)
	}
	id := Identity{Email: u.PrimaryEmail, Username: u.Username}
	if gh, ok := u.Identities["github"]; ok {
		// Logto's GitHub connector stores {userId, details: {id, name, avatar,
		// email, rawData}} with rawData = {userInfo: <GitHub's user object>,
		// userEmails}; the login lives at rawData.userInfo.login (seen on the
		// owner's account at the M2 gate, DECISIONS I-105). The two flatter
		// shapes are kept for older connector versions.
		var userInfo map[string]any
		if raw, ok := gh.Details["rawData"].(map[string]any); ok {
			if info, ok := raw["userInfo"].(map[string]any); ok {
				userInfo = info
			} else {
				userInfo = raw
			}
		}
		if login, ok := gh.Details["login"].(string); ok {
			id.GithubLogin = login
		} else if userInfo != nil {
			id.GithubLogin, _ = userInfo["login"].(string)
		}
		if id.Email == "" {
			id.Email, _ = gh.Details["email"].(string)
		}
		// Immutable GitHub numeric ID (DECISIONS I-2361): extract strictly
		// from Logto's github identity. Prefer userId, verify consistency with
		// rawData.userInfo.id when both are present (fail closed on mismatch).
		uid, okUID := parsePositiveInt64(gh.UserID)
		infoID, okInfoID := int64(0), false
		if userInfo != nil {
			infoID, okInfoID = parsePositiveInt64(userInfo["id"])
		}
		detID, okDetID := parsePositiveInt64(gh.Details["id"])
		switch {
		case okUID && okInfoID && uid != infoID:
			// Conflicting numeric IDs: fail closed (leave GithubUserID = 0).
		case okUID:
			id.GithubUserID = uid
		case okInfoID:
			id.GithubUserID = infoID
		case okDetID:
			id.GithubUserID = detID
		}
		if userInfo != nil {
			if typ, ok := userInfo["type"].(string); ok {
				id.GithubType = strings.TrimSpace(typ)
			}
			// Reject non-User or missing-type GitHub account objects (e.g. Bot,
			// Organization) from carrying verified identity or eligibility metadata.
			if !strings.EqualFold(id.GithubType, "User") {
				id.GithubUserID = 0
			} else {
				if rawCreated, ok := userInfo["created_at"].(string); ok && rawCreated != "" {
					if ts, err := time.Parse(time.RFC3339, rawCreated); err == nil {
						utc := ts.UTC()
						id.GithubCreatedAt = &utc
					}
				}
				repos, okRepos := parseNonNegInt(userInfo["public_repos"])
				gists, okGists := parseNonNegInt(userInfo["public_gists"])
				if okRepos {
					r := repos
					id.GithubPublicRepos = &r
				}
				if okRepos || okGists {
					act := repos + gists
					id.GithubPublicActivity = &act
				}
			}
		}
	}
	return id, nil
}

// parsePositiveInt64 parses a strictly positive integer from a JSON string or
// float64 (rejecting decimals, negatives, zero, and non-numeric strings).
func parsePositiveInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		for _, r := range s {
			if r < '0' || r > '9' {
				return 0, false
			}
		}
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err == nil && n > 0
	case float64:
		if x <= 0 || x != float64(int64(x)) {
			return 0, false
		}
		return int64(x), true
	case int64:
		return x, x > 0
	case int:
		return int64(x), x > 0
	}
	return 0, false
}

// parseNonNegInt parses a non-negative integer from a JSON number or string.
func parseNonNegInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		if x < 0 || x != float64(int(x)) {
			return 0, false
		}
		return int(x), true
	case int:
		return x, x >= 0
	case int64:
		return int(x), x >= 0
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		n, err := strconv.Atoi(s)
		return n, err == nil && n >= 0
	}
	return 0, false
}

var handleClean = regexp.MustCompile(`[^a-z0-9-]+`)
var handleDashes = regexp.MustCompile(`-{2,}`)

// DeriveHandle lowercases the login, replaces anything outside [a-z0-9-]
// with '-', collapses runs, trims, and caps at 32.
func DeriveHandle(login string) string {
	h := strings.ToLower(login)
	h = handleClean.ReplaceAllString(h, "-")
	h = handleDashes.ReplaceAllString(h, "-")
	h = strings.Trim(h, "-")
	if len(h) > 32 {
		h = strings.TrimRight(h[:32], "-")
	}
	if h == "" {
		h = "user"
	}
	return h
}

// emailLocal is the part of an address before '@' and before any '+tag',
// or "" when none of it survives DeriveHandle's alphabet, so an address
// like 日本@example.com falls through to the user-<sub> handle rather than
// to a shared "user".
func emailLocal(email string) string {
	local, _, ok := strings.Cut(email, "@")
	if !ok {
		return ""
	}
	local, _, _ = strings.Cut(local, "+")
	if strings.Trim(handleClean.ReplaceAllString(strings.ToLower(local), "-"), "-") == "" {
		return ""
	}
	return local
}

// Provisioner creates users on first sign-in.
type Provisioner struct {
	pool *db.Pool
	src  IdentitySource
}

// NewProvisioner builds one.
func NewProvisioner(pool *db.Pool, src IdentitySource) *Provisioner {
	return &Provisioner{pool: pool, src: src}
}

// EnsureUser returns the user for a subject, creating it from the
// identity provider when unknown. A provider failure creates nothing.
func (p *Provisioner) EnsureUser(ctx context.Context, sub string) (*store.User, error) {
	u, err := store.GetUserBySub(ctx, p.pool, sub)
	if err == nil {
		return u, nil
	}
	if !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	id, err := p.src.Lookup(ctx, sub)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrProvisionFailed, err)
	}
	login := id.GithubLogin
	if login == "" {
		login = id.Username
	}
	if login == "" {
		// An email sign-in: the address's name before any +tag (I-299).
		login = emailLocal(id.Email)
	}
	if login == "" {
		login = "user-" + sub
	}
	base := DeriveHandle(login)
	for i := 1; i <= 1000; i++ {
		handle := base
		if i > 1 {
			suffix := fmt.Sprintf("-%d", i)
			if len(base)+len(suffix) > 32 {
				handle = strings.TrimRight(base[:32-len(suffix)], "-") + suffix
			} else {
				handle = base + suffix
			}
		}
		uid := store.NewID()
		var email, gh *string
		if id.Email != "" {
			email = &id.Email
		}
		if id.GithubLogin != "" {
			gh = &id.GithubLogin
		}
		var ghID *int64
		if id.GithubUserID > 0 {
			v := id.GithubUserID
			ghID = &v
		}
		checkedAt := time.Now().UTC()
		// A new account has no plan and no credit (DECISIONS I-289):
		// billing_status none until a checkout's webhook arrives. The
		// The xl limit on the row matters only for an exempt account (a
		// subscribed one has its plan's); it starts at none, which
		// `repose-admin users limits` raises. The project limit starts at
		// the cap every account has (I-569) and can only be raised.
		err := db.InTx(ctx, p.pool, func(tx db.Tx) error {
			if _, err := tx.Exec(ctx, `insert into users (id, logto_sub, handle, email, github_login, github_user_id, github_created_at, github_public_repos, github_public_activity, github_checked_at, billing_status, trial_credit_cents, project_limit, xl_limit, billing_anchor)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'none', 0, $11, 0, now())`,
				uid, sub, handle, email, gh, ghID, id.GithubCreatedAt, id.GithubPublicRepos, id.GithubPublicActivity, checkedAt, billing.ProjectCap); err != nil {
				return err
			}
			// The welcome email (DECISIONS I-291): install, run, choose a
			// plan. An account event with no project, in the same commit
			// as the row, so a user exists with the email queued or not at
			// all.
			_, err := events.InsertAccount(ctx, tx, uid, time.Now(), "welcome", nil)
			return err
		})
		if err == nil {
			return store.GetUser(ctx, p.pool, uid)
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			if strings.Contains(pgErr.ConstraintName, "logto_sub") {
				return store.GetUserBySub(ctx, p.pool, sub) // raced with ourselves
			}
			continue // handle collision: -2, -3, ...
		}
		return nil, err
	}
	return nil, errors.New("could not derive a unique handle")
}

// GitHubRefreshCooldown bounds how often RefreshGitHub re-queries Logto for an
// existing user who still lacks activity or GitHub metadata.
const GitHubRefreshCooldown = 10 * time.Minute

// RefreshGitHub updates an existing user's stored GitHub eligibility metadata
// from Logto when it has never been checked (pre-migration users) or when
// force is true and GitHubRefreshCooldown has elapsed. Failures leave the user
// unchanged so Logto blips never break /me or /billing.
func (p *Provisioner) RefreshGitHub(ctx context.Context, u *store.User, force bool, now time.Time) (*store.User, error) {
	if p == nil || p.src == nil || u == nil || u.LogtoSub == nil || *u.LogtoSub == "" {
		return u, nil
	}
	if u.GithubCheckedAt != nil {
		if !force || now.Sub(*u.GithubCheckedAt) < GitHubRefreshCooldown {
			return u, nil
		}
	}
	id, err := p.src.Lookup(ctx, *u.LogtoSub)
	if err != nil {
		return u, err
	}
	var ghID *int64
	if id.GithubUserID > 0 {
		v := id.GithubUserID
		ghID = &v
	}
	var ghLogin *string
	if id.GithubLogin != "" {
		v := id.GithubLogin
		ghLogin = &v
	}
	checked := now.UTC()
	if _, err := p.pool.Exec(ctx, `update users
		set github_login = coalesce($2, github_login),
		    github_user_id = coalesce(github_user_id, $3),
		    github_created_at = coalesce($4, github_created_at),
		    github_public_repos = coalesce($5, github_public_repos),
		    github_public_activity = coalesce($6, github_public_activity),
		    github_checked_at = $7
		where id = $1`,
		u.ID, ghLogin, ghID, id.GithubCreatedAt, id.GithubPublicRepos, id.GithubPublicActivity, checked); err != nil {
		return u, err
	}
	fresh, err := store.GetUser(ctx, p.pool, u.ID)
	if err != nil {
		return u, err
	}
	return fresh, nil
}
