package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
)

func fakeCloudTrial(t *testing.T, f *Fake) CloudTrialStatusView {
	t.Helper()
	var b struct {
		CloudTrial *CloudTrialStatusView `json:"cloud_trial"`
	}
	call(t, f, "GET", "/v1/billing", tok, nil).json(t, &b)
	if b.CloudTrial == nil {
		t.Fatal("GET /billing carries no cloud_trial")
	}
	return *b.CloudTrial
}

func noPlanWithTrial(t *testing.T, ct CloudTrialStatusView) *Fake {
	t.Helper()
	f := New(Options{Billing: true})
	t.Cleanup(f.Close)
	mode := BillingNone
	if err := f.SetBillingState(BillingState{Mode: &mode, CloudTrial: &ct}); err != nil {
		t.Fatal(err)
	}
	return f
}

// An account with no GitHub identity connects GitHub: the cardless cloud
// trial it was refused for no_github opens, and starts (I-2361).
func TestFakeGitHubConnectOpensTheCloudTrial(t *testing.T) {
	f := noPlanWithTrial(t, CloudTrialStatusView{Reason: "no_github", CardAvailable: true})
	if ct := fakeCloudTrial(t, f); ct.Eligible || ct.Reason != "no_github" {
		t.Fatalf("before connecting: %+v", ct)
	}
	wantErr(t, call(t, f, "POST", "/v1/billing/cloud-trial", tok, nil), 403, "forbidden")

	// A GitHub user who cannot reach the installation connects nothing.
	wantErr(t, call(t, f, "POST", "/v1/connectors/github/setup", tok, map[string]any{"installation_id": "42", "code": "other-user"}), 403, "forbidden")
	if ct := fakeCloudTrial(t, f); ct.Eligible || ct.Reason != "no_github" {
		t.Fatalf("after a refused connect: %+v", ct)
	}

	want(t, call(t, f, "POST", "/v1/connectors/github/setup", tok, map[string]any{"installation_id": "42", "code": "c1"}), 200)
	wantCT := CloudTrialStatusView{Eligible: true, Reason: "eligible", Plan: "solo", Days: 7, MemoryGB: 8, DiskGB: 50, EgressGB: 25, SeatsAvailable: true, CardAvailable: true}
	if ct := fakeCloudTrial(t, f); ct != wantCT {
		t.Fatalf("after connecting: %+v, want %+v", ct, wantCT)
	}
	var me struct {
		Billing struct {
			CloudTrial *CloudTrialStatusView `json:"cloud_trial"`
		} `json:"billing"`
	}
	call(t, f, "GET", "/v1/me", tok, nil).json(t, &me)
	if me.Billing.CloudTrial == nil || *me.Billing.CloudTrial != wantCT {
		t.Fatalf("GET /me cloud_trial = %+v, want %+v", me.Billing.CloudTrial, wantCT)
	}
	want(t, call(t, f, "POST", "/v1/billing/cloud-trial", tok, nil), 200)
	if ct := fakeCloudTrial(t, f); ct.Eligible || ct.Reason != "active" {
		t.Fatalf("after starting the trial: %+v", ct)
	}
}

// Connecting GitHub changes no other answer: an account GitHub already
// knows keeps its refusal, and a refresh without a code names nobody.
func TestFakeGitHubConnectLeavesOtherTrialAnswers(t *testing.T) {
	for _, reason := range []string{"already_used", "github_too_new", "github_no_activity", "trial_seats_full", "disabled"} {
		f := noPlanWithTrial(t, CloudTrialStatusView{Reason: reason})
		want(t, call(t, f, "POST", "/v1/connectors/github/setup", tok, map[string]any{"installation_id": "42", "code": "c1"}), 200)
		if ct := fakeCloudTrial(t, f); ct.Eligible || ct.Reason != reason {
			t.Errorf("%s became %+v after connecting GitHub", reason, ct)
		}
	}

	// A working connector refreshed without a code (setup_action=update) binds
	// the missing GitHub identity from its stored user token and opens the trial.
	f := noPlanWithTrial(t, CloudTrialStatusView{Reason: "already_used"})
	want(t, call(t, f, "POST", "/v1/connectors/github/setup", tok, map[string]any{"installation_id": "42", "code": "c1"}), 200)
	ct := CloudTrialStatusView{Reason: "no_github"}
	if err := f.SetBillingState(BillingState{CloudTrial: &ct}); err != nil {
		t.Fatal(err)
	}
	want(t, call(t, f, "POST", "/v1/connectors/github/setup", tok, map[string]any{"installation_id": "42"}), 200)
	if got := fakeCloudTrial(t, f); !got.Eligible || got.Reason != "eligible" {
		t.Fatalf("a refresh without a code left the trial %+v, want eligible", got)
	}
}

// With a local install page, install-url points at it, and finishing the
// install sends the browser to the dashboard's setup URL with what the
// dashboard posts to setup.
func TestFakeGitHubLocalInstall(t *testing.T) {
	f := noPlanWithTrial(t, CloudTrialStatusView{Reason: "no_github"})
	installURL := func(state string, hdr map[string]string) string {
		t.Helper()
		req, _ := http.NewRequest("GET", f.URL()+"/v1/connectors/github/install-url?state="+url.QueryEscape(state), nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var out struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out.URL
	}

	// Without the local page, GitHub's own.
	if got := installURL("s0", nil); got != "https://github.com/apps/repose-test/installations/new?state=s0" {
		t.Fatalf("install-url = %q", got)
	}

	f.SetGitHubInstallBase("http://127.0.0.1:1/github/install")
	if got := installURL("s1", map[string]string{"Origin": "http://localhost:5173"}); got != "http://127.0.0.1:1/github/install?state=s1" {
		t.Fatalf("local install-url = %q", got)
	}
	if _, err := f.CompleteGitHubInstall("never-started"); err == nil {
		t.Fatal("an install nobody started finished")
	}
	back, err := f.CompleteGitHubInstall("s1")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(back)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Scheme+"://"+u.Host != "http://localhost:5173" || u.Path != "/connectors/connect/github" || q.Get("state") != "s1" ||
		q.Get("installation_id") != FakeGitHubInstallation || q.Get("code") == "" || q.Get("setup_action") != "install" {
		t.Fatalf("the install sends the browser to %q", back)
	}
	if _, err := f.CompleteGitHubInstall("s1"); err == nil {
		t.Fatal("one install finished twice")
	}

	// The dashboard posts what came back; the trial opens.
	want(t, call(t, f, "POST", "/v1/connectors/github/setup", tok, map[string]any{"installation_id": q.Get("installation_id"), "code": q.Get("code")}), 200)
	if ct := fakeCloudTrial(t, f); !ct.Eligible || ct.Reason != "eligible" {
		t.Fatalf("after the local install: %+v", ct)
	}

	// A Referer names the dashboard when no Origin does; neither sends
	// the browser nowhere.
	installURL("s2", map[string]string{"Referer": "http://localhost:4173/billing"})
	if back, err := f.CompleteGitHubInstall("s2"); err != nil || len(back) < 21 || back[:21] != "http://localhost:4173" {
		t.Fatalf("an install started with a Referer goes to %q (%v)", back, err)
	}
	installURL("s3", nil)
	if back, err := f.CompleteGitHubInstall("s3"); err != nil || back != "" {
		t.Fatalf("an install started without an origin goes to %q (%v)", back, err)
	}
}
