package workspace

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	// maxRedactScanBytes bounds pre-truncation secret scanning on tool outputs
	// and inline `!` shell streams (16 KiB kept output plus 48 KiB lookahead so
	// a PEM block or wrapped OAuth token straddling maxToolOutputLen is closed
	// and scrubbed before UTF-8 truncation).
	maxRedactScanBytes = 64 << 10

	// minSecretNeedleBytes is the shortest named secret value from SecretsDir
	// matched whole or base64-encoded in tool outputs.
	minSecretNeedleBytes = 8

	// minSecretLineNeedleBytes is the shortest individual non-armour line of a
	// multi-line named secret matched on its own.
	minSecretLineNeedleBytes = 12

	// maxSecretFileBytes bounds a single secret file read from SecretsDir,
	// matching internal/guestd/secrets.MaxValueBytes.
	maxSecretFileBytes = 64 << 10

	// maxSecretFiles bounds how many secret files SecretsDir loads per refresh.
	maxSecretFiles = 256

	// secretRefreshMinInterval bounds how often SecretsDir is re-stat'd during
	// bursty step ingestion. Measured ReadDir+Info on 16 tmpfs entries is <0.05ms.
	secretRefreshMinInterval = 250 * time.Millisecond

	// maxStreamHoldBytes bounds bytes held back per active streaming step in
	// stepStreamGate while awaiting a closing PEM footer or wrapped URL line.
	maxStreamHoldBytes = 16 << 10

	// DefaultGuestSecretsDir is guestd's tmpfs directory of named tenant secrets
	// on a repose machine (0400 dev, internal/guestd/sysdep/paths.go).
	DefaultGuestSecretsDir = "/run/repose/secrets"
)

var (
	oauthKVSecretRe = regexp.MustCompile(`(?i)\b(access_token|refresh_token|id_token|client_secret|authorization_code|device_code|oauth_token|oauth_verifier|oauth_token_secret)\b(["']?\s*[:=]\s*)(["']?)([^\s"',;}\]]+)`)
	bearerHeaderRe  = regexp.MustCompile(`(?i)\b(Authorization\s*:\s*Bearer\s+)([A-Za-z0-9._~+/=-]{20,})`)
	jwtValueRe      = regexp.MustCompile(`^eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}$`)
	standaloneJWTRe = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)
	providerTokRe   = regexp.MustCompile(`(?:4/0A|4%2[fF]0A|1//0|1%2[fF]%2[fF]0|ya29\.|gh[our]_)[A-Za-z0-9._%-]{20,}`)
	apiKeyTokRe     = regexp.MustCompile(`\b(?:(?:sk_live_|sk_test_|rk_live_|rk_test_|whsec_|polar_oat_|repose_tok_|ghp_|ghs_|github_pat_)[A-Za-z0-9_-]{12,}|(?:polar_|rpt_)[A-Za-z0-9_-]{12,}|(?:sk-ant-|sk-or-v1-|sk-proj-)[A-Za-z0-9_-]{12,}|sk-[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|(?:AKIA|ASIA)[0-9A-Z]{16}\b|AIza[0-9A-Za-z_-]{35}\b)`)
	claudePasteRe   = regexp.MustCompile(`([A-Za-z0-9_-]{28,})#([A-Za-z0-9_-]{12,})`)
	ageSecretRe     = regexp.MustCompile(`(?i)\b(AGE-SECRET-KEY-1)([A-Z0-9]{12,})`)
	encodedOAuthRe  = regexp.MustCompile(`(?i)(%(?:3[fF]|26|23)(?:code|authorization_code|auth_code|access_token|refresh_token|id_token|client_secret|device_code|oauth_token|oauth_verifier)%3[dD])([A-Za-z0-9._~%-]{16,})`)
)

// secretPrefixSet holds active SecretsDir needles so stepStreamGate holds back
// tail bytes only while they form a proper prefix of a registered needle.
type secretPrefixSet struct {
	maxLen  int
	needles []string
}

func buildSecretPrefixSet(needles []string) *secretPrefixSet {
	if len(needles) == 0 {
		return nil
	}
	ps := &secretPrefixSet{needles: needles}
	for _, n := range needles {
		if len(n) > ps.maxLen {
			ps.maxLen = len(n)
		}
	}
	if ps.maxLen > maxStreamHoldBytes {
		ps.maxLen = maxStreamHoldBytes
	}
	return ps
}

// WorkspaceRedactor scrubs private keys, wrapped OAuth callback tokens, and
// optional SecretsDir named-secret needles from Workspace tool outputs, stream
// deltas, thread persistence, search, and cross-agent PriorContext summaries.
type WorkspaceRedactor struct {
	secretsDir    string
	lastCheckNano atomic.Int64
	replacer      atomic.Pointer[strings.Replacer]
	prefixes      atomic.Pointer[secretPrefixSet]
	gen atomic.Uint64 // counts the sets of secrets this redactor has known

	mu          sync.Mutex
	fingerprint string
}

// NewWorkspaceRedactor returns a WorkspaceRedactor optionally backed by
// secretsDir (for example /run/repose/secrets in hosted mode).
func NewWorkspaceRedactor(secretsDir string) *WorkspaceRedactor {
	r := &WorkspaceRedactor{
		secretsDir: strings.TrimSpace(secretsDir),
	}
	if r.secretsDir != "" {
		r.refreshSecretsIfDue(true)
	}
	return r
}

// Redact scrubs named secret needles (when configured) and structural private
// key / OAuth patterns from s. Safe to call on a nil receiver.
func (r *WorkspaceRedactor) Redact(s string) string {
	if s == "" {
		return ""
	}
	if strings.IndexByte(s, '\x1b') >= 0 {
		clean := stripANSIForRedaction(s)
		if scrubbed := r.redactPlain(clean); scrubbed != clean {
			return scrubbed
		}
		return s
	}
	return r.redactPlain(s)
}

func (r *WorkspaceRedactor) redactPlain(s string) string {
	if s == "" {
		return ""
	}
	if r != nil && r.secretsDir != "" {
		r.refreshSecretsIfDue(false)
		if rep := r.replacer.Load(); rep != nil {
			s = rep.Replace(s)
		}
	}
	return redactSecretsPlain(s)
}

// CaptureText scans a bounded lookahead window of raw, scrubs secrets before
// closing tags or wrapped token tails can be sliced off, and truncates to maxBytes.
func (r *WorkspaceRedactor) CaptureText(raw string, maxBytes int) string {
	if maxBytes <= 0 || raw == "" {
		return ""
	}
	scanCap := maxRedactScanBytes
	if maxBytes+48<<10 > scanCap {
		scanCap = maxBytes + 48<<10
	}
	window := sliceUTF8Prefix(raw, scanCap)
	wasClipped := len(window) < len(raw)
	scrubbed := r.Redact(window)
	if wasClipped && len(scrubbed) <= maxBytes {
		// Preserve truncation notice if a huge unclosed block beyond maxBytes was clipped at scanCap.
		return scrubbed
	}
	return truncateUTF8(scrubbed, maxBytes)
}

// ScrubStep scrubs all text-bearing fields on st and its Substeps.
func (r *WorkspaceRedactor) ScrubStep(st ToolStep) ToolStep {
	st.Label = r.Redact(st.Label)
	st.Summary = r.Redact(st.Summary)
	st.Command = r.Redact(st.Command)
	st.Detail = r.Redact(st.Detail)
	st.OldString = r.Redact(st.OldString)
	st.NewString = r.Redact(st.NewString)
	st.Output = r.Redact(st.Output)
	st.ErrorMsg = r.Redact(st.ErrorMsg)
	if st.Compaction != nil {
		cp := *st.Compaction
		cp.Summary = r.Redact(cp.Summary)
		cp.Error = r.Redact(cp.Error)
		st.Compaction = &cp
	}
	if len(st.Substeps) > 0 {
		subs := make([]ToolStep, len(st.Substeps))
		for i, sub := range st.Substeps {
			subs[i] = r.ScrubStep(sub)
		}
		st.Substeps = subs
	}
	return st
}

// ScrubTurn scrubs every step on t, and when scrubProse is true (settled turns
// and persisted snapshots), scrubs AssistantMD and text TurnBlocks too.
func (r *WorkspaceRedactor) ScrubTurn(t Turn, scrubProse bool) Turn {
	if len(t.Steps) > 0 {
		steps := make([]ToolStep, len(t.Steps))
		for i, st := range t.Steps {
			steps[i] = r.ScrubStep(st)
		}
		t.Steps = steps
	}
	if scrubProse {
		t.AssistantMD = r.Redact(t.AssistantMD)
		if len(t.Blocks) > 0 {
			blks := make([]TurnBlock, len(t.Blocks))
			copy(blks, t.Blocks)
			for i := range blks {
				if blks[i].Kind == "text" && blks[i].Text != "" {
					blks[i].Text = r.Redact(blks[i].Text)
				}
			}
			t.Blocks = blks
		}
	}
	return t
}

// generation changes when the named secrets do, so a scrubbed copy made under
// another generation is not used again.
func (r *WorkspaceRedactor) generation() uint64 {
	if r == nil || r.secretsDir == "" {
		return 0
	}
	r.refreshSecretsIfDue(false)
	return r.gen.Load()
}

// SecretRevision changes whenever the machine's named secrets do. Text kept in
// memory and scrubbed at an older revision has to be scrubbed again.
func (r *WorkspaceRedactor) SecretRevision() uint64 {
	return r.generation()
}

func (r *WorkspaceRedactor) refreshSecretsIfDue(force bool) {
	if r == nil || r.secretsDir == "" {
		return
	}
	now := time.Now().UnixNano()
	if !force {
		last := r.lastCheckNano.Load()
		if last > 0 && now-last < int64(secretRefreshMinInterval) {
			return
		}
		if !r.lastCheckNano.CompareAndSwap(last, now) {
			return
		}
	} else {
		r.lastCheckNano.Store(now)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	entries, err := os.ReadDir(r.secretsDir)
	if err != nil {
		if r.fingerprint != "" {
			r.fingerprint = ""
			r.replacer.Store(nil)
			r.prefixes.Store(nil)
			r.gen.Add(1)
		}
		return
	}

	var fp strings.Builder
	type secretEntry struct {
		name string
		size int64
	}
	valid := make([]secretEntry, 0, min(len(entries), maxSecretFiles))
	for _, ent := range entries {
		name := ent.Name()
		if strings.HasPrefix(name, ".") || !ent.Type().IsRegular() {
			continue
		}
		info, ierr := ent.Info()
		if ierr != nil || !info.Mode().IsRegular() || info.Size() < minSecretNeedleBytes {
			continue
		}
		fmt.Fprintf(&fp, "%s:%d:%d;", name, info.Size(), info.ModTime().UnixNano())
		valid = append(valid, secretEntry{name: name, size: info.Size()})
		if len(valid) >= maxSecretFiles {
			break
		}
	}
	nextFP := fp.String()
	if nextFP == r.fingerprint {
		return
	}

	var values []string
	for _, se := range valid {
		p := filepath.Join(r.secretsDir, se.name)
		raw, rerr := readRegularBounded(p, maxSecretFileBytes)
		if rerr != nil || len(raw) < minSecretNeedleBytes {
			continue
		}
		values = append(values, string(raw))
	}
	needles := buildSecretNeedles(values)
	r.fingerprint = nextFP
	defer r.gen.Add(1) // after the new set is in place
	if len(needles) == 0 {
		r.replacer.Store(nil)
		r.prefixes.Store(nil)
		return
	}
	pairs := make([]string, 0, len(needles)*2)
	for _, n := range needles {
		pairs = append(pairs, n, "[REDACTED]")
	}
	r.replacer.Store(strings.NewReplacer(pairs...))
	r.prefixes.Store(buildSecretPrefixSet(needles))
}

func readRegularBounded(path string, maxBytes int64) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var buf bytes.Buffer
	_, err = buf.ReadFrom(&limitedReader{r: f, n: maxBytes})
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type limitedReader struct {
	r *os.File
	n int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, os.ErrClosed // stop without error via io.EOF semantics below
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	if l.n <= 0 && err == nil {
		var dummy [1]byte
		if extra, _ := l.r.Read(dummy[:]); extra == 0 {
			return n, nil
		}
		return n, bytes.ErrTooLarge
	}
	return n, err
}

// buildSecretNeedles expands named secret values into whole, trimmed, base64
// (standard, URL-safe, raw), and per-line needles sorted longest-first.
func buildSecretNeedles(values []string) []string {
	seen := make(map[string]bool, len(values)*4)
	var out []string
	add := func(v string, minLen int) {
		if len(v) >= minLen && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, raw := range values {
		v := strings.TrimRight(raw, "\r\n")
		if len(v) < minSecretNeedleBytes {
			continue
		}
		add(v, minSecretNeedleBytes)
		b := []byte(v)
		add(base64.StdEncoding.EncodeToString(b), minSecretNeedleBytes)
		add(base64.URLEncoding.EncodeToString(b), minSecretNeedleBytes)
		add(base64.RawStdEncoding.EncodeToString(b), minSecretNeedleBytes)
		add(base64.RawURLEncoding.EncodeToString(b), minSecretNeedleBytes)
		if strings.ContainsAny(v, "\r\n") {
			for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "-----") {
					continue
				}
				add(trimmed, minSecretLineNeedleBytes)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return len(out[i]) > len(out[j])
	})
	return out
}

// captureToolOutput scrubs pattern-matched private keys and OAuth tokens on a
// 64 KiB pre-truncation window and truncates to maxBytes.
func captureToolOutput(raw string, maxBytes int) string {
	var nilRedactor *WorkspaceRedactor
	return nilRedactor.CaptureText(raw, maxBytes)
}

func sliceUTF8Prefix(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// RedactSecrets scrubs multi-line, JSON-escaped, and base64-encoded private key
// PEM blocks, non-PEM private keys (Age, PuTTY), and wrapped or single-line
// OAuth callback URLs, form bodies, and tokens. Public keys and certificates
// are preserved intact.
//
// Clean inputs take a zero-allocation ASCII fast path and return s unchanged.
func RedactSecrets(s string) string {
	if s == "" {
		return ""
	}
	if strings.IndexByte(s, '\x1b') >= 0 {
		clean := stripANSIForRedaction(s)
		if scrubbed := redactSecretsPlain(clean); scrubbed != clean {
			return scrubbed
		}
		return s
	}
	return redactSecretsPlain(s)
}

func redactSecretsPlain(s string) string {
	if s == "" {
		return ""
	}
	hasPEM := strings.Contains(s, "-----")
	hasB64PEM := strings.Contains(s, "LS0tLS1CRUdJ")
	hasNonPEMKey := hasB64PEM || containsFoldASCII(s, "age-secret-key-1") || containsFoldASCII(s, "putty-user-key-file-")
	hasAnyURL := mayContainCandidateURL(s)
	hasProv := containsProviderTokenMarker(s)
	hasKV := mayContainOAuthKVKey(s)
	hasBearer := strings.IndexByte(s, ':') >= 0 && containsFoldASCII(s, "bearer")
	hasHash := mayContainClaudePasteHash(s)
	hasOAuth := hasAnyURL || hasProv || hasKV || hasBearer || hasHash
	if !hasPEM && !hasNonPEMKey && !hasOAuth {
		return s
	}
	out := s
	if hasPEM {
		out = scrubPEMPrivateBlocks(out)
	}
	if hasNonPEMKey {
		out = scrubNonPEMPrivateKeys(out)
	}
	if hasOAuth {
		out = scrubWrappedOAuthHints(out, hasAnyURL, hasProv, hasKV, hasBearer, hasHash)
	}
	return out
}

// stripANSIForRedaction removes ANSI CSI formatting sequences (such as grep
// --color=always highlights splitting "PRIVATE KEY" or "code=") and unwraps
// OSC 8 terminal hyperlinks so embedded URLs and secrets cannot hide inside escapes.
func stripANSIForRedaction(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '\x1b' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+1 >= len(s) {
			i++
			continue
		}
		switch s[i+1] {
		case '[': // CSI: ESC [ params final(@..~)
			j := i + 2
			for j < len(s) && s[j] >= 0x20 && s[j] <= 0x3f {
				j++
			}
			if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7e {
				j++
			}
			i = j
		case ']': // OSC: ESC ] ... (BEL or ESC \)
			j := i + 2
			if strings.HasPrefix(s[j:], "8;") {
				// OSC 8 hyperlink: ESC ] 8 ; params ; URI (BEL | ESC \)
				semi := strings.IndexByte(s[j+2:], ';')
				if semi >= 0 {
					b.WriteByte(' ')
					i = j + 2 + semi + 1
					continue
				}
			}
			for j < len(s) {
				if s[j] == '\x07' {
					j++
					break
				}
				if s[j] == '\x1b' && j+1 < len(s) && s[j+1] == '\\' {
					j += 2
					break
				}
				j++
			}
			b.WriteByte(' ')
			i = j
		case '\\':
			b.WriteByte(' ')
			i += 2
		default:
			i += 2
		}
	}
	return b.String()
}

func mayContainClaudePasteHash(s string) bool {
	for pos := 28; pos < len(s); {
		rel := strings.IndexByte(s[pos:], '#')
		if rel < 0 {
			return false
		}
		idx := pos + rel
		if hasBase64URLRunBefore(s, idx, 28) {
			return true
		}
		pos = idx + 1
	}
	return false
}

func mayContainCandidateURL(line string) bool {
	if strings.Contains(line, "://") {
		return true
	}
	if strings.IndexByte(line, '=') >= 0 && strings.IndexByte(line, '&') >= 0 {
		return true
	}
	if strings.IndexByte(line, '/') >= 0 {
		if strings.IndexByte(line, ':') >= 0 &&
			(containsFoldASCII(line, "localhost:") ||
				strings.Contains(line, "127.0.0.1:") ||
				strings.Contains(line, "[::1]:")) {
			return true
		}
		if containsFoldASCII(line, "callback") ||
			containsFoldASCII(line, "authorize") ||
			containsFoldASCII(line, "token") {
			return true
		}
	}
	return false
}

func mayContainOAuthKVKey(s string) bool {
	return (strings.IndexByte(s, ':') >= 0 || strings.IndexByte(s, '=') >= 0) &&
		(containsFoldASCII(s, "token") || containsFoldASCII(s, "secret") ||
			containsFoldASCII(s, "authorization_code") || containsFoldASCII(s, "device_code") ||
			containsFoldASCII(s, "oauth_verifier"))
}

func hasBase64URLRunBefore(s string, pos, minRun int) bool {
	if pos < minRun {
		return false
	}
	n := 0
	for i := pos - 1; i >= 0; i-- {
		c := s[i]
		if c == '\r' || c == '\n' {
			if i > 0 && s[i-1] == '\\' {
				i--
			}
			continue
		}
		if c == ' ' {
			// Allow up to 4 spaces of continuation indentation right after a newline.
			j := i
			for j >= 0 && i-j < 4 && s[j] == ' ' {
				j--
			}
			if j >= 0 && (s[j] == '\n' || s[j] == '\r') {
				i = j + 1
				continue
			}
			break
		}
		if isBase64URLByte(c) {
			n++
			if n >= minRun {
				return true
			}
			continue
		}
		break
	}
	return false
}

func containsFoldASCII(s, needleLower string) bool {
	return indexFoldASCII(s, needleLower) >= 0
}

func indexFoldASCII(s, needleLower string) int {
	n := len(needleLower)
	if n == 0 {
		return 0
	}
	if len(s) < n {
		return -1
	}
	// If needleLower contains any non-letter byte (such as '-', '_', ':', '%', '1'),
	// jump directly to candidate offsets with SIMD strings.IndexByte.
	anchorOff := -1
	for j := 0; j < n; j++ {
		if c := needleLower[j]; c < 'a' || c > 'z' {
			anchorOff = j
			break
		}
	}
	if anchorOff >= 0 {
		anchor := needleLower[anchorOff]
		end := len(s) - n + anchorOff + 1
		for i := 0; i <= len(s)-n; {
			rel := strings.IndexByte(s[i+anchorOff:end], anchor)
			if rel < 0 {
				return -1
			}
			cand := i + rel
			match := true
			for j := 0; j < n; j++ {
				want := needleLower[j]
				sc := s[cand+j]
				if want >= 'a' && want <= 'z' {
					if sc|0x20 != want {
						match = false
						break
					}
				} else if sc != want {
					match = false
					break
				}
			}
			if match {
				return cand
			}
			i = cand + 1
		}
		return -1
	}
	// All bytes of needleLower are ASCII lowercase letters ('a'..'z').
	first := needleLower[0]
	limit := len(s) - n
	for i := 0; i <= limit; i++ {
		if s[i]|0x20 != first {
			continue
		}
		match := true
		for j := 1; j < n; j++ {
			if s[i+j]|0x20 != needleLower[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

// ---------- Pass A: Multi-line & Escaped PEM Private Key Blocks ----------

// isPrivatePEMLabel reports whether a PEM header label names private or secret
// key material while explicitly excluding public keys, certificates, CSRs,
// signatures, and DH/EC parameters.
func isPEMLabelByte(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == ' ' || c == '-' || c == '_' || c == '.'
}

func isPrivatePEMLabel(raw string) bool {
	label := collapseUpperLabel(raw)
	if label == "" || len(label) > 64 {
		return false
	}
	for i := 0; i < len(label); i++ {
		if !isPEMLabelByte(label[i]) {
			return false
		}
	}
	for _, allow := range []string{
		"PUBLIC",
		"CERTIFICATE",
		"TRUSTED",
		"REQUEST",
		"CSR",
		"SIGNATURE",
		"PARAMETERS",
		"CRL",
		"PKCS7",
		"CMS",
	} {
		if strings.Contains(label, allow) {
			return false
		}
	}
	return strings.Contains(label, "PRIVATE") ||
		strings.Contains(label, "SECRET") ||
		label == "KEY" ||
		strings.HasSuffix(label, " KEY")
}

func isPlausiblePEMLabel(raw string) bool {
	label := collapseUpperLabel(raw)
	if label == "" || len(label) > 64 {
		return false
	}
	for i := 0; i < len(label); i++ {
		if !isPEMLabelByte(label[i]) {
			return false
		}
	}
	return true
}

func collapseUpperLabel(s string) string {
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) == 0 {
		return ""
	}
	return strings.ToUpper(strings.Join(fields, " "))
}

func parsePEMHeaderAt(s string, idx int, keywordLower string) (label string, headerEnd int, ok bool) {
	prefixLen := 5 + len(keywordLower) // "-----" + "begin " or "end "
	if idx < 0 || idx+prefixLen >= len(s) || s[idx:idx+5] != "-----" {
		return "", 0, false
	}
	for j := 0; j < len(keywordLower); j++ {
		c := s[idx+5+j]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != keywordLower[j] {
			return "", 0, false
		}
	}
	restStart := idx + prefixLen
	maxScan := min(len(s), restStart+72)
	closeIdx := -1
	for i := restStart; i+5 <= maxScan; i++ {
		c := s[i]
		if c == '\r' || c == '\n' || c == '"' || c == '\'' || c == '\\' {
			return "", 0, false
		}
		if s[i:i+5] == "-----" {
			closeIdx = i
			break
		}
	}
	if closeIdx < 0 {
		return "", 0, false
	}
	lbl := s[restStart:closeIdx]
	if !isPlausiblePEMLabel(lbl) {
		return "", 0, false
	}
	return lbl, closeIdx + 5, true
}

func detectEscapedNewline(s string) string {
	switch {
	case strings.HasPrefix(s, `\\r\\n`):
		return `\\r\\n`
	case strings.HasPrefix(s, `\\n`):
		return `\\n`
	case strings.HasPrefix(s, `\r\n`):
		return `\r\n`
	case strings.HasPrefix(s, `\n`):
		return `\n`
	default:
		return ""
	}
}

func isAlreadyRedactedAfterPEMHeader(after string) (skipLen int, ok bool) {
	if esc := detectEscapedNewline(after); esc != "" {
		rem := after[len(esc):]
		if strings.HasPrefix(rem, "[REDACTED (truncated)]") {
			return len(esc) + len("[REDACTED (truncated)]"), true
		}
		if strings.HasPrefix(rem, "[REDACTED]"+esc) {
			endRel := len(esc) + len("[REDACTED]") + len(esc)
			if _, endHdrEnd, hdrOK := parsePEMHeaderAt(after, endRel, "end "); hdrOK {
				return endHdrEnd, true
			}
		}
		return 0, false
	}
	nl := 0
	if strings.HasPrefix(after, "\r\n") {
		nl = 2
	} else if strings.HasPrefix(after, "\n") {
		nl = 1
	}
	if nl == 0 {
		return 0, false
	}
	rem := after[nl:]
	if strings.HasPrefix(rem, "[REDACTED (truncated)]") {
		return nl + len("[REDACTED (truncated)]"), true
	}
	if strings.HasPrefix(rem, "[REDACTED]\r\n") {
		endRel := nl + len("[REDACTED]\r\n")
		if _, endHdrEnd, hdrOK := parsePEMHeaderAt(after, endRel, "end "); hdrOK {
			return endHdrEnd, true
		}
	} else if strings.HasPrefix(rem, "[REDACTED]\n") {
		endRel := nl + len("[REDACTED]\n")
		if _, endHdrEnd, hdrOK := parsePEMHeaderAt(after, endRel, "end "); hdrOK {
			return endHdrEnd, true
		}
	}
	return 0, false
}

func scrubPEMPrivateBlocks(s string) string {
	if !strings.Contains(s, "-----") {
		return s
	}
	var b strings.Builder
	copied := 0
	pos := 0
	changed := false

	for pos < len(s) {
		rel := indexFoldASCII(s[pos:], "-----begin ")
		if rel < 0 {
			break
		}
		beginIdx := pos + rel
		beginLabel, headerEnd, ok := parsePEMHeaderAt(s, beginIdx, "begin ")
		if !ok || !isPrivatePEMLabel(beginLabel) {
			pos = beginIdx + 5
			continue
		}
		if skipLen, already := isAlreadyRedactedAfterPEMHeader(s[headerEnd:]); already {
			pos = headerEnd + skipLen
			continue
		}

		if !changed {
			changed = true
			b.Grow(len(s))
		}
		b.WriteString(s[copied:beginIdx])
		beginHeader := s[beginIdx:headerEnd]
		normBegin := collapseUpperLabel(beginLabel)

		// Single-line JSON or shell string with escaped \n or \\n.
		if esc := detectEscapedNewline(s[headerEnd:]); esc != "" {
			lineBound := findEscapedStringBound(s, headerEnd)
			endStart, endHeaderEnd := findMatchingPEMEnd(s, headerEnd, lineBound, normBegin)
			if endStart >= 0 {
				b.WriteString(beginHeader)
				b.WriteString(esc)
				b.WriteString("[REDACTED]")
				b.WriteString(esc)
				b.WriteString(s[endStart:endHeaderEnd])
				pos = endHeaderEnd
				copied = pos
				continue
			}
			b.WriteString(beginHeader)
			b.WriteString(esc)
			b.WriteString("[REDACTED (truncated)]")
			pos = lineBound
			copied = pos
			continue
		}

		// Multi-line PEM block: stop before a subsequent unnested -----BEGIN if
		// this block was truncated before its -----END.
		searchBound := findNextPEMBegin(s, headerEnd)
		endStart, endHeaderEnd := findMatchingPEMEnd(s, headerEnd, searchBound, normBegin)
		if endStart >= 0 {
			b.WriteString(beginHeader)
			b.WriteString("\n[REDACTED]\n")
			b.WriteString(s[endStart:endHeaderEnd])
			pos = endHeaderEnd
			copied = pos
			continue
		}

		// Fail closed when -----END is missing (truncated output, head, SIGINT).
		b.WriteString(beginHeader)
		b.WriteString("\n[REDACTED (truncated)]")
		if searchBound < len(s) {
			b.WriteByte('\n')
		}
		pos = searchBound
		copied = pos
	}

	if !changed {
		return s
	}
	b.WriteString(s[copied:])
	return b.String()
}

func findEscapedStringBound(s string, from int) int {
	for i := from; i < len(s); i++ {
		switch s[i] {
		case '\r', '\n':
			return i
		case '\\':
			if i+1 < len(s) && s[i+1] != '\r' && s[i+1] != '\n' {
				i++ // skip inline escaped char (such as \" or \\), never a real newline
			}
		case '"', '\'':
			return i
		}
	}
	return len(s)
}

func findNextPEMBegin(s string, from int) int {
	pos := from
	for pos < len(s) {
		rel := indexFoldASCII(s[pos:], "-----begin ")
		if rel < 0 {
			return len(s)
		}
		cand := pos + rel
		if _, _, ok := parsePEMHeaderAt(s, cand, "begin "); ok {
			return cand
		}
		pos = cand + 5
	}
	return len(s)
}

func findMatchingPEMEnd(s string, from, bound int, normBeginLabel string) (endStart, endHeaderEnd int) {
	pos := from
	for pos < bound {
		rel := indexFoldASCII(s[pos:bound], "-----end ")
		if rel < 0 {
			return -1, -1
		}
		cand := pos + rel
		endLabel, hdrEnd, ok := parsePEMHeaderAt(s[:bound], cand, "end ")
		if ok {
			normEnd := collapseUpperLabel(endLabel)
			if normEnd == normBeginLabel || isPrivatePEMLabel(endLabel) {
				return cand, hdrEnd
			}
		}
		pos = cand + 5
	}
	return -1, -1
}

// ---------- Pass B: Non-PEM Private Keys (PuTTY & Age) ----------

func scrubNonPEMPrivateKeys(s string) string {
	out := s
	if containsFoldASCII(out, "putty-user-key-file-") {
		out = scrubPuTTYBlocks(out)
	}
	if containsFoldASCII(out, "age-secret-key-1") {
		out = scrubAgeKeys(out)
	}
	if strings.Contains(out, "LS0tLS1CRUdJ") {
		out = scrubBase64PEMPrivateKeys(out)
	}
	return out
}

// scrubBase64PEMPrivateKeys detects base64-encoded PEM private keys (such as
// Kubernetes TLS Secret data or kubeconfig client-key-data starting with
// "LS0tLS1CRUdJ", which is base64("-----BEGI")), decoding only the header to
// verify isPrivatePEMLabel so base64 certificates and public keys stay intact.
func scrubBase64PEMPrivateKeys(s string) string {
	const pfx = "LS0tLS1CRUdJ"
	var b strings.Builder
	copied := 0
	pos := 0
	changed := false

	for pos < len(s) {
		rel := strings.Index(s[pos:], pfx)
		if rel < 0 {
			break
		}
		start := pos + rel
		if start > 0 && isKVTokenByte(s[start-1]) && s[start-1] != '=' {
			pos = start + len(pfx)
			continue
		}
		blobEnd, headB64 := scanBase64Blob(s, start)
		if len(headB64) < 24 || !isBase64PrivatePEMHeader(headB64) {
			pos = start + len(pfx)
			continue
		}
		if !changed {
			changed = true
			b.Grow(len(s))
		}
		b.WriteString(s[copied:start])
		b.WriteString("[REDACTED BASE64 PRIVATE KEY]")
		pos = blobEnd
		copied = pos
	}
	if !changed {
		return s
	}
	b.WriteString(s[copied:])
	return b.String()
}

func scanBase64Blob(s string, start int) (end int, head string) {
	var headBuf strings.Builder
	headBuf.Grow(128)
	i := start
	for i < len(s) {
		for i < len(s) && isBase64BlobByte(s[i]) {
			if headBuf.Len() < 128 {
				c := s[i]
				switch c {
				case '-':
					c = '+'
				case '_':
					c = '/'
				}
				headBuf.WriteByte(c)
			}
			i++
		}
		// Check if base64 blob wraps across newline (such as base64 -w 76 or YAML block scalar).
		nlLen := 0
		if strings.HasPrefix(s[i:], "\r\n") {
			nlLen = 2
		} else if strings.HasPrefix(s[i:], "\n") {
			nlLen = 1
		}
		if nlLen == 0 {
			break
		}
		afterNL := s[i+nlLen:]
		indent := 0
		for indent < len(afterNL) && (afterNL[indent] == ' ' || afterNL[indent] == '\t') {
			indent++
		}
		if indent > 16 || indent >= len(afterNL) || !isBase64BlobByte(afterNL[indent]) {
			break
		}
		// Continue only if the next line is a pure base64 run to its EOL (or closing quote).
		j := indent
		for j < len(afterNL) && isBase64BlobByte(afterNL[j]) {
			j++
		}
		if j == indent {
			break
		}
		if j < len(afterNL) && afterNL[j] != '\r' && afterNL[j] != '\n' && afterNL[j] != '"' && afterNL[j] != '\'' {
			break
		}
		if isPlainNonTokenLine(afterNL[indent:j]) {
			break
		}
		i += nlLen + indent
	}
	return i, headBuf.String()
}

func isBase64BlobByte(c byte) bool {
	return isAlphaNum(c) || c == '+' || c == '/' || c == '=' || c == '-' || c == '_'
}

func isBase64PrivatePEMHeader(headStdB64 string) bool {
	clean := strings.TrimRight(headStdB64, "=")
	quadLen := (len(clean) / 4) * 4
	if quadLen < 20 {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(clean[:quadLen])
	if err != nil {
		return false
	}
	lbl, _, ok := parsePEMHeaderAt(string(decoded), 0, "begin ")
	return ok && isPrivatePEMLabel(lbl)
}

func scrubPuTTYBlocks(s string) string {
	var b strings.Builder
	copied := 0
	pos := 0
	changed := false

	for pos < len(s) {
		rel := indexFoldASCII(s[pos:], "putty-user-key-file-")
		if rel < 0 {
			break
		}
		start := pos + rel
		lineEnd := strings.IndexByte(s[start:], '\n')
		firstLine := s[start:]
		if lineEnd >= 0 {
			firstLine = s[start : start+lineEnd]
		}
		colonRel := strings.IndexByte(firstLine, ':')
		if colonRel < 0 {
			pos = start + len("putty-user-key-file-")
			continue
		}
		afterColon := strings.TrimSpace(firstLine[colonRel+1:])
		if strings.HasPrefix(afterColon, "[REDACTED]") {
			if lineEnd >= 0 {
				pos = start + lineEnd + 1
			} else {
				pos = len(s)
			}
			continue
		}

		// Scan forward until Private-MAC: line (inclusive), or next key header, or EOF.
		blockEnd := len(s)
		sawPrivate := false
		var scanPos int
		if lineEnd >= 0 {
			scanPos = start + lineEnd + 1
		} else {
			scanPos = len(s)
		}
		for scanPos < len(s) {
			nl := strings.IndexByte(s[scanPos:], '\n')
			var line string
			var nextPos int
			if nl >= 0 {
				line = s[scanPos : scanPos+nl]
				nextPos = scanPos + nl + 1
			} else {
				line = s[scanPos:]
				nextPos = len(s)
			}
			trimmed := strings.TrimSpace(line)
			if indexFoldASCII(trimmed, "private-lines:") == 0 || indexFoldASCII(trimmed, "private-hash:") == 0 {
				sawPrivate = true
			}
			if indexFoldASCII(trimmed, "private-mac:") == 0 {
				if nl >= 0 {
					blockEnd = scanPos + nl
					if blockEnd > start && s[blockEnd-1] == '\r' {
						blockEnd--
					}
				} else {
					blockEnd = len(s)
				}
				break
			}
			if sawPrivate && trimmed == "" {
				blockEnd = scanPos
				break
			}
			if indexFoldASCII(trimmed, "-----begin ") == 0 || indexFoldASCII(trimmed, "putty-user-key-file-") == 0 {
				blockEnd = scanPos
				break
			}
			scanPos = nextPos
		}

		if !changed {
			changed = true
			b.Grow(len(s))
		}
		b.WriteString(s[copied:start])
		b.WriteString(s[start : start+colonRel+1])
		b.WriteString(" [REDACTED]")
		pos = blockEnd
		copied = pos
	}

	if !changed {
		return s
	}
	b.WriteString(s[copied:])
	return b.String()
}

func scrubAgeKeys(s string) string {
	// Age secret keys are 74 chars total: AGE-SECRET-KEY-1 (16) + 58 bech32 chars.
	// Handle both single-line and terminal-wrapped tails.
	locs := ageSecretRe.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	copied := 0
	for _, loc := range locs {
		matchStart, matchEnd := loc[0], loc[1]
		prefix := s[loc[2]:loc[3]]
		bodyLen := loc[5] - loc[4]

		// If terminal-wrapped before all 58 bech32 body chars arrived, consume the
		// wrapped alphanumeric continuation on the next line.
		if bodyLen < 58 {
			lineStart := strings.LastIndexByte(s[:matchStart], '\n') + 1
			lineWidth := matchEnd - lineStart
			if lineWidth > 0 && s[matchEnd-1] != '\r' {
				rem := s[matchEnd:]
				nlLen := 0
				if strings.HasPrefix(rem, "\r\n") {
					nlLen = 2
				} else if strings.HasPrefix(rem, "\n") {
					nlLen = 1
				}
				if nlLen > 0 && lineWidth >= 36 {
					afterNL := rem[nlLen:]
					indent := countLeadingSpaces(afterNL)
					if indent <= 4 {
						tail := afterNL[indent:]
						need := 58 - bodyLen
						run := countAlnumPrefix(tail)
						if run > 0 && run <= need && (run == len(tail) || !isWordByte(tail[run])) {
							matchEnd += nlLen + indent + run
						}
					}
				}
			}
		}

		b.WriteString(s[copied:matchStart])
		b.WriteString(prefix)
		b.WriteString("[REDACTED]")
		copied = matchEnd
	}
	b.WriteString(s[copied:])
	return b.String()
}

// ---------- Pass C: Wrapped OAuth Callback URLs & Standalone Tokens ----------

type rawLineSpan struct {
	text    string // without trailing \r\n or \n
	newline string // "\n", "\r\n", or ""
}

func splitPreservingNewlines(s string) []rawLineSpan {
	n := strings.Count(s, "\n") + 1
	lines := make([]rawLineSpan, 0, n)
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			line := s[start:i]
			nl := "\n"
			if strings.HasSuffix(line, "\r") {
				line = line[:len(line)-1]
				nl = "\r\n"
			}
			lines = append(lines, rawLineSpan{text: line, newline: nl})
			start = i + 1
		}
	}
	if start <= len(s) {
		lines = append(lines, rawLineSpan{text: s[start:], newline: ""})
	}
	return lines
}

func scrubWrappedOAuthHints(s string, hasAnyURL, hasProv, hasKV, hasBearer, hasHash bool) string {
	if !hasAnyURL && !hasProv && !hasKV && !hasBearer && !hasHash {
		return s
	}
	if strings.IndexByte(s, '\n') < 0 {
		return scrubSingleLineOAuthHints(s, hasAnyURL, hasProv, hasKV, hasBearer, hasHash)
	}
	hasInline := hasProv || hasKV || hasBearer || hasHash
	lines := splitPreservingNewlines(s)
	changed := false
	var out strings.Builder

	for i := 0; i < len(lines); {
		line := lines[i].text
		if line == "" {
			if changed {
				out.WriteString(lines[i].newline)
			}
			i++
			continue
		}

		// 1. Check for a URL or callback path starting on line i that may wrap onto i+1..last.
		var multiURL bool
		if hasAnyURL {
			uStart, uEnd, openDelim, hasURL, hasMulti := findCandidateURLOnLine(line)
			multiURL = hasMulti
			if hasURL {
				fullURL, lastIdx, suffixOnLast, didWrap := unwrapURLAcrossLines(lines, i, uStart, uEnd, openDelim)
				if scrubbedURL, urlChanged := scrubOAuthURL(fullURL); urlChanged {
					if !changed {
						changed = true
						out.Grow(len(s))
						for k := 0; k < i; k++ {
							out.WriteString(lines[k].text)
							out.WriteString(lines[k].newline)
						}
					}
					prefix := scrubSingleLineOAuthHints(line[:uStart], hasAnyURL, hasProv, hasKV, hasBearer, hasHash)
					var tail string
					if didWrap {
						tail = scrubSingleLineOAuthHints(suffixOnLast, hasAnyURL, hasProv, hasKV, hasBearer, hasHash)
					} else {
						tail = scrubSingleLineOAuthHints(line[uEnd:], hasAnyURL, hasProv, hasKV, hasBearer, hasHash)
					}
					out.WriteString(prefix + scrubbedURL + tail)
					out.WriteString(lines[lastIdx].newline)
					i = lastIdx + 1
					continue
				}
			}
		}

		// 2. Check for a standalone wrapped OAuth token (4/0A..., 1//0..., ya29....,
		// gho_/ghu_/ghr_, Claude code#state, or JSON/KV "access_token": "..." wrapped across lines).
		if hasInline {
			if rewritten, lastIdx, tokChanged := scrubWrappedStandaloneTokens(lines, i, hasKV, hasProv, hasHash); tokChanged {
				if !changed {
					changed = true
					out.Grow(len(s))
					for k := 0; k < i; k++ {
						out.WriteString(lines[k].text)
						out.WriteString(lines[k].newline)
					}
				}
				out.WriteString(rewritten)
				out.WriteString(lines[lastIdx].newline)
				i = lastIdx + 1
				continue
			}
		}

		// 3. Single-line inline OAuth tokens (multiple URLs on one line, JSON fields, Bearer headers).
		scrubbedLine := line
		if multiURL {
			scrubbedLine = scrubSingleLineOAuthHints(line, true, hasProv, hasKV, hasBearer, hasHash)
		} else if hasInline {
			scrubbedLine = scrubInlineOAuthTokensHints(line, hasProv, hasKV, hasBearer, hasHash)
		}
		if scrubbedLine != line && !changed {
			changed = true
			out.Grow(len(s))
			for k := 0; k < i; k++ {
				out.WriteString(lines[k].text)
				out.WriteString(lines[k].newline)
			}
		}
		if changed {
			out.WriteString(scrubbedLine)
			out.WriteString(lines[i].newline)
		}
		i++
	}

	if !changed {
		return s
	}
	return out.String()
}

var formOAuthStartKeys = []string{
	"authorization_code",
	"refresh_token",
	"client_secret",
	"access_token",
	"redirect_uri",
	"device_code",
	"grant_type",
	"auth_code",
	"client_id",
	"id_token",
	"code",
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isPathSegByte(c byte) bool {
	return isAlphaNum(c) || c == '.' || c == '_' || c == '~' || c == '-'
}

func isFormValByte(c byte) bool {
	return isAlphaNum(c) || c == '.' || c == '_' || c == '~' || c == '%' || c == '+' || c == '-'
}

func equalFoldASCII(a, lower string) bool {
	if len(a) != len(lower) {
		return false
	}
	for i := 0; i < len(lower); i++ {
		want := lower[i]
		c := a[i]
		if want >= 'a' && want <= 'z' {
			if c|0x20 != want {
				return false
			}
		} else if c != want {
			return false
		}
	}
	return true
}

// findCandidateURLStarts locates all ASCII start offsets matching:
//   - scheme URLs: [A-Za-z][A-Za-z0-9+.-]{1,24}://
//   - loopback host:port/: (localhost|127.0.0.1|[::1]):\d{2,5}/
//   - OAuth callback/authorize/token paths: /(?:[A-Za-z0-9._~-]+/)*(?:callback|oauth2?callback|authorize|token)(?:[/?#]|$)
//   - bare form-urlencoded OAuth params: (?:code|authorization_code|...)=[A-Za-z0-9._~%+-]+&
func findCandidateURLStarts(line string) []int {
	var starts []int

	// 1. Scheme URLs: [A-Za-z][A-Za-z0-9+.-]{1,24}://
	if strings.Contains(line, "://") {
		for pos := 0; pos < len(line); {
			rel := strings.Index(line[pos:], "://")
			if rel < 0 {
				break
			}
			sep := pos + rel
			s := sep
			for s > 0 && sep-s < 25 && isSchemeByte(line[s-1]) {
				s--
			}
			for sep-s >= 2 && !isASCIIAlpha(line[s]) {
				s++
			}
			if sep-s >= 2 && isASCIIAlpha(line[s]) {
				starts = append(starts, s)
			}
			pos = sep + 3
		}
	}

	// 2. Loopback host:port/ and 3. OAuth callback/authorize/token paths (both require '/').
	if strings.IndexByte(line, '/') >= 0 {
		if strings.IndexByte(line, ':') >= 0 {
			for _, host := range [3]string{"localhost:", "127.0.0.1:", "[::1]:"} {
				for pos := 0; pos < len(line); {
					var rel int
					if host[0] == 'l' {
						rel = indexFoldASCII(line[pos:], host)
					} else {
						rel = strings.Index(line[pos:], host)
					}
					if rel < 0 {
						break
					}
					idx := pos + rel
					p := idx + len(host)
					d := 0
					for p+d < len(line) && d < 5 && line[p+d] >= '0' && line[p+d] <= '9' {
						d++
					}
					if d >= 2 && p+d < len(line) && line[p+d] == '/' {
						starts = append(starts, idx)
					}
					pos = idx + len(host)
				}
			}
		}

		for _, kw := range [3]string{"callback", "authorize", "token"} {
			for pos := 0; pos < len(line); {
				rel := indexFoldASCII(line[pos:], kw)
				if rel < 0 {
					break
				}
				kIdx := pos + rel
				kEnd := kIdx + len(kw)
				pos = kEnd
				if kEnd < len(line) && line[kEnd] != '/' && line[kEnd] != '?' && line[kEnd] != '#' {
					continue
				}
				segStart := kIdx
				if kw == "callback" {
					if segStart >= 6 && equalFoldASCII(line[segStart-6:segStart], "oauth2") {
						segStart -= 6
					} else if segStart >= 5 && equalFoldASCII(line[segStart-5:segStart], "oauth") {
						segStart -= 5
					}
				}
				if segStart == 0 || line[segStart-1] != '/' {
					continue
				}
				s := segStart - 1
				for s > 0 {
					j := s - 1
					for j >= 0 && isPathSegByte(line[j]) {
						j--
					}
					if j >= 0 && line[j] == '/' && j < s-1 {
						s = j
						continue
					}
					break
				}
				starts = append(starts, s)
			}
		}
	}

	// 4. Bare form-urlencoded OAuth params: <key>=<val>&
	if strings.IndexByte(line, '=') >= 0 && strings.IndexByte(line, '&') >= 0 {
		for pos := 0; pos < len(line); {
			rel := strings.IndexByte(line[pos:], '=')
			if rel < 0 {
				break
			}
			eq := pos + rel
			pos = eq + 1
			v := eq + 1
			for v < len(line) && isFormValByte(line[v]) {
				v++
			}
			if v == eq+1 || v >= len(line) || line[v] != '&' {
				continue
			}
			for _, key := range formOAuthStartKeys {
				if eq >= len(key) && equalFoldASCII(line[eq-len(key):eq], key) {
					starts = append(starts, eq-len(key))
					break
				}
			}
		}
	}

	if len(starts) > 1 {
		sort.Ints(starts)
	}
	return starts
}

func findCandidateURLOnLine(line string) (uStart, uEnd int, openDelim byte, ok, multi bool) {
	if !mayContainCandidateURL(line) {
		return 0, 0, 0, false, false
	}
	// Merge overlapping or nested URL start matches (for example "http://" at 6
	// followed by "localhost:4173/" at 13 inside the same URL), then prefer the
	// rightmost distinct URL reaching EOL so wrapped URLs keep their opening quote.
	starts := findCandidateURLStarts(line)
	if len(starts) == 0 {
		return 0, 0, 0, false, false
	}
	type urlSpan struct {
		start int
		end   int
		delim byte
	}
	var spans []urlSpan
	reach := -1
	for _, start := range starts {
		if start < reach {
			continue
		}
		if start > 0 && isAlphaNum(line[start-1]) {
			if line[start] != '/' || (line[start-1] != ' ' && line[start-1] != '\t' && line[start-1] != '"' && line[start-1] != '\'' && line[start-1] != '(' && line[start-1] != '<' && line[start-1] != '=') {
				continue
			}
		}
		var delim byte
		if start > 0 {
			switch line[start-1] {
			case '"', '\'', '`', '<', '(':
				delim = line[start-1]
			}
		}
		end := scanURLRun(line, start, delim)
		reach = end
		spans = append(spans, urlSpan{start: start, end: end, delim: delim})
	}
	if len(spans) == 0 {
		return 0, 0, 0, false, false
	}
	hasMulti := len(spans) > 1
	for idx := len(spans) - 1; idx >= 0; idx-- {
		if spans[idx].end == len(line) {
			return spans[idx].start, spans[idx].end, spans[idx].delim, true, hasMulti
		}
	}
	return spans[0].start, spans[0].end, spans[0].delim, true, hasMulti
}

func matchingCloseDelim(open byte) byte {
	switch open {
	case '"':
		return '"'
	case '\'':
		return '\''
	case '`':
		return '`'
	case '<':
		return '>'
	case '(':
		return ')'
	default:
		return 0
	}
}

func scanURLRun(s string, start int, openDelim byte) int {
	closer := matchingCloseDelim(openDelim)
	parens := 0
	for i := start; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 == len(s) {
			// Trailing backslash line continuation at EOL.
			return len(s)
		}
		if closer != 0 && c == closer {
			if closer == ')' && parens > 0 {
				parens--
				continue
			}
			return i
		}
		if c == '(' {
			parens++
			continue
		}
		if !isURLByte(c) {
			return i
		}
	}
	// Strip trailing sentence punctuation when unquoted and not reaching EOL wrap.
	end := len(s)
	return end
}

func trimUnwrappedURLPunct(u string, openDelim byte) (trimmed, trailing string) {
	if openDelim != 0 {
		return u, ""
	}
	cut := len(u)
	for cut > 0 {
		c := u[cut-1]
		if c == '.' || c == ',' || c == ';' || c == ')' || c == ']' {
			cut--
			continue
		}
		break
	}
	return u[:cut], u[cut:]
}

func unwrapURLAcrossLines(lines []rawLineSpan, startLine, uStart, uEnd int, openDelim byte) (fullURL string, lastLine int, suffixOnLast string, wrapped bool) {
	first := lines[startLine].text
	if uEnd < len(first) {
		u, trail := trimUnwrappedURLPunct(first[uStart:uEnd], openDelim)
		return u, startLine, trail + first[uEnd:], false
	}

	curURL := first[uStart:uEnd]
	backslashCont := strings.HasSuffix(curURL, `\`)
	if backslashCont {
		curURL = strings.TrimSuffix(curURL, `\`)
	}

	closer := matchingCloseDelim(openDelim)
	firstWidth := len(first)
	wrapCols := 0
	if firstWidth >= 36 && startLine+1 < len(lines) && len(lines[startLine+1].text) == firstWidth {
		wrapCols = firstWidth
	}

	lastIdx := startLine
	const maxWrapLines = 16
	for j := startLine + 1; j < len(lines) && j <= startLine+maxWrapLines; j++ {
		next := lines[j].text
		if next == "" {
			break
		}
		indent := countLeadingSpaces(next)
		maxIndent := 4
		if backslashCont || closer != 0 {
			maxIndent = 16
		}
		if indent > maxIndent {
			break
		}
		cont := next[indent:]
		if cont == "" {
			break
		}
		// Never glue a fresh URL on the next line onto the previous URL.
		if hasSchemePrefix(cont) {
			break
		}

		nextBackslash := strings.HasSuffix(cont, `\`)
		scanTarget := cont
		if nextBackslash {
			scanTarget = strings.TrimSuffix(cont, `\`)
		}
		runEnd := scanURLRun(scanTarget, 0, openDelim)
		if runEnd == 0 {
			break
		}
		piece := scanTarget[:runEnd]
		closedHere := closer != 0 && runEnd < len(scanTarget) && scanTarget[runEnd] == closer
		entireLineIsURL := runEnd == len(scanTarget)

		if !entireLineIsURL && !closedHere {
			// Allow trailing punctuation at the end of a wrapped URL (e.g. closing quote/comma or period).
			rem := strings.TrimLeft(scanTarget[runEnd:], ".,;)]")
			if rem != "" {
				break
			}
		}

		if !isValidURLWrapContinuation(lines, j, firstWidth, wrapCols, curURL, piece, backslashCont, closer != 0, closedHere) {
			break
		}

		curURL += piece
		lastIdx = j
		wrapped = true

		if closedHere || !entireLineIsURL {
			suffixOnLast = cont[runEnd:]
			break
		}
		if nextBackslash {
			backslashCont = true
			continue
		}
		backslashCont = false
		if wrapCols > 0 && len(next) < wrapCols {
			// Final shorter tail line of an exact-width hard wrap.
			break
		}
	}

	if !wrapped {
		u, trail := trimUnwrappedURLPunct(first[uStart:uEnd], openDelim)
		return u, startLine, trail, false
	}
	if openDelim == 0 && suffixOnLast == "" {
		u, trail := trimUnwrappedURLPunct(curURL, 0)
		return u, lastIdx, trail, true
	}
	return curURL, lastIdx, suffixOnLast, true
}

func isValidURLWrapContinuation(lines []rawLineSpan, j, firstWidth, wrapCols int, curURL, piece string, backslashCont, hasOpenDelim, closedHere bool) bool {
	if backslashCont {
		return true
	}
	if hasOpenDelim {
		// Unclosed quote/angle-bracket/paren around the URL.
		return closedHere || len(lines[j-1].text) >= 36
	}
	if wrapCols > 0 && len(lines[j-1].text) == wrapCols {
		return !isPlainNonTokenLine(piece)
	}
	// Explicit OAuth query/fragment parameter on the continuation line or across the seam.
	if hasOAuthParamContinuation(curURL, piece) {
		return true
	}
	// Open OAuth secret parameter value at the end of a wide terminal line (>= 56 cols).
	if len(lines[j-1].text) >= 56 && endsInOpenOAuthSecretValue(curURL) && !isPlainNonTokenLine(piece) {
		return true
	}
	_ = firstWidth
	return false
}

func isSchemeByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
}

func hasSchemePrefix(s string) bool {
	colon := strings.Index(s, "://")
	if colon <= 0 || colon > 16 {
		return false
	}
	for i := 0; i < colon; i++ {
		if !isSchemeByte(s[i]) {
			return false
		}
	}
	return true
}

var knownWrapQueryKeys = []string{
	"code=", "access_token=", "refresh_token=", "id_token=", "client_secret=",
	"device_code=", "oauth_token=", "oauth_verifier=", "session_token=",
	"authorization_code=", "auth_code=",
	"state=", "scope=", "token_type=", "expires_in=", "authuser=", "prompt=",
	"hd=", "iss=", "session_state=", "client_id=", "redirect_uri=",
	"response_type=", "code_challenge=",
}

func hasOAuthParamContinuation(curURL, piece string) bool {
	lowPiece := strings.ToLower(piece)
	for _, k := range knownWrapQueryKeys {
		if strings.HasPrefix(lowPiece, "?"+k) || strings.HasPrefix(lowPiece, "&"+k) || strings.HasPrefix(lowPiece, "#"+k) {
			return true
		}
		if strings.Contains(lowPiece, "&"+k) {
			return true
		}
	}
	// Check if a parameter name split directly across the newline seam (e.g. "?co" + "de=...").
	tailStart := max(0, len(curURL)-24)
	seam := strings.ToLower(curURL[tailStart:] + piece[:min(len(piece), 24)])
	for _, k := range knownWrapQueryKeys {
		for _, sep := range []string{"?", "&", "#"} {
			needle := sep + k
			idx := strings.Index(seam, needle)
			seamSplit := len(curURL) - tailStart
			if idx >= 0 && idx < seamSplit && idx+len(needle) > seamSplit {
				return true
			}
		}
	}
	return false
}

func endsInOpenOAuthSecretValue(curURL string) bool {
	lastSep := strings.LastIndexAny(curURL, "?&#")
	if lastSep < 0 {
		return false
	}
	seg := curURL[lastSep+1:]
	eq := strings.IndexByte(seg, '=')
	if eq <= 0 {
		return false
	}
	key := strings.ToLower(seg[:eq])
	return isOAuthSecretParamKey(key)
}

func isPlainNonTokenLine(piece string) bool {
	if piece == "" || strings.HasPrefix(piece, "/") || strings.HasPrefix(piece, "./") || strings.HasPrefix(piece, "../") {
		return true
	}
	// File:line references such as main.go:42 or package/file.ts:10:5.
	if colon := strings.IndexByte(piece, ':'); colon > 0 && colon+1 < len(piece) && piece[colon+1] >= '0' && piece[colon+1] <= '9' {
		if strings.Contains(piece[:colon], ".") {
			return true
		}
	}
	// Short pure-alphabetic status words like PASS, FAIL, DONE, ERROR, OK, NULL, TRUE.
	if len(piece) <= 10 {
		allAlpha := true
		for i := 0; i < len(piece); i++ {
			c := piece[i]
			isAlphaDot := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '.'
			if !isAlphaDot {
				allAlpha = false
				break
			}
		}
		if allAlpha {
			return true
		}
	}
	return false
}

func isOAuthSecretParamKey(lowerKey string) bool {
	switch lowerKey {
	case "code", "authorization_code", "auth_code",
		"access_token", "refresh_token", "id_token",
		"client_secret", "device_code",
		"oauth_token", "oauth_verifier", "oauth_token_secret",
		"session_token":
		return true
	default:
		return false
	}
}

// scrubOAuthURL scrubs OAuth credential query and fragment parameters in u
// while preserving scheme, host, path, and non-secret parameter names/values.
func scrubOAuthURL(u string) (string, bool) {
	changed := false
	cur := u

	// Also scrub percent-encoded nested callback parameters (e.g. redirect_uri / return_to).
	if containsFoldASCII(cur, "%3d") {
		next := encodedOAuthRe.ReplaceAllStringFunc(cur, func(m string) string {
			sub := encodedOAuthRe.FindStringSubmatch(m)
			if len(sub) != 3 || isPlaceholderSecretValue(sub[2]) {
				return m
			}
			decodedVal, err := url.QueryUnescape(sub[2])
			if err != nil {
				decodedVal = sub[2]
			}
			if isPureLowerSnakeIdentifier(decodedVal) {
				return m
			}
			changed = true
			return sub[1] + "%5BREDACTED%5D"
		})
		cur = next
	}

	qIdx := strings.IndexAny(cur, "?#")
	if qIdx < 0 {
		// Handle bare form-urlencoded OAuth query/body payloads (such as
		// grant_type=authorization_code&code=...&client_id=...).
		if strings.IndexByte(cur, '=') > 0 && strings.IndexByte(cur, '&') > 0 {
			if scrubbedForm, formChanged := scrubOAuthURL("?" + cur); formChanged && strings.HasPrefix(scrubbedForm, "?") {
				return scrubbedForm[1:], true
			}
		}
		if scrubbedTok := scrubProviderTokensInString(cur); scrubbedTok != cur {
			return scrubbedTok, true
		}
		return cur, changed
	}

	var b strings.Builder
	b.WriteString(cur[:qIdx])
	pos := qIdx
	for pos < len(cur) {
		sep := cur[pos] // '?', '&', or '#'
		b.WriteByte(sep)
		pos++
		nextSep := strings.IndexAny(cur[pos:], "&#")
		var seg string
		if nextSep >= 0 {
			seg = cur[pos : pos+nextSep]
			pos += nextSep
		} else {
			seg = cur[pos:]
			pos = len(cur)
		}
		eq := strings.IndexByte(seg, '=')
		if eq <= 0 {
			b.WriteString(seg)
			continue
		}
		rawKey := seg[:eq]
		rawVal := seg[eq+1:]
		if shouldScrubURLParam(rawKey, rawVal) {
			b.WriteString(rawKey)
			b.WriteString("=[REDACTED]")
			changed = true
		} else {
			b.WriteString(seg)
		}
	}
	if !changed {
		// Still scrub any provider-prefixed token embedded in path or keyless fragment
		// (such as http://127.0.0.1:8000/#ya29.a0... or /tokens/gho_...).
		if scrubbedTok := scrubProviderTokensInString(cur); scrubbedTok != cur {
			return scrubbedTok, true
		}
		return u, false
	}
	return scrubProviderTokensInString(b.String()), true
}

func containsLegacyOAuthProviderMarker(s string) bool {
	if strings.IndexByte(s, '/') >= 0 && (strings.Contains(s, "4/0") || strings.Contains(s, "1//0")) {
		return true
	}
	if strings.IndexByte(s, '%') >= 0 &&
		(strings.Contains(s, "4%2F0") || strings.Contains(s, "4%2f0") ||
			strings.Contains(s, "1%2F%2F0") || strings.Contains(s, "1%2f%2f0")) {
		return true
	}
	if strings.Contains(s, "ya29.") {
		return true
	}
	if strings.Contains(s, "gh") &&
		(strings.Contains(s, "gho_") || strings.Contains(s, "ghu_") || strings.Contains(s, "ghr_")) {
		return true
	}
	return false
}

func containsAPIKeyMarker(s string) bool {
	if strings.IndexByte(s, '_') >= 0 {
		if strings.Contains(s, "sk_live_") || strings.Contains(s, "sk_test_") ||
			strings.Contains(s, "rk_live_") || strings.Contains(s, "rk_test_") ||
			strings.Contains(s, "whsec_") ||
			strings.Contains(s, "polar_") ||
			strings.Contains(s, "ghp_") || strings.Contains(s, "ghs_") || strings.Contains(s, "github_pat_") ||
			strings.Contains(s, "rpt_") || strings.Contains(s, "repose_tok_") {
			return true
		}
	}
	if strings.IndexByte(s, '-') >= 0 {
		if strings.Contains(s, "sk-") ||
			strings.Contains(s, "xoxb-") || strings.Contains(s, "xoxa-") ||
			strings.Contains(s, "xoxp-") || strings.Contains(s, "xoxr-") || strings.Contains(s, "xoxs-") {
			return true
		}
	}
	return strings.Contains(s, "AKIA") || strings.Contains(s, "ASIA") || strings.Contains(s, "AIza")
}

func containsStandaloneJWTMarker(s string) bool {
	return strings.IndexByte(s, '.') >= 0 && strings.Contains(s, "eyJ")
}

func containsProviderTokenMarker(s string) bool {
	return containsLegacyOAuthProviderMarker(s) || containsAPIKeyMarker(s) || containsStandaloneJWTMarker(s)
}

func scrubProviderTokensInString(s string) string {
	if !containsProviderTokenMarker(s) {
		return s
	}
	out := s
	if containsLegacyOAuthProviderMarker(out) {
		out = providerTokRe.ReplaceAllStringFunc(out, func(m string) string {
			pfx := extractProviderTokenPrefix(m)
			return pfx + "[REDACTED]"
		})
	}
	if containsAPIKeyMarker(out) {
		out = apiKeyTokRe.ReplaceAllStringFunc(out, func(m string) string {
			pfx := extractProviderTokenPrefix(m)
			if pfx == "" {
				return "[REDACTED]"
			}
			body := m[len(pfx):]
			if isPlaceholderSecretValue(body) {
				return m
			}
			if (pfx == "polar_" || pfx == "rpt_") && isPureLowerSnakeIdentifier(body) {
				return m
			}
			return pfx + "[REDACTED]"
		})
	}
	if containsStandaloneJWTMarker(out) {
		out = standaloneJWTRe.ReplaceAllString(out, "[REDACTED]")
	}
	return out
}

func shouldScrubURLParam(rawKey, rawVal string) bool {
	if rawVal == "" || isPlaceholderSecretValue(rawVal) {
		return false
	}
	key := strings.ToLower(rawKey)
	decoded, err := url.QueryUnescape(rawVal)
	if err != nil {
		decoded = rawVal
	}

	if key == "state" {
		return jwtValueRe.MatchString(decoded)
	}
	if !isOAuthSecretParamKey(key) {
		return false
	}
	if key == "code" || key == "authorization_code" || key == "auth_code" {
		// Ignore HTTP status codes (?code=401), short error tags (?code=ENOENT),
		// and RFC 6749 snake_case error identifiers (?code=unsupported_response_type).
		if len(decoded) < 16 && !hasKnownAuthCodePrefix(decoded) {
			return false
		}
		if isPureLowerSnakeIdentifier(decoded) {
			return false
		}
		return true
	}
	return len(decoded) >= 8
}

func hasKnownAuthCodePrefix(v string) bool {
	return strings.HasPrefix(v, "4/0") ||
		strings.HasPrefix(v, "gho_") ||
		strings.HasPrefix(v, "ghu_") ||
		strings.HasPrefix(v, "eyJ")
}

func isPureLowerSnakeIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isSnakeByte := (c >= 'a' && c <= 'z') || c == '_'
		if !isSnakeByte {
			return false
		}
	}
	return true
}

func isPlaceholderSecretValue(v string) bool {
	trimmed := strings.Trim(v, `"'`)
	if trimmed == "" ||
		strings.Contains(trimmed, "[REDACTED]") ||
		strings.EqualFold(trimmed, "REDACTED") ||
		strings.EqualFold(trimmed, "%5BREDACTED%5D") ||
		strings.ContainsAny(trimmed, "$<>{}[]*") ||
		strings.HasSuffix(trimmed, "...") {
		return true
	}
	switch strings.ToLower(trimmed) {
	case "test", "dummy", "fake", "example", "placeholder", "none", "null", "undefined", "true", "false", "todo", "changeme", "your_token_here":
		return true
	}
	return false
}

// scrubWrappedStandaloneTokens handles wrapped provider OAuth tokens (4/0A...,
// 1//0..., ya29...., gho_/ghu_/ghr_), wrapped Claude OOB code#state paste codes,
// and wrapped JSON/KV "access_token": "..." values spanning line breaks.
func scrubWrappedStandaloneTokens(lines []rawLineSpan, i int, hasKV, hasProv, hasHash bool) (rewritten string, lastIdx int, changed bool) {
	if i+1 >= len(lines) {
		return "", i, false
	}
	line := lines[i].text
	if len(line) < 36 {
		return "", i, false
	}

	// Case 1: JSON/KV OAuth field opening a quoted or unquoted token that wraps across EOL:
	// e.g. `"access_token": "eyJhbGciOi...` (unclosed quote at EOL or exact-width wrap).
	if hasKV {
		if rw, last, ok := tryScrubWrappedKVToken(lines, i); ok {
			return rw, last, true
		}
	}

	if !hasProv && !hasHash {
		return "", i, false
	}

	// Case 2: Trailing token run on line i (provider prefix or Claude code#state)
	// reaching EOL and continuing on line i+1..
	tokStart := findTrailingTokenStart(line)
	if tokStart >= len(line) {
		return "", i, false
	}
	tail := line[tokStart:]
	backslash := strings.HasSuffix(tail, `\`)
	if backslash {
		tail = strings.TrimSuffix(tail, `\`)
	}

	isProvider := hasProv && (hasProviderTokenPrefix(tail) || strings.HasPrefix(tail, "eyJ"))
	couldBeClaudePaste := !isProvider && hasHash && isBase64URLOrHashRun(tail) && len(tail) >= 16
	if !isProvider && !couldBeClaudePaste {
		return "", i, false
	}

	firstWidth := len(line)
	wrapCols := 0
	if len(lines[i+1].text) == firstWidth {
		wrapCols = firstWidth
	}

	joined := tail
	last := i
	var suffix string
	for j := i + 1; j < len(lines) && j <= i+12; j++ {
		next := lines[j].text
		if next == "" {
			break
		}
		indent := countLeadingSpaces(next)
		if indent > 4 {
			break
		}
		cont := next[indent:]
		nextBS := strings.HasSuffix(cont, `\`)
		scanCont := cont
		if nextBS {
			scanCont = strings.TrimSuffix(cont, `\`)
		}
		run := scanStandaloneTokenCont(scanCont, isProvider)
		if run == 0 {
			break
		}
		piece := scanCont[:run]
		rest := scanCont[run:]
		if rest != "" && strings.TrimLeft(rest, `"'.,;)]}`) != "" && !strings.HasPrefix(rest, " ") && !strings.HasPrefix(rest, "\t") {
			break
		}
		// Require structural wrap evidence: backslash, exact wrap width, `#state` continuation, or wide terminal line (>= 68 cols).
		hasHashSeam := couldBeClaudePaste && (strings.Contains(piece, "#") || strings.HasSuffix(joined, "#"))
		if !backslash && wrapCols == 0 && !hasHashSeam && len(lines[j-1].text) < 68 {
			break
		}
		if isPlainNonTokenLine(piece) {
			break
		}

		joined += piece
		last = j
		if rest != "" || !nextBS && (wrapCols > 0 && len(next) < wrapCols) {
			suffix = rest
			break
		}
		backslash = nextBS
	}

	if last == i {
		return "", i, false
	}

	if isProvider {
		if scrubbed := scrubProviderTokensInString(joined); scrubbed != joined {
			prefixLine := scrubSingleLineOAuth(line[:tokStart])
			return prefixLine + scrubbed + scrubSingleLineOAuth(suffix), last, true
		}
	}
	if couldBeClaudePaste {
		if m := claudePasteRe.FindStringSubmatchIndex(joined); m != nil && m[0] == 0 && m[1] == len(joined) {
			seg1, seg2 := joined[m[2]:m[3]], joined[m[4]:m[5]]
			if hasTokenEntropy(seg1, seg2) {
				prefixLine := scrubSingleLineOAuth(line[:tokStart])
				return prefixLine + "[REDACTED OAUTH CODE]" + scrubSingleLineOAuth(suffix), last, true
			}
		}
	}
	return "", i, false
}

var wrappedKVStartRe = regexp.MustCompile(`(?i)\b(access_token|refresh_token|id_token|client_secret|authorization_code|device_code|oauth_token|oauth_verifier|oauth_token_secret)\b(["']?\s*[:=]\s*)(["']?)([A-Za-z0-9._~+/=-]{4,}\\?)$`)

func tryScrubWrappedKVToken(lines []rawLineSpan, i int) (string, int, bool) {
	line := lines[i].text
	if !mayContainOAuthKVKey(line) {
		return "", i, false
	}
	m := wrappedKVStartRe.FindStringSubmatchIndex(line)
	if m == nil {
		return "", i, false
	}
	quote := line[m[6]:m[7]]
	valPart := line[m[8]:m[9]]
	backslash := strings.HasSuffix(valPart, `\`)
	if backslash {
		valPart = strings.TrimSuffix(valPart, `\`)
	}
	// If unquoted and line is short without backslash, it did not wrap.
	if quote == "" && !backslash && len(line) < 68 && len(lines[i+1].text) != len(line) {
		return "", i, false
	}

	firstWidth := len(line)
	wrapCols := 0
	if len(lines[i+1].text) == firstWidth {
		wrapCols = firstWidth
	}

	joinedVal := valPart
	last := i
	closedQuote := false
	var suffix string

	for j := i + 1; j < len(lines) && j <= i+12; j++ {
		next := lines[j].text
		if next == "" {
			break
		}
		indent := countLeadingSpaces(next)
		if quote == "" && indent > 4 {
			break
		}
		cont := next[indent:]
		nextBS := strings.HasSuffix(cont, `\`)
		scanCont := cont
		if nextBS {
			scanCont = strings.TrimSuffix(cont, `\`)
		}
		run := 0
		for run < len(scanCont) && isKVTokenByte(scanCont[run]) {
			run++
		}
		if quote != "" && run < len(scanCont) && string(scanCont[run]) == quote {
			joinedVal += scanCont[:run]
			last = j
			closedQuote = true
			suffix = scanCont[run+1:]
			break
		}
		if run == 0 || run < len(scanCont) {
			break
		}
		if quote == "" && !backslash && wrapCols == 0 && len(lines[j-1].text) < 68 {
			break
		}
		if isPlainNonTokenLine(scanCont[:run]) {
			break
		}
		joinedVal += scanCont[:run]
		last = j
		backslash = nextBS
		if quote == "" && wrapCols > 0 && len(next) < wrapCols && !nextBS {
			break
		}
	}

	if last == i || len(joinedVal) < 16 || isPlaceholderSecretValue(joinedVal) {
		return "", i, false
	}
	if quote != "" && !closedQuote && len(lines[last].text) < 36 {
		return "", i, false
	}
	prefix := scrubSingleLineOAuth(line[:m[0]])
	header := line[m[0]:m[8]] // key + sep + opening quote
	closing := ""
	if closedQuote {
		closing = quote
	}
	return prefix + header + "[REDACTED]" + closing + scrubSingleLineOAuth(suffix), last, true
}

func scrubSingleLineOAuth(line string) string {
	if line == "" {
		return line
	}
	hasAnyURL := mayContainCandidateURL(line)
	hasProv := containsProviderTokenMarker(line)
	hasKV := mayContainOAuthKVKey(line)
	hasBearer := strings.IndexByte(line, ':') >= 0 && containsFoldASCII(line, "bearer")
	hasHash := mayContainClaudePasteHash(line)
	if !hasAnyURL && !hasProv && !hasKV && !hasBearer && !hasHash {
		return line
	}
	return scrubSingleLineOAuthHints(line, hasAnyURL, hasProv, hasKV, hasBearer, hasHash)
}

func scrubSingleLineOAuthHints(line string, hasAnyURL, hasProv, hasKV, hasBearer, hasHash bool) string {
	if line == "" {
		return line
	}
	out := line
	// 1. Scrub all URLs on this single line.
	if hasAnyURL && mayContainCandidateURL(out) {
		starts := findCandidateURLStarts(out)
		if len(starts) > 0 {
			var b strings.Builder
			copied := 0
			changed := false
			for _, start := range starts {
				if start < copied {
					continue
				}
				var delim byte
				if start > 0 {
					switch out[start-1] {
					case '"', '\'', '`', '<', '(':
						delim = out[start-1]
					}
				}
				end := scanURLRun(out, start, delim)
				u, trail := trimUnwrappedURLPunct(out[start:end], delim)
				if scrubbed, ok := scrubOAuthURL(u); ok {
					if !changed {
						changed = true
						b.Grow(len(out))
					}
					b.WriteString(out[copied:start])
					b.WriteString(scrubbed)
					b.WriteString(trail)
					copied = end
				}
			}
			if changed {
				b.WriteString(out[copied:])
				out = b.String()
			}
		}
	}
	return scrubInlineOAuthTokensHints(out, hasProv, hasKV, hasBearer, hasHash)
}

func scrubInlineOAuthTokensHints(s string, hasProv, hasKV, hasBearer, hasHash bool) string {
	if s == "" || (!hasProv && !hasKV && !hasBearer && !hasHash) {
		return s
	}
	out := s

	// Provider-prefixed OAuth codes, API keys, and standalone 3-segment JWTs.
	if hasProv && containsProviderTokenMarker(out) {
		out = scrubProviderTokensInString(out)
	}

	// Claude OOB code#state paste codes (<28+ b64url>#<12+ b64url>).
	if hasHash && mayContainClaudePasteHash(out) {
		out = claudePasteRe.ReplaceAllStringFunc(out, func(m string) string {
			parts := strings.SplitN(m, "#", 2)
			if len(parts) == 2 && hasTokenEntropy(parts[0], parts[1]) {
				return "[REDACTED OAUTH CODE]"
			}
			return m
		})
	}

	// JSON / key-value OAuth token fields ("access_token": "...", client_secret=..., etc.).
	if hasKV && mayContainOAuthKVKey(out) {
		out = oauthKVSecretRe.ReplaceAllStringFunc(out, func(m string) string {
			sub := oauthKVSecretRe.FindStringSubmatch(m)
			if len(sub) != 5 {
				return m
			}
			key, sep, quote, val := sub[1], sub[2], sub[3], sub[4]
			closeQuote := ""
			if quote != "" && strings.HasSuffix(val, quote) {
				val = val[:len(val)-len(quote)]
				closeQuote = quote
			}
			if len(val) < 16 || isPlaceholderSecretValue(val) {
				return m
			}
			if strings.EqualFold(key, "authorization_code") && isPureLowerSnakeIdentifier(val) {
				return m
			}
			return key + sep + quote + "[REDACTED]" + closeQuote
		})
	}

	// Authorization: Bearer <token>
	if hasBearer && strings.IndexByte(out, ':') >= 0 && containsFoldASCII(out, "bearer") {
		out = bearerHeaderRe.ReplaceAllStringFunc(out, func(m string) string {
			sub := bearerHeaderRe.FindStringSubmatch(m)
			if len(sub) != 3 || isPlaceholderSecretValue(sub[2]) {
				return m
			}
			return sub[1] + "[REDACTED]"
		})
	}

	return out
}

func findTrailingTokenStart(line string) int {
	end := len(line)
	if strings.HasSuffix(line, `\`) {
		end--
	}
	i := end
	for i > 0 {
		c := line[i-1]
		if isBase64URLByte(c) || c == '/' || c == '%' || c == '.' || c == '#' {
			i--
			continue
		}
		break
	}
	return i
}

func hasProviderTokenPrefix(s string) bool {
	return extractProviderTokenPrefix(s) != ""
}

func extractProviderTokenPrefix(s string) string {
	for _, p := range []string{
		"4/0A", "4%2F0A", "4%2f0A", "1//0", "1%2F%2F0", "1%2f%2f0", "ya29.",
		"github_pat_", "repose_tok_", "polar_oat_",
		"sk-or-v1-", "sk-proj-", "sk-ant-",
		"sk_live_", "sk_test_", "rk_live_", "rk_test_", "whsec_",
		"polar_", "rpt_",
		"gho_", "ghu_", "ghr_", "ghp_", "ghs_",
		"xoxb-", "xoxa-", "xoxp-", "xoxr-", "xoxs-",
		"AKIA", "ASIA", "AIza",
		"sk-",
	} {
		if strings.HasPrefix(s, p) {
			return p
		}
	}
	return ""
}

func scanStandaloneTokenCont(s string, isProvider bool) int {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isBase64URLByte(c) {
			continue
		}
		if isProvider && (c == '.' || c == '%') {
			continue
		}
		if !isProvider && c == '#' {
			continue
		}
		return i
	}
	return len(s)
}

func isBase64URLOrHashRun(s string) bool {
	hashes := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '#' {
			hashes++
			if hashes > 1 {
				return false
			}
			continue
		}
		if !isBase64URLByte(s[i]) {
			return false
		}
	}
	return true
}

func hasTokenEntropy(seg1, seg2 string) bool {
	hasUpper, hasLower, hasDigit := false, false, false
	combined := seg1 + seg2
	for i := 0; i < len(combined); i++ {
		c := combined[i]
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= '0' && c <= '9':
			hasDigit = true
		}
	}
	classes := 0
	if hasUpper {
		classes++
	}
	if hasLower {
		classes++
	}
	if hasDigit {
		classes++
	}
	return classes >= 2
}

func countLeadingSpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

func countAlnumPrefix(s string) int {
	n := 0
	for n < len(s) && isAlphaNum(s[n]) {
		n++
	}
	return n
}

func isAlphaNum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func isWordByte(c byte) bool {
	return isAlphaNum(c) || c == '_' || c == '-'
}

func isBase64URLByte(c byte) bool {
	return isAlphaNum(c) || c == '-' || c == '_'
}

func isKVTokenByte(c byte) bool {
	return isAlphaNum(c) || c == '-' || c == '_' || c == '.' || c == '~' || c == '+' || c == '/' || c == '='
}

func isURLByte(c byte) bool {
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
		return true
	}
	switch c {
	case '-', '.', '_', '~', ':', '/', '?', '#', '[', ']', '@', '!', '$', '&', '\'', '*', '+', ',', ';', '=', '%':
		return true
	}
	return false
}

// ---------- Stateful Streaming Holdback Gate for emitStepDelta ----------

// stepStreamGate prevents chunked live deltas (Codex command outputDelta,
// thinking deltas, ACP/pi streaming chunks) from broadcasting secret PEM lines,
// wrapped OAuth callback tails, or SecretsDir needles before a multi-chunk span
// closes. Safe prose/log tokens pass through immediately with zero line delay.
type stepStreamGate struct {
	redactor *WorkspaceRedactor
	pending  string

	// When a private PEM block exceeds maxStreamHoldBytes while still open,
	// discardingPEM emits the redacted header once and drops raw body bytes in
	// O(1) memory until -----END arrives.
	discardingPEM      bool
	discardPEMNormName string
	discardTail        string
}

func newStepStreamGate(r *WorkspaceRedactor) *stepStreamGate {
	return &stepStreamGate{redactor: r}
}

func (g *stepStreamGate) push(delta string) string {
	if delta == "" {
		return ""
	}
	if g.discardingPEM {
		return g.pushWhileDiscardingPEM(delta)
	}

	g.pending += delta
	safeCut := g.computeSafeCut()
	var emitted string
	if safeCut > 0 {
		emitted = g.redactor.Redact(g.pending[:safeCut])
		g.pending = g.pending[safeCut:]
	}

	// Bound held memory if an open block or huge token exceeds maxStreamHoldBytes.
	if len(g.pending) > maxStreamHoldBytes {
		if normLabel, hdrEnd, ok := openPrivatePEMAtStart(g.pending); ok {
			header := g.pending[:hdrEnd]
			rest := g.pending[hdrEnd:]
			g.pending = ""
			g.discardingPEM = true
			g.discardPEMNormName = normLabel
			g.discardTail = ""
			emitted += header + "\n[REDACTED]\n"
			emitted += g.pushWhileDiscardingPEM(rest)
			return emitted
		}
		// Flush oldest half on a UTF-8 boundary after scrubbing.
		flushCut := sliceUTF8Prefix(g.pending, len(g.pending)-maxStreamHoldBytes/2)
		if len(flushCut) > 0 {
			emitted += g.redactor.Redact(flushCut)
			g.pending = g.pending[len(flushCut):]
		}
	}
	return emitted
}

func (g *stepStreamGate) flush() string {
	if g.discardingPEM {
		g.discardingPEM = false
		g.discardPEMNormName = ""
		g.discardTail = ""
		g.pending = ""
		return "[REDACTED (truncated)]"
	}
	if g.pending == "" {
		return ""
	}
	out := g.redactor.Redact(g.pending)
	g.pending = ""
	return out
}

func (g *stepStreamGate) pushWhileDiscardingPEM(delta string) string {
	combined := g.discardTail + delta
	endStart, endHdrEnd := findMatchingPEMEnd(combined, 0, len(combined), g.discardPEMNormName)
	if endStart >= 0 {
		endHeader := combined[endStart:endHdrEnd]
		after := combined[endHdrEnd:]
		g.discardingPEM = false
		g.discardPEMNormName = ""
		g.discardTail = ""
		return endHeader + g.push(after)
	}
	// Keep last 96 bytes so a chunk-split "-----END ...-----" is always caught.
	if len(combined) > 96 {
		g.discardTail = combined[len(combined)-96:]
	} else {
		g.discardTail = combined
	}
	return ""
}

func openPrivatePEMAtStart(s string) (normLabel string, headerEnd int, ok bool) {
	rel := indexFoldASCII(s, "-----begin ")
	if rel != 0 {
		return "", 0, false
	}
	lbl, hdrEnd, hdrOK := parsePEMHeaderAt(s, 0, "begin ")
	if !hdrOK || !isPrivatePEMLabel(lbl) {
		return "", 0, false
	}
	return collapseUpperLabel(lbl), hdrEnd, true
}

func (g *stepStreamGate) computeSafeCut() int {
	s := g.pending
	if s == "" {
		return 0
	}
	// If ANSI escape sequences are present, evaluate structural holds against the
	// stripped view and hold from the earliest incomplete line or open block so
	// colored grep/diff highlights never leak mid-chunk secrets.
	if strings.IndexByte(s, '\x1b') >= 0 {
		clean := stripANSIForRedaction(s)
		if findUnclosedPrivatePEMStart(clean) >= 0 || findUnclosedPuTTYStart(clean) >= 0 {
			return 0
		}
		if findIncompletePEMHeaderTail(clean) >= 0 ||
			findStreamingTokenHoldStart(clean) >= 0 ||
			g.findSecretNeedlePrefixHold(clean) >= 0 ||
			hasIncompleteANSITail(s) {
			// Hold from two lines back to preserve wrapped ANSI-colored URLs.
			nl1 := strings.LastIndexByte(s, '\n')
			if nl1 <= 0 {
				return 0
			}
			nl2 := strings.LastIndexByte(s[:nl1], '\n')
			if nl2 < 0 {
				return 0
			}
			return nl2 + 1
		}
		return len(s)
	}
	cut := len(s)

	// 1. Hold any open private PEM block (-----BEGIN <PRIVATE>----- without -----END yet).
	if pemHold := findUnclosedPrivatePEMStart(s); pemHold >= 0 && pemHold < cut {
		cut = pemHold
	}

	// 2. Hold any open PuTTY private key block without Private-MAC: yet.
	if puttyHold := findUnclosedPuTTYStart(s); puttyHold >= 0 && puttyHold < cut {
		cut = puttyHold
	}

	// 3. Hold incomplete "-----BEGIN ..." header prefix at the tail of s.
	if hdrHold := findIncompletePEMHeaderTail(s); hdrHold >= 0 && hdrHold < cut {
		cut = hdrHold
	}

	// 4. Hold tail if it sits inside or right after a potentially wrapped URL,
	// OAuth token, key-value token field, Bearer header, or Age/PuTTY prefix.
	if tokHold := findStreamingTokenHoldStart(s); tokHold >= 0 && tokHold < cut {
		cut = tokHold
	}

	// 5. Hold tail bytes that could still complete an active SecretsDir needle.
	if secHold := g.findSecretNeedlePrefixHold(s); secHold >= 0 && secHold < cut {
		cut = secHold
	}

	// Align cut backward to a valid UTF-8 rune boundary.
	for cut > 0 && cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return cut
}

func findUnclosedPrivatePEMStart(s string) int {
	if !strings.Contains(s, "-----") {
		return -1
	}
	pos := 0
	for pos < len(s) {
		rel := indexFoldASCII(s[pos:], "-----begin ")
		if rel < 0 {
			return -1
		}
		beginIdx := pos + rel
		lbl, hdrEnd, ok := parsePEMHeaderAt(s, beginIdx, "begin ")
		if !ok || !isPrivatePEMLabel(lbl) {
			pos = beginIdx + 5
			continue
		}
		if skipLen, already := isAlreadyRedactedAfterPEMHeader(s[hdrEnd:]); already {
			pos = hdrEnd + skipLen
			continue
		}
		norm := collapseUpperLabel(lbl)
		if esc := detectEscapedNewline(s[hdrEnd:]); esc != "" {
			bound := findEscapedStringBound(s, hdrEnd)
			endStart, endHdrEnd := findMatchingPEMEnd(s, hdrEnd, bound, norm)
			if endStart >= 0 {
				pos = endHdrEnd
				continue
			}
			if bound < len(s) {
				// Escaped string already closed by quote or newline.
				pos = bound
				continue
			}
			return beginIdx
		}
		endStart, endHdrEnd := findMatchingPEMEnd(s, hdrEnd, len(s), norm)
		if endStart >= 0 {
			pos = endHdrEnd
			continue
		}
		return beginIdx
	}
	return -1
}

func findUnclosedPuTTYStart(s string) int {
	if !containsFoldASCII(s, "putty-user-key-file-") {
		return -1
	}
	pos := 0
	for pos < len(s) {
		rel := indexFoldASCII(s[pos:], "putty-user-key-file-")
		if rel < 0 {
			return -1
		}
		start := pos + rel
		macRel := indexFoldASCII(s[start:], "private-mac:")
		if macRel < 0 {
			return start
		}
		macPos := start + macRel
		if nl := strings.IndexByte(s[macPos:], '\n'); nl >= 0 {
			pos = macPos + nl + 1
			continue
		}
		return start
	}
	return -1
}

func findIncompletePEMHeaderTail(s string) int {
	// Check the current trailing line (up to 96 bytes) for an unfinished
	// "-----BEGIN <label>-----" prefix. Closing dashes that belong to an already
	// parsed "-----BEGIN ...-----" or "-----END ...-----" on the same line are
	// skipped so we never slice a completed END footer in half.
	lineStart := strings.LastIndexAny(s, "\r\n") + 1
	if len(s)-lineStart > 96 {
		lineStart = len(s) - 96
	}
	tail := s[lineStart:]
	if !strings.Contains(tail, "-") {
		return -1
	}

	pos := 0
	for pos < len(tail) {
		if tail[pos] != '-' {
			pos++
			continue
		}
		// Skip past any complete BEGIN or END header on this line, including its closing "-----".
		if _, hdrEnd, ok := parsePEMHeaderAt(tail, pos, "begin "); ok {
			pos = hdrEnd
			continue
		}
		if _, hdrEnd, ok := parsePEMHeaderAt(tail, pos, "end "); ok {
			pos = hdrEnd
			continue
		}
		cand := tail[pos:]
		const beginPfx = "-----begin "
		if len(cand) <= len(beginPfx) {
			if strings.EqualFold(cand, beginPfx[:len(cand)]) {
				return lineStart + pos
			}
		} else if strings.EqualFold(cand[:len(beginPfx)], beginPfx) {
			if !strings.ContainsAny(cand[len(beginPfx):], "\"'\\") && len(cand) < 80 {
				return lineStart + pos
			}
		}
		for pos < len(tail) && tail[pos] == '-' {
			pos++
		}
	}
	return -1
}

func findStreamingTokenHoldStart(s string) int {
	// Inspect from the start of the previous line so wrapped URLs/tokens stay
	// grouped across a line break until a non-continuation char or line arrives.
	lastNL := strings.LastIndexByte(s, '\n')
	if lastNL < 0 {
		return holdPointInSingleTailLine(s, 0)
	}
	prevLineStart := strings.LastIndexByte(s[:lastNL], '\n') + 1
	// Walk back through consecutive wrapped candidate lines (up to 4 lines).
	anchorLineStart := prevLineStart
	for steps := 0; steps < 4 && anchorLineStart > 0; steps++ {
		prevEnd := anchorLineStart - 1
		earlierStart := strings.LastIndexByte(s[:prevEnd], '\n') + 1
		earlierLine := strings.TrimSuffix(s[earlierStart:prevEnd], "\r")
		if len(earlierLine) >= 36 && lineEndsWithSecretOrURLCandidate(earlierLine) {
			anchorLineStart = earlierStart
		} else {
			break
		}
	}

	prevLine := strings.TrimSuffix(s[anchorLineStart:lastNL], "\r")
	curLine := s[lastNL+1:]

	if lineEndsWithSecretOrURLCandidate(prevLine) {
		// While curLine is still empty or a plausible single-token wrap continuation
		// without trailing whitespace, hold from the start of the candidate on prevLine!
		indent := countLeadingSpaces(curLine)
		if curLine == "" || (indent <= 4 && isPlausibleLiveContinuation(curLine[indent:])) {
			candStart := candidateStartInLine(prevLine)
			return anchorLineStart + candStart
		}
	}

	return holdPointInSingleTailLine(curLine, lastNL+1)
}

func isPlausibleLiveContinuation(cont string) bool {
	if cont == "" {
		return true
	}
	for i := 0; i < len(cont); i++ {
		c := cont[i]
		if c == ' ' || c == '\t' || c == '\n' {
			return false
		}
		if c == '\r' && i+1 == len(cont) {
			continue
		}
		if !isURLByte(c) && c != '"' && c != '\'' && c != ')' && c != '>' && c != '\\' {
			return false
		}
	}
	return true
}

func holdPointInSingleTailLine(line string, baseOffset int) int {
	if line == "" {
		return -1
	}
	// Check case-insensitive tail prefix of "AGE-SECRET-KEY-1", "PuTTY-User-Key-File-", or base64 "LS0tLS1CRUdJ".
	for _, kw := range []string{"age-secret-key-1", "putty-user-key-file-"} {
		maxP := min(len(kw)-1, len(line))
		for plen := maxP; plen >= 3; plen-- {
			if strings.EqualFold(line[len(line)-plen:], kw[:plen]) {
				return baseOffset + len(line) - plen
			}
		}
	}
	const b64Pfx = "LS0tLS1CRUdJ"
	for plen := min(len(b64Pfx)-1, len(line)); plen >= 3; plen-- {
		if line[len(line)-plen:] == b64Pfx[:plen] {
			return baseOffset + len(line) - plen
		}
	}
	if idx := strings.LastIndex(line, b64Pfx); idx >= 0 {
		return baseOffset + idx
	}
	if lineEndsWithSecretOrURLCandidate(line) {
		return baseOffset + candidateStartInLine(line)
	}
	// Hold partial or in-progress provider secret prefixes and JWT prefixes on
	// the active tail line so chunked streaming never emits leading bytes before
	// the full token arrives.
	if holdOff := findPartialSecretPrefixHoldInLine(line); holdOff >= 0 {
		return baseOffset + holdOff
	}
	return -1
}

var streamingSecretPrefixes = []string{
	"sk_live_", "sk_test_", "rk_live_", "rk_test_", "whsec_",
	"polar_oat_", "polar_",
	"sk-ant-", "sk-or-v1-", "sk-proj-", "sk-",
	"AKIA", "ASIA",
	"ghp_", "ghs_", "gho_", "ghu_", "ghr_", "github_pat_",
	"rpt_", "repose_tok_",
	"xoxb-", "xoxa-", "xoxp-", "xoxr-", "xoxs-",
	"AIza",
	"eyJ",
	"ya29.", "4/0A", "1//0",
}

func tailSubTokenStart(tok string) int {
	for i := len(tok) - 1; i >= 0; i-- {
		switch tok[i] {
		case '=', '"', '\'', '`', ':', '(', '[', '{', ',', ';', '<', '>', '!', '|', ')', ']', '}', '?', '&', '#':
			return i + 1
		}
	}
	return 0
}

func isStreamingSecretPrefixCandidate(sub string) bool {
	if sub == "" {
		return false
	}
	for _, p := range streamingSecretPrefixes {
		if len(sub) < len(p) {
			if strings.HasPrefix(p, sub) {
				return true
			}
		} else if strings.HasPrefix(sub, p) {
			return true
		}
	}
	return false
}

func findPartialSecretPrefixHoldInLine(line string) int {
	trimmedCR := strings.TrimSuffix(line, "\r")
	if trimmedCR == "" {
		return -1
	}
	lastByte := trimmedCR[len(trimmedCR)-1]
	if lastByte == ' ' || lastByte == '\t' {
		return -1
	}
	lastWS := strings.LastIndexAny(trimmedCR, " \t")
	tokStart := lastWS + 1
	tok := trimmedCR[tokStart:]
	subOff := tailSubTokenStart(tok)
	sub := tok[subOff:]
	if isStreamingSecretPrefixCandidate(sub) {
		return tokStart + subOff
	}
	if slash := strings.LastIndexByte(sub, '/'); slash >= 0 && slash+1 < len(sub) {
		afterSlash := sub[slash+1:]
		if isStreamingSecretPrefixCandidate(afterSlash) {
			return tokStart + subOff + slash + 1
		}
	}
	return -1
}

func lineEndsWithSecretOrURLCandidate(line string) bool {
	trimmedCR := strings.TrimSuffix(line, "\r")
	if trimmedCR == "" {
		return false
	}
	lastByte := trimmedCR[len(trimmedCR)-1]
	if lastByte == ' ' || lastByte == '\t' {
		// Might still be right after "Bearer " or `"access_token": `
		low := strings.ToLower(strings.TrimRight(trimmedCR, " \t\"'"))
		return strings.HasSuffix(low, "bearer") ||
			strings.HasSuffix(low, "access_token:") || strings.HasSuffix(low, "access_token\":") || strings.HasSuffix(low, "access_token':") || strings.HasSuffix(low, "access_token=") ||
			strings.HasSuffix(low, "refresh_token:") || strings.HasSuffix(low, "refresh_token\":") || strings.HasSuffix(low, "refresh_token':") || strings.HasSuffix(low, "refresh_token=") ||
			strings.HasSuffix(low, "id_token:") || strings.HasSuffix(low, "id_token\":") || strings.HasSuffix(low, "id_token':") || strings.HasSuffix(low, "id_token=") ||
			strings.HasSuffix(low, "client_secret:") || strings.HasSuffix(low, "client_secret\":") || strings.HasSuffix(low, "client_secret':") || strings.HasSuffix(low, "client_secret=") ||
			strings.HasSuffix(low, "authorization_code:") || strings.HasSuffix(low, "authorization_code\":") ||
			strings.HasSuffix(low, "device_code:") || strings.HasSuffix(low, "device_code\":")
	}

	// Check open KV secret field or Bearer header near end of line.
	if containsFoldASCII(trimmedCR, "bearer ") ||
		containsFoldASCII(trimmedCR, "_token") ||
		containsFoldASCII(trimmedCR, "client_secret") ||
		containsFoldASCII(trimmedCR, "authorization_code") ||
		containsFoldASCII(trimmedCR, "device_code") ||
		containsFoldASCII(trimmedCR, "oauth_") ||
		containsFoldASCII(trimmedCR, "age-secret-key-1") {
		return true
	}

	// Check trailing non-whitespace token on the line.
	lastWS := strings.LastIndexAny(trimmedCR, " \t")
	tok := trimmedCR[lastWS+1:]
	if tok == "" {
		return false
	}
	if strings.Contains(tok, "://") ||
		strings.ContainsAny(tok, "?&#=") ||
		strings.HasPrefix(tok, "/") && (containsFoldASCII(tok, "callback") || containsFoldASCII(tok, "oauth") || containsFoldASCII(tok, "auth")) ||
		containsFoldASCII(tok, "localhost:") || strings.Contains(tok, "127.0.0.1:") || strings.Contains(tok, "[::1]:") ||
		containsProviderTokenMarker(tok) {
		return true
	}
	// Incomplete URL scheme at tail (e.g. "http", "https:", "https:/", "cursor:").
	if len(tok) <= 16 && (strings.HasSuffix(tok, ":") || strings.HasSuffix(tok, ":/") ||
		strings.EqualFold(tok, "http") || strings.EqualFold(tok, "https")) {
		return true
	}
	// Long base64url run (>= 16 chars) at EOL could become a Claude code#state token or wrapped token.
	if len(tok) >= 16 && isBase64URLOrHashRun(strings.Trim(tok, `"'\`)) {
		return true
	}
	return false
}

func candidateStartInLine(line string) int {
	trimmedCR := strings.TrimSuffix(line, "\r")
	// Hold from earliest match among URL start, KV secret key, Bearer header, Age key, or last whitespace token.
	best := len(trimmedCR)
	if uStart, _, openDelim, ok, _ := findCandidateURLOnLine(trimmedCR); ok {
		if openDelim != 0 && uStart > 0 {
			uStart--
		}
		if uStart < best {
			best = uStart
		}
	}
	for _, kw := range []string{
		"authorization", "access_token", "refresh_token", "id_token",
		"client_secret", "authorization_code", "device_code",
		"oauth_token", "oauth_verifier", "age-secret-key-1",
	} {
		if idx := indexFoldASCII(trimmedCR, kw); idx >= 0 && idx < best {
			best = idx
		}
	}
	lastWS := strings.LastIndexAny(trimmedCR, " \t")
	if lastWS+1 < best {
		best = lastWS + 1
	}
	return best
}

func hasIncompleteANSITail(s string) bool {
	esc := strings.LastIndexByte(s, '\x1b')
	if esc < 0 || len(s)-esc > 48 {
		return false
	}
	tail := s[esc:]
	if len(tail) == 1 {
		return true
	}
	switch tail[1] {
	case '[':
		for i := 2; i < len(tail); i++ {
			if tail[i] >= 0x40 && tail[i] <= 0x7e {
				return false
			}
		}
		return true
	case ']':
		return !strings.Contains(tail[2:], "\x07") && !strings.Contains(tail[2:], "\x1b\\")
	default:
		return false
	}
}

func (g *stepStreamGate) findSecretNeedlePrefixHold(s string) int {
	if g.redactor == nil || g.redactor.secretsDir == "" {
		return -1
	}
	g.redactor.refreshSecretsIfDue(false)
	ps := g.redactor.prefixes.Load()
	if ps == nil || ps.maxLen == 0 {
		return -1
	}
	// Hold from the earliest tail suffix s[i:] that is a strict proper prefix of
	// any registered secret needle, so even 1-byte streaming never emits the
	// leading bytes of a secret before the rest of the needle arrives.
	start := max(0, len(s)-(ps.maxLen-1))
	for i := start; i < len(s); i++ {
		suffix := s[i:]
		for _, n := range ps.needles {
			if len(suffix) < len(n) && strings.HasPrefix(n, suffix) {
				return i
			}
		}
	}
	return -1
}
