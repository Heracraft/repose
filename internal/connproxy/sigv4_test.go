package connproxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// TestSignSigV4OfficialVector checks our signer against the official AWS
// SigV4 GET vanilla test vector (docs.aws.amazon.com/IAM/latest/UserGuide/create-signed-request.html).
func TestSignSigV4OfficialVector(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://iam.amazonaws.com/?Action=ListUsers&Version=2010-05-08", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	creds := &connectors.SigV4Spec{
		AccessKeyID:     "AKIDEXAMPLE",
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
		Region:          "us-east-1",
	}
	ts := time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)
	signSigV4(req, nil, creds, "us-east-1", "iam", ts)

	got := req.Header.Get("Authorization")
	if !strings.HasPrefix(got, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, SignedHeaders=content-type;host;x-amz-content-sha256;x-amz-date, Signature=") {
		t.Fatalf("unexpected Authorization header: %s", got)
	}
	if req.Header.Get("X-Amz-Date") != "20150830T123600Z" {
		t.Fatalf("X-Amz-Date = %q", req.Header.Get("X-Amz-Date"))
	}
	if req.Header.Get("X-Amz-Content-Sha256") != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("X-Amz-Content-Sha256 = %q", req.Header.Get("X-Amz-Content-Sha256"))
	}
}

func TestSigV4CanonicalURI(t *testing.T) {
	u, _ := http.NewRequest(http.MethodGet, "https://s3.us-east-1.amazonaws.com/my-bucket/my%20file%20name.txt", nil)
	if got := sigV4CanonicalURI(u.URL, "s3"); got != "/my-bucket/my%20file%20name.txt" {
		t.Fatalf("s3 canonical URI = %q", got)
	}
	if got := sigV4CanonicalURI(u.URL, "lambda"); got != "/my-bucket/my%2520file%2520name.txt" {
		t.Fatalf("non-s3 canonical URI = %q", got)
	}
}

func TestRelayAWSSigV4(t *testing.T) {
	now := time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC)
	var gotHost, gotPath, gotQuery, gotAuth, gotToken, gotDate, gotTarget string
	var gotBody []byte
	answer401 := false
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotHost = req.URL.Host
		gotPath = req.URL.Path
		gotQuery = req.URL.RawQuery
		gotAuth = req.Header.Get("Authorization")
		gotToken = req.Header.Get("X-Amz-Security-Token")
		gotDate = req.Header.Get("X-Amz-Date")
		gotTarget = req.Header.Get(connectors.HeaderAWSTarget)
		if req.Body != nil {
			gotBody, _ = io.ReadAll(req.Body)
		}
		if answer401 {
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{"Content-Type": {"application/json"}, "X-Amzn-Errortype": {"UnauthorizedException"}},
				Body:       io.NopCloser(strings.NewReader(`{"message":"not authorized to perform: amplify:CreateWebHook"}`)),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
		}, nil
	})
	rg := newRig(t, nil)
	rg.now = now
	rg.s.Upstream = rt
	rg.setState(cpc.State{
		At:         now.UnixMilli(),
		Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}},
	})
	srv := rg.s

	// 1. Derive an AWS SigV4 child via /v1/derive.
	deriveReq := cpc.DeriveRequest{
		SigV4: &connectors.SigV4Spec{
			AccessKeyID:     "ASIAREALKEY",
			SecretAccessKey: "realsecretkey",
			SessionToken:    "realsessiontoken",
			Region:          "us-east-1",
			Partition:       "aws",
		},
		Binding: cpc.Binding{AccountID: "a1", ProjectID: "p1", GuestID: guest1, ConnectorID: "c-aws", GrantID: "gr1"},
		Exp:     now.Add(time.Hour).Unix(),
	}
	body, _ := json.Marshal(deriveReq)
	req := httptest.NewRequest(http.MethodPost, cpc.PathDerive, bytes.NewReader(body))
	w := httptest.NewRecorder()
	srv.manage(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("derive status = %d: %s", w.Code, w.Body.String())
	}
	var dr cpc.DeriveResponse
	if err := json.Unmarshal(w.Body.Bytes(), &dr); err != nil {
		t.Fatal(err)
	}

	// 2. Relay an MCP call (/mcp) -> aws-mcp.us-east-1.api.aws, signed with aws-mcp.
	mcpReq := httptest.NewRequest(http.MethodPost, "/r/c-aws/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	mcpReq.Header.Set(connectors.HeaderSealed, string(dr.Child))
	mcpReq.Header.Set(connectors.HeaderSource, "guest="+guest1)
	mcpReq.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	srv.relay(w, mcpReq, hostA)
	if w.Code != http.StatusOK {
		t.Fatalf("mcp relay status = %d: %s", w.Code, w.Body.String())
	}
	if gotHost != "aws-mcp.us-east-1.api.aws" || gotPath != "/mcp" {
		t.Fatalf("mcp upstream = %s%s", gotHost, gotPath)
	}
	if !strings.Contains(gotAuth, "Credential=ASIAREALKEY/20261204/us-east-1/aws-mcp/aws4_request") {
		t.Fatalf("mcp auth = %s", gotAuth)
	}
	if gotToken != "realsessiontoken" || gotDate != "20261204T010000Z" || gotTarget != "" {
		t.Fatalf("mcp headers: token=%q date=%q target=%q", gotToken, gotDate, gotTarget)
	}
	if string(gotBody) != `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` {
		t.Fatalf("mcp body = %q", string(gotBody))
	}

	// 3. Relay an S3 CLI call via Repose-AWS-Target -> s3.us-east-1.amazonaws.com, dummy SigV4 stripped.
	s3Req := httptest.NewRequest(http.MethodGet, "/r/c-aws/my-bucket?list-type=2", nil)
	s3Req.Header.Set(connectors.HeaderSealed, string(dr.Child))
	s3Req.Header.Set(connectors.HeaderSource, "guest="+guest1)
	s3Req.Header.Set(connectors.HeaderAWSTarget, "us-east-1/s3")
	s3Req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=repose-connector/20261204/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=dummy")
	s3Req.Header.Set("X-Amz-Security-Token", "dummy-token")
	w = httptest.NewRecorder()
	srv.relay(w, s3Req, hostA)
	if w.Code != http.StatusOK {
		t.Fatalf("s3 relay status = %d: %s", w.Code, w.Body.String())
	}
	if gotHost != "s3.us-east-1.amazonaws.com" || gotPath != "/my-bucket" || gotQuery != "list-type=2" {
		t.Fatalf("s3 upstream = %s%s?%s", gotHost, gotPath, gotQuery)
	}
	if !strings.Contains(gotAuth, "Credential=ASIAREALKEY/20261204/us-east-1/s3/aws4_request") || strings.Contains(gotAuth, "repose-connector") {
		t.Fatalf("s3 auth = %s", gotAuth)
	}
	if gotToken != "realsessiontoken" || gotTarget != "" {
		t.Fatalf("s3 token=%q target=%q", gotToken, gotTarget)
	}

	// 3b. A service's own 401 (Amplify's UnauthorizedException for an
	// action a narrow grant lacks) reaches the agent as AWS sent it, and
	// the connector stays working: the next call still relays.
	answer401 = true
	ampReq := httptest.NewRequest(http.MethodPost, "/r/c-aws/apps/d1a2b3c4d5e6f7/webhooks", strings.NewReader(`{}`))
	ampReq.Header.Set(connectors.HeaderSealed, string(dr.Child))
	ampReq.Header.Set(connectors.HeaderSource, "guest="+guest1)
	ampReq.Header.Set(connectors.HeaderAWSTarget, "us-east-1/amplify")
	w = httptest.NewRecorder()
	srv.relay(w, ampReq, hostA)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "amplify:CreateWebHook") || w.Header().Get("X-Amzn-Errortype") != "UnauthorizedException" {
		t.Fatalf("aws service 401: status=%d body=%s", w.Code, w.Body.String())
	}
	answer401 = false
	w = httptest.NewRecorder()
	srv.relay(w, s3Req, hostA)
	if w.Code != http.StatusOK {
		t.Fatalf("after an aws service 401: status=%d body=%s", w.Code, w.Body.String())
	}

	// 4. Forged Repose-AWS-Target is refused with 400.
	badReq := httptest.NewRequest(http.MethodGet, "/r/c-aws/my-bucket", nil)
	badReq.Header.Set(connectors.HeaderSealed, string(dr.Child))
	badReq.Header.Set(connectors.HeaderSource, "guest="+guest1)
	badReq.Header.Set(connectors.HeaderAWSTarget, "us-east-1/s3.evil.com")
	w = httptest.NewRecorder()
	srv.relay(w, badReq, hostA)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("forged target status = %d, want 400", w.Code)
	}

	// 5. Request body over MaxBody gets 413 request_too_large (not 502).
	bigReq := httptest.NewRequest(http.MethodPut, "/r/c-aws/my-bucket/big.bin", bytes.NewReader(make([]byte, MaxBody+1)))
	bigReq.Header.Set(connectors.HeaderSealed, string(dr.Child))
	bigReq.Header.Set(connectors.HeaderSource, "guest="+guest1)
	bigReq.Header.Set(connectors.HeaderAWSTarget, "us-east-1/s3")
	w = httptest.NewRecorder()
	srv.relay(w, bigReq, hostA)
	if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), "request_too_large") {
		t.Fatalf("oversized aws body: status=%d body=%s", w.Code, w.Body.String())
	}

	// 6. Revoking the SID cuts off AWS calls immediately.
	rg.setState(cpc.State{
		At:         now.UnixMilli(),
		RevokedSID: []string{dr.SID},
		Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}},
	})
	w = httptest.NewRecorder()
	srv.relay(w, s3Req, hostA)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), connectors.ErrGrantEnded) {
		t.Fatalf("revoked aws call: status=%d body=%s", w.Code, w.Body.String())
	}
}

// TestRelayAWSSpecialEndpointsAndGlobalSigningRegion (DECISIONS I-2337)
// verifies global AWS services normalize both host and SigV4 signing region
// (even when the guest sent a non-us-east-1 region), SES routes to email.*,
// and Bedrock routes data-plane paths to bedrock-runtime.*.
func TestRelayAWSSpecialEndpointsAndGlobalSigningRegion(t *testing.T) {
	now := time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)
	var gotHost, gotAuth string
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotHost = req.URL.Host
		gotAuth = req.Header.Get("Authorization")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{}`)),
		}, nil
	})
	rg := newRig(t, nil)
	rg.now = now
	rg.s.Upstream = rt
	rg.setState(cpc.State{
		At:         now.UnixMilli(),
		Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}},
	})
	deriveReq := cpc.DeriveRequest{
		SigV4: &connectors.SigV4Spec{
			AccessKeyID:     "ASIAREALKEY",
			SecretAccessKey: "realsecretkey",
			SessionToken:    "realsessiontoken",
			Region:          "eu-west-1",
			Partition:       "aws",
		},
		Binding: cpc.Binding{AccountID: "a1", ProjectID: "p1", GuestID: guest1, ConnectorID: "c-aws", GrantID: "gr1"},
		Exp:     now.Add(time.Hour).Unix(),
	}
	body, _ := json.Marshal(deriveReq)
	req := httptest.NewRequest(http.MethodPost, cpc.PathDerive, bytes.NewReader(body))
	w := httptest.NewRecorder()
	rg.s.manage(w, req)
	var dr cpc.DeriveResponse
	if err := json.Unmarshal(w.Body.Bytes(), &dr); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, path, target, wantHost, wantScope string
	}{
		{"ce global", "/", "eu-west-1/ce", "ce.us-east-1.amazonaws.com", "/20261215/us-east-1/ce/aws4_request"},
		{"budgets global", "/", "eu-west-1/budgets", "budgets.amazonaws.com", "/20261215/us-east-1/budgets/aws4_request"},
		{"iam global", "/", "eu-west-1/iam", "iam.amazonaws.com", "/20261215/us-east-1/iam/aws4_request"},
		{"ses email host", "/", "eu-west-1/ses", "email.eu-west-1.amazonaws.com", "/20261215/eu-west-1/ses/aws4_request"},
		{"bedrock control", "/foundation-models", "eu-west-1/bedrock", "bedrock.eu-west-1.amazonaws.com", "/20261215/eu-west-1/bedrock/aws4_request"},
		{"bedrock runtime", "/model/amazon.nova-pro-v1%3A0/converse", "eu-west-1/bedrock", "bedrock-runtime.eu-west-1.amazonaws.com", "/20261215/eu-west-1/bedrock/aws4_request"},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodPost, "/r/c-aws"+tc.path, strings.NewReader(`{}`))
		r.Header.Set(connectors.HeaderSealed, string(dr.Child))
		r.Header.Set(connectors.HeaderSource, "guest="+guest1)
		r.Header.Set(connectors.HeaderAWSTarget, tc.target)
		w := httptest.NewRecorder()
		rg.s.relay(w, r, hostA)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", tc.name, w.Code, w.Body.String())
		}
		if gotHost != tc.wantHost || !strings.Contains(gotAuth, tc.wantScope) {
			t.Errorf("%s: host=%q auth=%q, want host=%q scope=%q", tc.name, gotHost, gotAuth, tc.wantHost, tc.wantScope)
		}
	}
}
