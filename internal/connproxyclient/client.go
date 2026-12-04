package connproxyclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// API is what the api needs from the proxy. *Client is the real one; a
// test may substitute anything with these methods, but the fake in
// internal/fakes/connproxy is an HTTP server, so tests drive *Client.
type API interface {
	Check(ctx context.Context, req CheckRequest) (CheckResponse, error)
	Derive(ctx context.Context, req DeriveRequest) (DeriveResponse, error)
	Mint(ctx context.Context, req MintRequest) (MintResponse, error)
	Revoke(ctx context.Context, req RevokeRequest) (RevokeResponse, error)
	Sweep(ctx context.Context, req SweepRequest) (SweepResponse, error)
	Reseal(ctx context.Context, req ResealRequest) (ResealResponse, error)
	Rotate(ctx context.Context) (RotateResponse, error)
	Health(ctx context.Context) (HealthResponse, error)
}

// ErrUnreachable is any failure to get an answer from the proxy: refused,
// reset, timed out, or a 502/503/504 from something in front of it. A
// guest start never waits on it (DECISIONS I-1844): callers mark the grant
// pending and retry.
var ErrUnreachable = errors.New("connector proxy unreachable")

// Error is a proxy's error answer.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("connector proxy: %d %s: %s", e.Status, e.Code, e.Message)
}

// IsCode reports whether err is an *Error with code.
func IsCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// Client calls the proxy's management routes.
type Client struct {
	base string
	hc   *http.Client
}

// New returns a client for the proxy at base (https://10.200.3.4:8446).
// hc carries the api's client certificate (CNAPI) and the CA that issued
// the proxy's server certificate; nil uses http.DefaultClient, for tests.
func New(base string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{base: strings.TrimSuffix(base, "/"), hc: hc}
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrUnreachable, shortErr(err))
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("%w: reading answer", ErrUnreachable)
	}
	switch {
	case resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout:
		var eb ErrorBody
		if json.Unmarshal(b, &eb) == nil && eb.Error != "" && eb.Error != CodeKeysUnavailable {
			return &Error{Status: resp.StatusCode, Code: eb.Error, Message: eb.Message}
		}
		return fmt.Errorf("%w: status %d", ErrUnreachable, resp.StatusCode)
	case resp.StatusCode >= 300:
		var eb ErrorBody
		_ = json.Unmarshal(b, &eb)
		if eb.Error == "" {
			eb.Error = "http_" + fmt.Sprint(resp.StatusCode)
		}
		return &Error{Status: resp.StatusCode, Code: eb.Error, Message: eb.Message}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("connector proxy: bad answer to %s: %w", path, err)
	}
	return nil
}

// shortErr keeps an error's last part: no URL, which could carry nothing
// secret here but is noise in a log.
func shortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 {
		return s[i+2:]
	}
	return s
}

// Check runs POST /v1/check.
func (c *Client) Check(ctx context.Context, req CheckRequest) (CheckResponse, error) {
	var out CheckResponse
	return out, c.do(ctx, http.MethodPost, PathCheck, req, &out)
}

// Derive runs POST /v1/derive.
func (c *Client) Derive(ctx context.Context, req DeriveRequest) (DeriveResponse, error) {
	var out DeriveResponse
	return out, c.do(ctx, http.MethodPost, PathDerive, req, &out)
}

// Mint runs POST /v1/mint.
func (c *Client) Mint(ctx context.Context, req MintRequest) (MintResponse, error) {
	var out MintResponse
	return out, c.do(ctx, http.MethodPost, PathMint, req, &out)
}

// Revoke runs POST /v1/revoke.
func (c *Client) Revoke(ctx context.Context, req RevokeRequest) (RevokeResponse, error) {
	var out RevokeResponse
	return out, c.do(ctx, http.MethodPost, PathRevoke, req, &out)
}

// Sweep runs POST /v1/sweep.
func (c *Client) Sweep(ctx context.Context, req SweepRequest) (SweepResponse, error) {
	var out SweepResponse
	return out, c.do(ctx, http.MethodPost, PathSweep, req, &out)
}

// Reseal runs POST /v1/reseal.
func (c *Client) Reseal(ctx context.Context, req ResealRequest) (ResealResponse, error) {
	var out ResealResponse
	return out, c.do(ctx, http.MethodPost, PathReseal, req, &out)
}

// Rotate runs POST /v1/rotate.
func (c *Client) Rotate(ctx context.Context) (RotateResponse, error) {
	var out RotateResponse
	return out, c.do(ctx, http.MethodPost, PathRotate, struct{}{}, &out)
}

// Health runs GET /v1/health.
func (c *Client) Health(ctx context.Context) (HealthResponse, error) {
	var out HealthResponse
	return out, c.do(ctx, http.MethodGet, PathHealth, nil, &out)
}

var _ API = (*Client)(nil)
