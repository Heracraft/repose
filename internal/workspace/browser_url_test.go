package workspace

import "testing"

func TestNormalizeBrowserTabURL(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "about:blank", false},
		{"   ", "about:blank", false},
		{"http://localhost:3000", "http://localhost:3000", false},
		{"https://127.0.0.1:8443/app", "https://127.0.0.1:8443/app", false},
		{"http://[::1]:5173/test?x=1", "http://[::1]:5173/test?x=1", false},
		{"localhost:3000", "http://localhost:3000", false},
		{"localhost:3000/dashboard?tab=1", "http://localhost:3000/dashboard?tab=1", false},
		{"localhost:3000/cb?next=https://example.com/done", "http://localhost:3000/cb?next=https://example.com/done", false},
		{"localhost", "http://localhost", false},
		{"127.0.0.1:8080", "http://127.0.0.1:8080", false},
		{"127.0.0.1:8080/health", "http://127.0.0.1:8080/health", false},
		{"[::1]:5173", "http://[::1]:5173", false},
		{"localhost:3000@evil.com", "", true},
		{"localhost@evil.com/path", "", true},
		{"127.0.0.1:8080@evil.com", "", true},
		{"[::1]:5173@evil.com", "", true},
		{"javascript:alert(1)", "", true},
		{"file:///etc/passwd", "", true},
		{"data:text/html,hi", "", true},
		{"chrome://settings", "", true},
		{"http://", "", true},
	}
	for _, tc := range cases {
		got, err := normalizeBrowserTabURL(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("normalizeBrowserTabURL(%q) = %q, want error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("normalizeBrowserTabURL(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
}
