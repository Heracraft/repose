//go:build !desktopd

package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

func TestHostStorageShowSetTestRm(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, _ := newRoundtripEnv(t, fake)
	out, errOut := &discardWriter{}, &discardWriter{}
	e.Out, e.ErrOut = out, errOut
	ctx := context.Background()

	// Unconfigured show.
	if err := HostStorageShowCmd(ctx, e); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.buf.String()); got != "No off-host snapshot storage configured." {
		t.Fatalf("unconfigured show = %q", got)
	}

	// Unconfigured show --json.
	out.buf.Reset()
	e.JSON = true
	if err := HostStorageShowCmd(ctx, e); err != nil {
		t.Fatal(err)
	}
	var unconf HostStorage
	if err := json.Unmarshal([]byte(out.buf.String()), &unconf); err != nil {
		t.Fatalf("json unconfigured: %v (%q)", err, out.buf.String())
	}
	if unconf.Configured {
		t.Fatalf("expected configured=false, got %+v", unconf)
	}
	e.JSON = false

	// Configure via environment variables; verify keys never leak to stdout or stderr.
	out.buf.Reset()
	errOut.buf.Reset()
	const accessKey = "AKIA1234567890ABCD"
	const secretKey = "super-secret-value-never-print"
	envMap := map[string]string{
		"AWS_ACCESS_KEY_ID":     accessKey,
		"AWS_SECRET_ACCESS_KEY": secretKey,
	}
	if err := HostStorageSetCmd(ctx, e, HostStorageSetOptions{
		Bucket:     "repose-snaps",
		Region:     "auto",
		Endpoint:   "https://acct.r2.cloudflarestorage.com",
		Prefix:     "prod/",
		DisableSSE: true,
		Getenv:     func(k string) string { return envMap[k] },
	}); err != nil {
		t.Fatal(err)
	}
	combined := out.buf.String() + errOut.buf.String()
	if strings.Contains(combined, accessKey) || strings.Contains(combined, secretKey) {
		t.Fatalf("credentials leaked in output: %q", combined)
	}
	if !strings.Contains(out.buf.String(), "repose-snaps") || !strings.Contains(out.buf.String(), "auto") {
		t.Fatalf("set output = %q", out.buf.String())
	}

	// Configured show (human + JSON) and GET /v1/hosts has_remote_storage.
	out.buf.Reset()
	if err := HostStorageShowCmd(ctx, e); err != nil {
		t.Fatal(err)
	}
	gotShow := out.buf.String()
	for _, want := range []string{"repose-snaps", "auto", "https://acct.r2.cloudflarestorage.com", "prod/", "disabled", "...ABCD"} {
		if !strings.Contains(gotShow, want) {
			t.Fatalf("show missing %q in:\n%s", want, gotShow)
		}
	}
	if strings.Contains(gotShow, accessKey) || strings.Contains(gotShow, secretKey) {
		t.Fatalf("show leaked credentials:\n%s", gotShow)
	}

	fake.AddOwnedHost("mac-mini")
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 1 || !hosts[0].HasRemoteStorage {
		t.Fatalf("expected has_remote_storage=true on GET /hosts, got %+v", hosts)
	}

	// Test storage: pass and fail.
	out.buf.Reset()
	if err := HostStorageTestCmd(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.buf.String(), "passed") {
		t.Fatalf("test output = %q", out.buf.String())
	}

	fake.SetHostStorageTestError("access denied for bucket repose-snaps")
	if err := HostStorageTestCmd(ctx, e); err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("expected test error, got %v", err)
	}
	fake.SetHostStorageTestError("")

	// Remove: declining keeps config.
	out.buf.Reset()
	err = HostStorageRmCmd(ctx, e, false, func(prompt string) (bool, error) {
		if !strings.Contains(prompt, "Remove off-host snapshot storage?") {
			t.Fatalf("unexpected confirm prompt: %q", prompt)
		}
		return false, nil
	})
	if err == nil || !strings.Contains(err.Error(), "Nothing removed.") {
		t.Fatalf("expected decline error, got %v", err)
	}
	st, err := e.Client.GetHostStorage(ctx)
	if err != nil || !st.Configured {
		t.Fatalf("expected storage still configured after decline, got %+v, %v", st, err)
	}

	// Remove with --yes clears config and has_remote_storage.
	out.buf.Reset()
	if err := HostStorageRmCmd(ctx, e, true, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.buf.String(), "Removed off-host snapshot storage.") {
		t.Fatalf("rm output = %q", out.buf.String())
	}
	st, err = e.Client.GetHostStorage(ctx)
	if err != nil || st.Configured {
		t.Fatalf("expected unconfigured after rm, got %+v, %v", st, err)
	}
	hosts, err = e.Client.ListHosts(ctx)
	if err != nil || len(hosts) != 1 || hosts[0].HasRemoteStorage {
		t.Fatalf("expected has_remote_storage=false after rm, got %+v, %v", hosts, err)
	}
}

func TestHostStorageSetPromptsAndValidation(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, _ := newRoundtripEnv(t, fake)
	out, errOut := &discardWriter{}, &discardWriter{}
	e.Out, e.ErrOut = out, errOut
	ctx := context.Background()

	// Missing --bucket / --region return usage errors before prompting.
	if err := HostStorageSetCmd(ctx, e, HostStorageSetOptions{Region: "us-east-1"}); exitCodeOf(err) != ExitUsage {
		t.Fatalf("missing bucket: got %v (exit %d)", err, exitCodeOf(err))
	}
	if err := HostStorageSetCmd(ctx, e, HostStorageSetOptions{Bucket: "b"}); exitCodeOf(err) != ExitUsage {
		t.Fatalf("missing region: got %v (exit %d)", err, exitCodeOf(err))
	}

	// Interactive prompter fallback when env vars are unset.
	var prompts []string
	if err := HostStorageSetCmd(ctx, e, HostStorageSetOptions{
		Bucket: "my-s3-bucket",
		Region: "us-west-2",
		Getenv: func(string) string { return "" },
		ReadLine: func(prompt string) (string, error) {
			prompts = append(prompts, prompt)
			return "AKIA99998888WXYZ", nil
		},
		ReadSecret: func(prompt string) (string, error) {
			prompts = append(prompts, prompt)
			return "very-secret-key", nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if len(prompts) != 2 || prompts[0] != "Access key ID: " || prompts[1] != "Secret access key: " {
		t.Fatalf("unexpected prompts: %#v", prompts)
	}
	st, err := e.Client.GetHostStorage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Configured || st.Bucket != "my-s3-bucket" || st.Region != "us-west-2" || st.AccessKeyHint != "...WXYZ" {
		t.Fatalf("unexpected stored config: %+v", st)
	}

	// Non-TTY stdin lines work when both ReadLine and ReadSecret are nil.
	if err := HostStorageSetCmd(ctx, e, HostStorageSetOptions{
		Bucket: "piped-bucket",
		Region: "eu-west-1",
		Getenv: func(string) string { return "" },
		Stdin:  strings.NewReader("AKIAPIPED1234\npiped-secret-key\n"),
	}); err != nil {
		t.Fatal(err)
	}
	st, err = e.Client.GetHostStorage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Configured || st.Bucket != "piped-bucket" || st.AccessKeyHint != "...1234" {
		t.Fatalf("unexpected piped config: %+v", st)
	}

	// Removing without --yes and without confirm returns ExitUsage.
	if err := HostStorageRmCmd(ctx, e, false, nil); exitCodeOf(err) != ExitUsage {
		t.Fatalf("rm without confirm: got %v (exit %d)", err, exitCodeOf(err))
	}
}
