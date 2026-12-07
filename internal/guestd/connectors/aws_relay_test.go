package connectors

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	cn "github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// TestAWSRelayExtractsTargetAndStripsAuth (DECISIONS I-1936): guestd
// extracts the SigV4 credential scope's region/service into
// Repose-AWS-Target while stripping Authorization unconditionally.
func TestAWSRelayExtractsTargetAndStripsAuth(t *testing.T) {
	h, _ := newTestHandler(t)
	var gotAuth, gotTarget, gotSealed string
	host := &fakeHost{h: func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotTarget = r.Header.Get(cn.HeaderAWSTarget)
		gotSealed = r.Header.Get(cn.HeaderSealed)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}}
	h.DialHost = host.dial
	base := serve(t, h)
	d := &hostdv1.ConnectorDelivery{
		Name:             "aws",
		ConnectorId:      "0193d000-0000-7000-8000-000000000001",
		Kind:             string(cn.KindAWS),
		Transport:        string(cn.TransportRelay),
		Grant:            cn.GrantLive,
		GrantExpiresUnix: time.Now().Add(time.Hour).Unix(),
		State:            cn.StateOK,
		Sealed:           []byte("U0VBTEVE"),
	}
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{d}); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, base+"/aws/my-bucket?list-type=2", nil)
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=repose-connector/20261204/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-date, Signature=dummy")
	resp, err := noFollow.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if gotAuth != "" {
		t.Fatalf("Authorization was not stripped: %q", gotAuth)
	}
	if gotTarget != "us-east-1/s3" {
		t.Fatalf("Repose-AWS-Target = %q, want us-east-1/s3", gotTarget)
	}
	if gotSealed != "U0VBTEVE" {
		t.Fatalf("Repose-Sealed = %q", gotSealed)
	}
}
