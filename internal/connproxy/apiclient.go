package connproxy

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

	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// APIClient is the proxy's client for the api's three internal routes,
// over mutual TLS with the proxy's own certificate (common name
// connector-proxy). It is the KeyStore, the StateSource and the Events
// sink.
type APIClient struct {
	base string
	hc   *http.Client
}

// apiTimeout bounds one call to the api's internal routes: a state pull
// (every 5 s), a key read or post (at start and rotation), an event
// post. The state pull also has its own 5 s context.
const apiTimeout = 15 * time.Second

// NewAPIClient returns a client for the api at base
// (https://10.200.3.4:8444). hc carries the proxy's client certificate
// and the api's CA; nil is a plain client, for tests.
func NewAPIClient(base string, hc *http.Client) *APIClient {
	if hc == nil {
		hc = &http.Client{Timeout: apiTimeout}
	}
	return &APIClient{base: strings.TrimSuffix(base, "/"), hc: hc}
}

func (c *APIClient) do(ctx context.Context, method, path string, in, out any) error {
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
		var ue interface{ Unwrap() error }
		if errors.As(err, &ue) && ue.Unwrap() != nil {
			err = ue.Unwrap()
		}
		return fmt.Errorf("api %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("api %s: reading answer: %w", path, err)
	}
	if resp.StatusCode >= 300 {
		var eb cpc.ErrorBody
		_ = json.Unmarshal(b, &eb) // a body that is not ours leaves the code empty; the status says enough
		return &APIError{Status: resp.StatusCode, Code: eb.Error}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("api %s: bad answer: %w", path, err)
	}
	return nil
}

// APIError is an api's error answer to the proxy.
type APIError struct {
	Status int
	Code   string
}

func (e *APIError) Error() string { return fmt.Sprintf("api answered %d %s", e.Status, e.Code) }

// State implements StateSource.
func (c *APIClient) State(ctx context.Context) (cpc.State, error) {
	var s cpc.State
	err := c.do(ctx, http.MethodGet, cpc.APIPathState, nil, &s)
	return s, err
}

// Keys implements KeyStore.
func (c *APIClient) Keys(ctx context.Context) ([]cpc.KeyRow, error) {
	var kr cpc.KeysResponse
	err := c.do(ctx, http.MethodGet, cpc.APIPathKeys, nil, &kr)
	return kr.Keys, err
}

// PostKey implements KeyStore.
func (c *APIClient) PostKey(ctx context.Context, row cpc.KeyRow) error {
	return c.do(ctx, http.MethodPost, cpc.APIPathKeys, row, nil)
}

// Event tells the api one thing the proxy saw (an upstream 401).
func (c *APIClient) Event(ctx context.Context, ev cpc.Event) error {
	return c.do(ctx, http.MethodPost, cpc.APIPathEvents, ev, nil)
}

// Events posts a batch of events in one call (the minute's egress).
func (c *APIClient) Events(ctx context.Context, evs []cpc.Event) error {
	return c.do(ctx, http.MethodPost, cpc.APIPathEvents, cpc.EventsRequest{Events: evs}, nil)
}
