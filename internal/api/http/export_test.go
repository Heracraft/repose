package httpapi

import "strings"

// SetHerdrMinBase stands in for the herdrMinBase a release sets, for the
// test's lifetime; the returned func puts the old value back.
func SetHerdrMinBase(v string) (restore func()) {
	old := herdrMin.Load()
	herdrMin.Store(&v)
	return func() { herdrMin.Store(old) }
}

// SetHeadlessMinBase is SetHerdrMinBase for headlessMinBase (I-1941).
func SetHeadlessMinBase(v string) (restore func()) {
	old := headlessMin.Load()
	headlessMin.Store(&v)
	return func() { headlessMin.Store(old) }
}

// TokenPolicyGaps lists the user routes behind `authed` that neither
// tokenRouteScope nor tokenNever names (DECISIONS I-1316).
func (s *Server) TokenPolicyGaps() []string {
	// Registered without authed: a signed link, a cookie ticket, the
	// public count, Polar's webhook, Slack's signed calls (I-1800), and
	// the internal mTLS routes.
	open := map[string]bool{"GET /v1/browser/stream": true,
		"GET /v1/workspace/stream/events": true, "GET /v1/workspace/stream/pty": true,
		"GET /v1/public/seats": true, "GET /v1/public/passes/{code}": true, "GET /v1/public/hostd-channel": true, "GET /v1/public/base": true, "POST /v1/billing/webhook": true,
		"GET /v1/public/azure-template/{token}": true, "GET /v1/public/azure-template/{token}/ui": true, "POST /v1/public/azure-setup/{token}": true,
		"GET /v1/slack/oauth": true, "POST /v1/slack/interactivity": true, "POST /v1/slack/events": true,
		"GET /v1/notify/unsubscribe": true, "POST /v1/notify/unsubscribe": true, "GET /v1/questions/reply": true, "POST /v1/questions/reply": true}
	var gaps []string
	for _, p := range s.routes {
		if open[p] || strings.Contains(p, "/v1/internal/") || !strings.Contains(p, "/v1/") {
			continue
		}
		if _, ok := tokenRouteScope[p]; ok {
			continue
		}
		if _, ok := tokenNever[p]; ok {
			continue
		}
		gaps = append(gaps, p)
	}
	return gaps
}
