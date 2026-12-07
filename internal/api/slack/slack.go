// Package slack is the Slack channel's side of the api that is not
// rendering (DECISIONS I-1800): the Web API calls, the check that a request
// came from Slack, the signed state of an install, and the install row,
// whose bot token is a credential held as ciphertext under the account's
// data key.
//
// Nothing here logs a token, a message's text, an answer or anything a
// Slack user typed: ids, states and Slack's error codes only.
package slack

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Config is the app's credentials, from SLACK_CLIENT_ID,
// SLACK_CLIENT_SECRET and SLACK_SIGNING_SECRET. Without all three the
// channel is off: the install route answers `unavailable` and Slack's
// requests are refused.
type Config struct {
	ClientID      string
	ClientSecret  string
	SigningSecret string
	// APIBase is the api's public origin (https://api.repose.run): the
	// OAuth redirect is APIBase + RedirectPath.
	APIBase string
	// Dashboard is where the browser lands after an install.
	Dashboard string
	// WebAPI is Slack's Web API base; "" is https://slack.com/api. Tests
	// point it at a fake.
	WebAPI string
	// AuthorizeURL is Slack's OAuth page; "" is the real one.
	AuthorizeURL string
}

// Enabled says the channel is configured.
func (c Config) Enabled() bool {
	return c.ClientID != "" && c.ClientSecret != "" && c.SigningSecret != ""
}

// The api's Slack routes. The manifests in ops/slack name the same paths.
const (
	RedirectPath      = "/v1/slack/oauth"
	InteractivityPath = "/v1/slack/interactivity"
	EventsPath        = "/v1/slack/events"
)

// BotScopes are what the app asks for: post (also to a public channel it
// has not joined), open the DM with the installer, and list the channels
// the user may pick from.
var BotScopes = []string{"chat:write", "chat:write.public", "im:write", "channels:read", "groups:read"}

// RedirectURL is the OAuth redirect.
func (c Config) RedirectURL() string { return strings.TrimRight(c.APIBase, "/") + RedirectPath }

func (c Config) webAPI() string {
	if c.WebAPI != "" {
		return strings.TrimRight(c.WebAPI, "/")
	}
	return "https://slack.com/api"
}

// --- request signatures ---------------------------------------------------

// MaxSkew is how old a signed request may be. Slack's own advice is five
// minutes; an older one is a replay.
const MaxSkew = 5 * time.Minute

// Errors Verify answers.
var (
	ErrNoSignature  = errors.New("slack: no signature")
	ErrBadSignature = errors.New("slack: bad signature")
	ErrStale        = errors.New("slack: request too old")
)

// Verify checks a request's X-Slack-Signature over "v0:<timestamp>:<body>"
// with the signing secret, and that the timestamp is within MaxSkew of now.
func Verify(secret, timestamp, signature string, body []byte, now time.Time) error {
	if secret == "" || timestamp == "" || signature == "" {
		return ErrNoSignature
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return ErrBadSignature
	}
	if d := now.Sub(time.Unix(ts, 0)); d > MaxSkew || d < -MaxSkew {
		return ErrStale
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "v0:%s:", timestamp)
	mac.Write(body)
	want := "v0=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(signature)) {
		return ErrBadSignature
	}
	return nil
}

// Sign is Verify's other half, for tests and the local proof.
func Sign(secret string, ts time.Time, body []byte) (timestamp, signature string) {
	timestamp = strconv.FormatInt(ts.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "v0:%s:", timestamp)
	mac.Write(body)
	return timestamp, "v0=" + hex.EncodeToString(mac.Sum(nil))
}

// --- install state ----------------------------------------------------------

// StateTTL is how long an "Add to Slack" link works.
const StateTTL = 15 * time.Minute

// ErrState is a state that is forged, for another app, or expired.
var ErrState = errors.New("slack: the install link is not valid or has expired")

// State is the OAuth state: the repose user the install is for and when the
// link stops working, signed with the client secret so only this api can
// have minted it.
func (c Config) State(userID uuid.UUID, now time.Time) string {
	payload := userID.String() + "." + strconv.FormatInt(now.Add(StateTTL).Unix(), 10)
	mac := hmac.New(sha256.New, []byte("repose-slack-state-v1\x00"+c.ClientSecret))
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyState returns the user a state names.
func (c Config) VerifyState(state string, now time.Time) (uuid.UUID, error) {
	p, sig, ok := strings.Cut(state, ".")
	if !ok {
		return uuid.Nil, ErrState
	}
	raw, err1 := base64.RawURLEncoding.DecodeString(p)
	got, err2 := base64.RawURLEncoding.DecodeString(sig)
	if err1 != nil || err2 != nil {
		return uuid.Nil, ErrState
	}
	mac := hmac.New(sha256.New, []byte("repose-slack-state-v1\x00"+c.ClientSecret))
	mac.Write(raw)
	if !hmac.Equal(mac.Sum(nil), got) {
		return uuid.Nil, ErrState
	}
	id, exp, ok := strings.Cut(string(raw), ".")
	if !ok {
		return uuid.Nil, ErrState
	}
	until, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || now.After(time.Unix(until, 0)) {
		return uuid.Nil, ErrState
	}
	u, err := uuid.Parse(id)
	if err != nil {
		return uuid.Nil, ErrState
	}
	return u, nil
}

// InstallURL is Slack's "Add to Slack" page for userID.
func (c Config) InstallURL(userID uuid.UUID, now time.Time) string {
	base := c.AuthorizeURL
	if base == "" {
		base = "https://slack.com/oauth/v2/authorize"
	}
	return base + "?" + url.Values{
		"client_id":    {c.ClientID},
		"scope":        {strings.Join(BotScopes, ",")},
		"redirect_uri": {c.RedirectURL()},
		"state":        {c.State(userID, now)},
	}.Encode()
}

// --- Web API ----------------------------------------------------------------

// APIError is a Web API answer with ok=false: Slack's error code, which is
// safe to log (`invalid_auth`, `channel_not_found`).
type APIError struct {
	Method string
	Code   string
}

func (e *APIError) Error() string { return "slack: " + e.Method + ": " + e.Code }

// brokenCodes are the answers that mean the token or the place to post is
// gone for good: the outbox marks the channel broken and stops (I-1800,
// I-692's rule for Google Chat).
var brokenCodes = map[string]bool{
	"invalid_auth": true, "account_inactive": true, "token_revoked": true, "token_expired": true,
	"not_authed": true, "channel_not_found": true, "is_archived": true, "not_in_channel": true,
	"team_access_not_granted": true, "missing_scope": true, "user_not_found": true,
	"cannot_dm_bot": true, "user_disabled": true, "team_not_found": true,
}

// Broken says err means the install cannot post any more.
func Broken(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && brokenCodes[ae.Code]
}

// RateLimited is a 429; Slack says when to try again.
type RateLimited struct{ RetryAfter time.Duration }

func (e *RateLimited) Error() string { return "slack: rate limited" }

// StatusError is a non-200 answer from Slack's side (a 5xx).
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("slack: status %d", e.Code) }

// Client calls the Web API.
type Client struct {
	Config Config
	HTTP   *http.Client
}

var defaultHTTP = sync.OnceValue(func() *http.Client { return &http.Client{Timeout: 15 * time.Second} })

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTP()
}

// Call POSTs a JSON body to method with the bot token and decodes the
// answer into out (which may be nil).
func (c *Client) Call(ctx context.Context, token, method string, body any, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Config.webAPI()+"/"+method, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+token)
	return c.do(req, method, out)
}

// Form POSTs form values (the methods that take no JSON: oauth.v2.access,
// conversations.list and the like). basic sends the app's own client id
// and secret as HTTP Basic auth instead of a token.
func (c *Client) Form(ctx context.Context, token, method string, v url.Values, basic bool, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Config.webAPI()+"/"+method, strings.NewReader(v.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basic {
		req.SetBasicAuth(c.Config.ClientID, c.Config.ClientSecret)
	} else {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return c.do(req, method, out)
}

func (c *Client) do(req *http.Request, method string, out any) error {
	resp, err := c.http().Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // never the URL; it carries no secret, but keep the shape of the other senders
		}
		return fmt.Errorf("slack: %s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("slack: %s: %w", method, err)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		s, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return &RateLimited{RetryAfter: time.Duration(s) * time.Second}
	}
	if resp.StatusCode != http.StatusOK {
		return &StatusError{Code: resp.StatusCode}
	}
	var env struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("slack: %s: answer is not JSON", method)
	}
	if !env.OK {
		return &APIError{Method: method, Code: env.Error}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// Access is what oauth.v2.access answers that repose keeps.
type Access struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	AppID       string `json:"app_id"`
	BotUserID   string `json:"bot_user_id"`
	Team        struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"team"`
	AuthedUser struct {
		ID string `json:"id"`
	} `json:"authed_user"`
}

// Exchange trades an install's code for the bot token.
func (c *Client) Exchange(ctx context.Context, code string) (*Access, error) {
	var a Access
	if err := c.Form(ctx, "", "oauth.v2.access", url.Values{"code": {code}, "redirect_uri": {c.Config.RedirectURL()}}, true, &a); err != nil {
		return nil, err
	}
	if a.AccessToken == "" || a.TokenType != "bot" || a.Team.ID == "" || a.AuthedUser.ID == "" {
		return nil, errors.New("slack: oauth.v2.access answered without a bot token")
	}
	return &a, nil
}

// Channel is one a user may send to.
type Channel struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Private bool   `json:"is_private"`
	Member  bool   `json:"is_member"`
}

// Channels lists the workspace's public channels and the private ones the
// bot is in, which are the ones it can post to.
func (c *Client) Channels(ctx context.Context, token string) ([]Channel, error) {
	var out []Channel
	cursor := ""
	for range 10 { // 2,000 channels is the most a picker shows
		var page struct {
			Channels []struct {
				Channel
				Archived bool `json:"is_archived"`
			} `json:"channels"`
			Meta struct {
				Next string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		v := url.Values{"types": {"public_channel,private_channel"}, "exclude_archived": {"true"}, "limit": {"200"}}
		if cursor != "" {
			v.Set("cursor", cursor)
		}
		if err := c.Form(ctx, token, "conversations.list", v, false, &page); err != nil {
			return nil, err
		}
		for _, ch := range page.Channels {
			if ch.Archived || (ch.Private && !ch.Member) {
				continue
			}
			out = append(out, ch.Channel)
		}
		if cursor = page.Meta.Next; cursor == "" {
			break
		}
	}
	return out, nil
}

// ChannelInfo is conversations.info.
func (c *Client) ChannelInfo(ctx context.Context, token, id string) (*Channel, error) {
	var r struct {
		Channel struct {
			Channel
			Archived bool `json:"is_archived"`
		} `json:"channel"`
	}
	if err := c.Form(ctx, token, "conversations.info", url.Values{"channel": {id}}, false, &r); err != nil {
		return nil, err
	}
	if r.Channel.Archived {
		return nil, &APIError{Method: "conversations.info", Code: "is_archived"}
	}
	return &r.Channel.Channel, nil
}

// Post is chat.postMessage; it returns the channel Slack posted in (a DM's
// id when channel was a user id) and the message's ts.
func (c *Client) Post(ctx context.Context, token string, msg map[string]any) (channel, ts string, err error) {
	var r struct {
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	}
	if err := c.Call(ctx, token, "chat.postMessage", msg, &r); err != nil {
		return "", "", err
	}
	return r.Channel, r.TS, nil
}

// Uninstall removes the app from the workspace (apps.uninstall), which
// revokes the token. Best effort: a token already revoked answers an error
// the caller ignores.
func (c *Client) Uninstall(ctx context.Context, token string) error {
	return c.Form(ctx, token, "apps.uninstall", url.Values{"client_id": {c.Config.ClientID}, "client_secret": {c.Config.ClientSecret}}, false, nil)
}

// Respond posts to an interaction's response_url (an ephemeral refusal,
// for one). Only Slack's own hooks.slack.com is accepted.
func (c *Client) Respond(ctx context.Context, responseURL string, msg map[string]any) error {
	u, err := url.Parse(responseURL)
	slacks := err == nil && u.Scheme == "https" && u.Host == "hooks.slack.com" && u.User == nil
	fake := c.Config.WebAPI != "" && strings.HasPrefix(responseURL, c.Config.webAPI()+"/") // tests only
	if !slacks && !fake {
		return errors.New("slack: response_url is not Slack's")
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, responseURL, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http().Do(req)
	if err != nil {
		return errors.New("slack: response_url: could not connect")
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &StatusError{Code: resp.StatusCode}
	}
	return nil
}
