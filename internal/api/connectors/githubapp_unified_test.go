package connectors

import (
	"testing"

	"github.com/heracraft/repose/internal/api/connectors/github"
)

func TestReposByTargetOrdersPrimaryFirst(t *testing.T) {
	repos := []github.Repo{
		{ID: 1, Name: "Heracraft/repose-internal", Push: true, Target: "Heracraft"},
		{ID: 2, Name: "Heracraft/repose", Push: true, Target: "Heracraft"},
		{ID: 3, Name: "teKsafari/izma", Push: true, Target: "teKsafari"},
	}

	groups := reposByTarget(repos, "repo:edit:teksafari/izma,repo:read:heracraft/repose-internal", "", "teKsafari", "Heracraft")
	if len(groups) != 2 {
		t.Fatalf("expected 2 target groups, got %+v", groups)
	}
	if groups[0].Target != "teKsafari" || len(groups[0].IDs) != 1 || groups[0].IDs[0] != 3 {
		t.Fatalf("first group should be primary teKsafari, got %+v", groups[0])
	}
	if groups[1].Target != "Heracraft" || len(groups[1].IDs) != 1 || groups[1].IDs[0] != 1 {
		t.Fatalf("second group should be Heracraft, got %+v", groups[1])
	}

	// Legacy cached repos without Target fall back to owner from owner/repo.
	legacy := []github.Repo{
		{ID: 10, Name: "AcmeOrg/api", Push: true},
		{ID: 11, Name: "BobUser/notes", Push: false},
	}
	lg := reposByTarget(legacy, "repo:edit:acmeorg/api,repo:read:bobuser/notes", "", "BobUser", "")
	if len(lg) != 2 || lg[0].Target != "BobUser" || lg[1].Target != "AcmeOrg" {
		t.Fatalf("legacy target grouping failed: %+v", lg)
	}
}
