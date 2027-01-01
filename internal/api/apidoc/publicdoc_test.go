package apidoc

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestPublicAPIDocNamesRealRoutes: every route the public /docs/api page
// names (DECISIONS I-1324) is a documented route of
// docs/interfaces/api.md, so the page cannot promise a route the api
// lacks, and every route a token's scopes open is on the page.
func TestPublicAPIDocNamesRealRoutes(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(file), "..", "..", "..")
	b, err := os.ReadFile(filepath.Join(root, "apps", "web", "src", "content", "docs", "api.md"))
	if err != nil {
		t.Fatal(err)
	}
	documented, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, r := range documented {
		have[r.Method+" "+r.Path] = true
	}
	re := regexp.MustCompile("`(GET|POST|PUT|PATCH|DELETE) (/[^`]*)`")
	named := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(b), -1) {
		key := m[1] + " " + m[2]
		named[key] = true
		if !have[key] {
			t.Errorf("/docs/api names %s, which docs/interfaces/api.md does not document", key)
		}
	}
	// The routes a token opens, by the api's policy, are all on the
	// page: the never-list and the token routes themselves are the only
	// documented user routes allowed to be absent. `POST /hosts`,
	// `PUT /hosts/{id}/update-hold`, and `DELETE /hosts/{id}` (plus
	// `DELETE /hosts/{id}/update-hold`) are on the never-list (I-1366,
	// I-2066): adding a host hands out a join token, holding updates
	// controls hostd, and removing one retires a machine, so all take a
	// login. `GET /public/hostd-channel` (I-2064), `GET /public/base`
	// (I-2676) and `GET /public/passes/{code}`
	// (I-2111) are unauthenticated like `GET /public/seats`, and so are the
	// three Azure setup routes (I-2357): Azure Portal and Cloud Shell call
	// them with the single-use token in the path, and no api token opens
	// them. Workspace
	// proxy/ticket/preview routes (I-2083, I-2087) are dashboard login
	// routes. A browser's push subscription (I-1926) is made by the page
	// in that browser. The Workspace thread index (I-2609) is a dashboard
	// login route as the workspace state is.
	absentOK := regexp.MustCompile(`^(PATCH|DELETE) /me$|^(GET|PUT) /me/workspace-state$|^GET /me/workspace-threads$|^PUT /projects/:id/workspace-threads$|^POST /me/notify-test$|^(POST /me/push-subscriptions|DELETE /me/push-subscriptions/\{id\})$|^POST /certs|^POST /projects/:id/browser/view$|^(GET|POST|PUT|PATCH|DELETE) /projects/:id/workspace/:path\.\.\.$|^POST /projects/:id/workspace/stream-ticket$|^GET /workspace/stream/(events|pty)$|^POST /projects/:id/preview/mint$|^GET /voice/status$|^POST /voice/(warm|transcribe)$|/billing|^GET /usage$|/me/tokens|^POST /projects/:id/fork$|^(POST|PUT|DELETE) /hosts|^GET /browser/stream$|^GET /public/(seats|hostd-channel|base|passes/\{code\})$|^GET /public/azure-template/:token(/ui)?$|^POST /public/azure-setup/:token$|/notify/unsubscribe$|^(GET|POST) /questions/reply$|^(POST /me/slack/install|GET /me/slack/channels)$|^(GET|POST) /slack/|^POST /billing/webhook$|^/internal`)
	for _, r := range documented {
		key := r.Method + " " + r.Path
		if strings.HasPrefix(r.Path, "/internal") || absentOK.MatchString(key) {
			continue
		}
		if !named[key] {
			t.Errorf("docs/interfaces/api.md documents %s, which /docs/api does not list under a scope", key)
		}
	}
}
