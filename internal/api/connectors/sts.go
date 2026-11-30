package connectors

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// STS is the call the AWS connect check makes: AssumeRoleWithWebIdentity
// with a token from repose's issuer. It needs no AWS credential.
type STS interface {
	AssumeRole(ctx context.Context, roleArn, token, session string) error
}

// STSError is STS's refusal: its Code (AccessDenied,
// InvalidIdentityToken, ...).
type STSError struct {
	Status int
	Code   string
}

func (e *STSError) Error() string { return fmt.Sprintf("sts %d %s", e.Status, e.Code) }

// HTTPSTS calls STS's query API at Endpoint (https://sts.amazonaws.com/).
type HTTPSTS struct {
	Endpoint string
	Client   *http.Client
}

// AssumeRole implements STS.
func (h *HTTPSTS) AssumeRole(ctx context.Context, roleArn, token, session string) error {
	ep := h.Endpoint
	if ep == "" {
		ep = "https://sts.amazonaws.com/"
	}
	hc := h.Client
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	form := url.Values{"Action": {"AssumeRoleWithWebIdentity"}, "Version": {"2011-06-15"}, "RoleArn": {roleArn},
		"RoleSessionName": {session}, "WebIdentityToken": {token}, "DurationSeconds": {"900"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("sts unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var e struct {
		Error struct {
			Code string `xml:"Code"`
		} `xml:"Error"`
	}
	_ = xml.Unmarshal(b, &e)
	return &STSError{Status: resp.StatusCode, Code: e.Error.Code}
}
