package api

import (
	"math"
	"strconv"
	"testing"
)

func TestFakeGitHubReposOverflowPageDoesNotPanic(t *testing.T) {
	f := New(Options{})
	defer f.Close()

	want(t, call(t, f, "POST", "/v1/connectors/github/setup", tok, map[string]any{
		"installation_id": "42",
		"code":            "c1",
	}), 200)

	page := strconv.Itoa(math.MaxInt / 10)
	r := call(t, f, "GET", "/v1/connectors/github/repos?page="+page+"&per_page=50", tok, nil)
	want(t, r, 200)

	var body struct {
		Connected    bool  `json:"connected"`
		Total        int   `json:"total"`
		HasMore      bool  `json:"has_more"`
		Repositories []any `json:"repositories"`
	}
	r.json(t, &body)
	if !body.Connected || body.Total == 0 {
		t.Fatalf("expected connected repos in fake, got %+v", body)
	}
	if len(body.Repositories) != 0 || body.HasMore {
		t.Fatalf("overflow page returned %+v, want empty and has_more=false", body)
	}
}
