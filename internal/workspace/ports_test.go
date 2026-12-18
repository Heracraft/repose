package workspace

import "testing"

func TestSelectBestPortCandidatesPrefersHTTPAndIPv4(t *testing.T) {
	t.Parallel()

	t.Run("prefers HTTP listener over non-HTTP on same port", func(t *testing.T) {
		nonHTTPv4 := &portCandidate{
			port:  ListeningPort{Port: 3000, Host: "127.0.0.1", PID: 100, Process: "proxy", HTTPOK: false},
			hasV4: true,
		}
		httpv6 := &portCandidate{
			port:  ListeningPort{Port: 3000, Host: "::1", PID: 200, Process: "vite", HTTPOK: true},
			hasV6: true,
		}
		got := selectBestPortCandidates([]*portCandidate{nonHTTPv4, httpv6})
		if len(got) != 1 || got[0].port.PID != 200 || !got[0].port.HTTPOK {
			t.Fatalf("got %+v, want HTTP winner pid=200", got)
		}
	})

	t.Run("prefers IPv4 listener when both answer HTTP", func(t *testing.T) {
		httpv6 := &portCandidate{
			port:  ListeningPort{Port: 5173, Host: "::1", PID: 101, Process: "v6srv", HTTPOK: true},
			hasV6: true,
		}
		httpv4 := &portCandidate{
			port:  ListeningPort{Port: 5173, Host: "127.0.0.1", PID: 202, Process: "v4srv", HTTPOK: true},
			hasV4: true,
		}
		got := selectBestPortCandidates([]*portCandidate{httpv6, httpv4})
		if len(got) != 1 || got[0].port.PID != 202 || got[0].port.Host != "127.0.0.1" {
			t.Fatalf("got %+v, want IPv4 winner pid=202", got)
		}
	})

	t.Run("prefers owned PID over unowned on same family", func(t *testing.T) {
		unowned := &portCandidate{
			port:  ListeningPort{Port: 8080, Host: "127.0.0.1", PID: 0, HTTPOK: true},
			hasV4: true,
		}
		owned := &portCandidate{
			port:  ListeningPort{Port: 8080, Host: "127.0.0.1", PID: 303, Process: "api", HTTPOK: true},
			hasV4: true,
		}
		got := selectBestPortCandidates([]*portCandidate{unowned, owned})
		if len(got) != 1 || got[0].port.PID != 303 {
			t.Fatalf("got %+v, want owned winner pid=303", got)
		}
	})
}
