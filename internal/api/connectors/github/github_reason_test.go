package github

import "testing"

func TestReasonKeepsGitHubsWordsAndNoValues(t *testing.T) {
	got := reason([]byte(`{"message":"Validation Failed","errors":[{"resource":"Token","field":"repository_ids","code":"invalid","value":"secret-ish"}]}`))
	if got != "Validation Failed [Token repository_ids invalid]" {
		t.Fatalf("reason = %q", got)
	}
	if reason([]byte("<html>")) != "" {
		t.Fatal("a body that is not JSON gave a reason")
	}
}
