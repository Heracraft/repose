//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

func TestCloudTrialCLIEligibleRunLoginStatusAndAccount(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	sellOwn(t, fake)
	if err := fake.SetBillingState(fakeapi.BillingState{
		CloudTrial: &fakeapi.CloudTrialStatusView{
			Eligible:       true,
			Reason:         "eligible",
			Plan:           "solo",
			Days:           7,
			MemoryGB:       8,
			DiskGB:         50,
			EgressGB:       25,
			SeatsAvailable: true,
			CardAvailable:  true,
		},
	}); err != nil {
		t.Fatal(err)
	}

	e := newLifecycleEnv(t, fake)

	// 1. Before first cloud create: login --status and account show trial available (no card).
	var out bytes.Buffer
	e.Out = &out
	if err := loginStatus(context.Background(), e); err != nil {
		t.Fatalf("loginStatus before create: %v", err)
	}
	if !strings.Contains(out.String(), "Solo 7-day free trial available, no card") {
		t.Fatalf("loginStatus before create = %q", out.String())
	}

	out.Reset()
	if err := runAccount(context.Background(), e); err != nil {
		t.Fatalf("runAccount before create: %v", err)
	}
	if !strings.Contains(out.String(), "Solo 7-day free trial available, no card") {
		t.Fatalf("account before create = %q", out.String())
	}

	// 2. First `repose run` creates a cloud machine with no card or browser checkout!
	var errOut strings.Builder
	e.ErrOut = &errOut
	p, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "trial-app"}, nil)
	if err != nil {
		t.Fatalf("createProjectForRun eligible: %v (%s)", err, errOut.String())
	}
	if p.Slug != "trial-app" {
		t.Fatalf("created slug = %q, want trial-app", p.Slug)
	}

	// 3. After create: login --status and account report active Solo free trial + 8 GB / 50 GB / 25 GB limits.
	out.Reset()
	if err := loginStatus(context.Background(), e); err != nil {
		t.Fatalf("loginStatus active: %v", err)
	}
	if !strings.Contains(out.String(), "Solo free trial until") || !strings.Contains(out.String(), "(no card)") {
		t.Fatalf("loginStatus active = %q", out.String())
	}

	out.Reset()
	if err := runAccount(context.Background(), e); err != nil {
		t.Fatalf("runAccount active: %v", err)
	}
	acc := out.String()
	for _, want := range []string{"Solo free trial until", "8 GB RAM", "50 GB disk", "25 GB egress"} {
		if !strings.Contains(acc, want) {
			t.Fatalf("account active missing %q:\n%s", want, acc)
		}
	}

	// JSON output includes account and billing.
	e.JSON = true
	out.Reset()
	if err := runAccount(context.Background(), e); err != nil {
		t.Fatalf("runAccount --json: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("account --json invalid: %v\n%s", err, out.String())
	}
	if payload["account"] == nil || payload["billing"] == nil {
		t.Fatalf("account --json missing keys: %v", payload)
	}
}

func TestCloudTrialCLIDay6CountdownExpiredAndSeatsFull(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	e := newLifecycleEnv(t, fake)

	// Day 6 (18 hours left): account shows countdown.
	h18 := 18
	if err := fake.SetBillingState(fakeapi.BillingState{
		Pass: &struct {
			Plan        string `json:"plan"`
			Kind        string `json:"kind,omitempty"`
			Days        int    `json:"days"`
			DiskGB      int    `json:"disk_gb,omitempty"`
			EgressGB    int    `json:"egress_gb,omitempty"`
			EndsInHours *int   `json:"ends_in_hours,omitempty"`
			Ended       bool   `json:"ended"`
		}{Plan: "solo", Kind: "cloud_trial", Days: 7, DiskGB: 50, EgressGB: 25, EndsInHours: &h18},
	}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	e.Out = &out
	if err := runAccount(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Solo free trial (") || !strings.Contains(out.String(), "h left") {
		t.Fatalf("day 6 account = %q", out.String())
	}

	// Expired cloud_trial: account names Solo trial ended + billing URL.
	if err := fake.SetBillingState(fakeapi.BillingState{
		Pass: &struct {
			Plan        string `json:"plan"`
			Kind        string `json:"kind,omitempty"`
			Days        int    `json:"days"`
			DiskGB      int    `json:"disk_gb,omitempty"`
			EgressGB    int    `json:"egress_gb,omitempty"`
			EndsInHours *int   `json:"ends_in_hours,omitempty"`
			Ended       bool   `json:"ended"`
		}{Plan: "solo", Kind: "cloud_trial", Days: 7, Ended: true},
	}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runAccount(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Solo free trial ended") || !strings.Contains(out.String(), billingURL) {
		t.Fatalf("expired account = %q", out.String())
	}

	// trial_seats_full with card_available: account and firstRun show card-backed option.
	if err := fake.SetBillingState(fakeapi.BillingState{
		Pass: &struct {
			Plan        string `json:"plan"`
			Kind        string `json:"kind,omitempty"`
			Days        int    `json:"days"`
			DiskGB      int    `json:"disk_gb,omitempty"`
			EgressGB    int    `json:"egress_gb,omitempty"`
			EndsInHours *int   `json:"ends_in_hours,omitempty"`
			Ended       bool   `json:"ended"`
		}{Plan: ""},
		CloudTrial: &fakeapi.CloudTrialStatusView{
			Eligible:       false,
			Reason:         "trial_seats_full",
			Plan:           "solo",
			Days:           7,
			MemoryGB:       8,
			DiskGB:         50,
			EgressGB:       25,
			SeatsAvailable: false,
			CardAvailable:  true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runAccount(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "free trial spots full") || !strings.Contains(out.String(), billingURL) {
		t.Fatalf("seats full account = %q", out.String())
	}
}
