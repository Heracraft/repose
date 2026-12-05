package connectors

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// STS is AWS's AssumeRoleWithWebIdentity, with a token from repose's
// issuer: the connect check's, and each AWS grant's credentials, which
// the api assumes itself (DECISIONS I-1914). It needs no AWS credential.
type STS interface {
	AssumeRole(ctx context.Context, roleArn, token, session string) error
	// Credentials assumes roleArn for seconds, with policy as the session
	// policy ("" for none), and returns the credentials.
	Credentials(ctx context.Context, roleArn, token, session, policy string, seconds int) (*AWSCreds, error)
}

// AWSCreds are an assumed role's credentials.
type AWSCreds struct {
	AccessKeyID, SecretAccessKey, SessionToken string
	Expiration                                 time.Time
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

// AssumeRole implements STS: a 15-minute session, its credentials unused.
func (h *HTTPSTS) AssumeRole(ctx context.Context, roleArn, token, session string) error {
	_, err := h.Credentials(ctx, roleArn, token, session, "", 900)
	return err
}

// Credentials implements STS.
func (h *HTTPSTS) Credentials(ctx context.Context, roleArn, token, session, policy string, seconds int) (*AWSCreds, error) {
	ep := h.Endpoint
	if ep == "" {
		ep = "https://sts.amazonaws.com/"
	}
	hc := h.Client
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	form := url.Values{"Action": {"AssumeRoleWithWebIdentity"}, "Version": {"2011-06-15"}, "RoleArn": {roleArn},
		"RoleSessionName": {session}, "WebIdentityToken": {token}, "DurationSeconds": {strconv.Itoa(seconds)}}
	if policy != "" {
		form.Set("Policy", policy)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sts unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Code string `xml:"Code"`
			} `xml:"Error"`
		}
		_ = xml.Unmarshal(b, &e)
		return nil, &STSError{Status: resp.StatusCode, Code: e.Error.Code}
	}
	var ok struct {
		Result struct {
			Credentials struct {
				AccessKeyID     string `xml:"AccessKeyId"`
				SecretAccessKey string `xml:"SecretAccessKey"`
				SessionToken    string `xml:"SessionToken"`
				Expiration      string `xml:"Expiration"`
			} `xml:"Credentials"`
		} `xml:"AssumeRoleWithWebIdentityResult"`
	}
	if err := xml.Unmarshal(b, &ok); err != nil {
		return nil, &STSError{Status: resp.StatusCode, Code: "Unreadable"}
	}
	c := ok.Result.Credentials
	exp, err := time.Parse(time.RFC3339, c.Expiration)
	if err != nil || c.AccessKeyID == "" || c.SecretAccessKey == "" || c.SessionToken == "" {
		return nil, &STSError{Status: resp.StatusCode, Code: "Unreadable"}
	}
	return &AWSCreds{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Expiration: exp}, nil
}
