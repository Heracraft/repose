package ops

import "testing"

// I-2040: the op-in-progress refusal names the open op with its article.
func TestOpKindWordsTakeTheirArticle(t *testing.T) {
	for kind, want := range map[string]string{KindSnapshot: "a snapshot", KindAgent: "an agent start", KindCreate: "a creation", "": "an operation", KindUpdateSecrets: "a secrets update"} {
		if got := OpKindWords(kind); got != want {
			t.Errorf("OpKindWords(%q) = %q, want %q", kind, got, want)
		}
	}
}
