package workspace

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	defaultThreadSearchLimit   = 25
	maxThreadSearchLimit       = 100
	maxThreadSearchQueryLen    = 256
	maxSnippetsPerThread       = 3
	maxMatchesCountedPerField  = 200
	maxMatchesCountedPerThread = 500
	searchSnippetContextRunes  = 56
	searchSnippetMaxRunes      = 150
)

// ErrInvalidSearchQuery is returned when a caller supplies malformed search
// parameters such as an invalid regular expression.
var ErrInvalidSearchQuery = errors.New("invalid search query")

// SearchMatcher executes a compiled literal or RE2 regex query over UTF-8 text.
// All regex compilation uses Go's linear-time RE2 engine so untrusted patterns
// cannot cause catastrophic backtracking.
type SearchMatcher struct {
	raw           string
	caseSensitive bool
	wholeWord     bool
	useRegex      bool
	re            *regexp.Regexp
	needle        string // lowercased when !caseSensitive (literal fast path)
}

func NormalizeSearchScope(raw string) ThreadSearchScope {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(SearchScopePrompts), "prompt", "user":
		return SearchScopePrompts
	case string(SearchScopeReplies), "reply", "assistant":
		return SearchScopeReplies
	case string(SearchScopeTools), "tool", "steps":
		return SearchScopeTools
	default:
		return SearchScopeAll
	}
}

func CompileSearchMatcher(query string, caseSensitive, wholeWord, useRegex bool) (*SearchMatcher, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if len(q) > maxThreadSearchQueryLen {
		return nil, fmt.Errorf("%w: query exceeds %d bytes", ErrInvalidSearchQuery, maxThreadSearchQueryLen)
	}
	m := &SearchMatcher{
		raw:           q,
		caseSensitive: caseSensitive,
		wholeWord:     wholeWord,
		useRegex:      useRegex,
	}
	if useRegex || wholeWord {
		pattern := q
		if !useRegex {
			pattern = regexp.QuoteMeta(q)
		}
		if wholeWord {
			pattern = `\b(?:` + pattern + `)\b`
		}
		if !caseSensitive {
			pattern = `(?i)` + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidSearchQuery, err)
		}
		m.re = re
		return m, nil
	}
	if caseSensitive {
		m.needle = q
	} else {
		m.needle = strings.ToLower(q)
	}
	return m, nil
}

// fileNeedle returns the lowercase text that a thread's JSON file holds when
// one of its fields matches, or "" when the file cannot tell: a regular
// expression, or characters that JSON writes in another way.
func (m *SearchMatcher) fileNeedle() string {
	if m == nil || m.useRegex {
		return ""
	}
	for _, c := range []byte(m.raw) {
		if c < ' ' || c > '~' || strings.IndexByte(`"\\<>&`, c) >= 0 {
			return ""
		}
	}
	return strings.ToLower(m.raw)
}

// FindAll returns [startByte, endByte] match spans in text, capped at limit.
func (m *SearchMatcher) FindAll(text string, limit int) [][2]int {
	if m == nil || text == "" || limit <= 0 {
		return nil
	}
	if m.re != nil {
		// Use FindAllStringIndex on the full text so ^ / \b anchors preserve
		// true string boundaries and RE2 advances past zero-width matches natively.
		raw := m.re.FindAllStringIndex(text, limit*2)
		out := make([][2]int, 0, min(len(raw), limit))
		for _, loc := range raw {
			if loc[1] <= loc[0] {
				continue
			}
			out = append(out, [2]int{loc[0], loc[1]})
			if len(out) >= limit {
				break
			}
		}
		return out
	}

	// Literal substring fast path.
	hay := text
	if !m.caseSensitive {
		hay = strings.ToLower(text)
	}
	needle := m.needle
	if needle == "" {
		return nil
	}
	// Note: strings.ToLower can rarely change UTF-8 byte lengths for exotic Unicode
	// (e.g. Turkish İ U+0130). When lengths match (99.99% of inputs), byte offsets
	// map directly; otherwise fall back to regexp for exact original byte spans.
	if len(hay) != len(text) {
		re, err := regexp.Compile(`(?i)` + regexp.QuoteMeta(m.raw))
		if err != nil {
			return nil
		}
		rawLocs := re.FindAllStringIndex(text, limit)
		out := make([][2]int, 0, len(rawLocs))
		for _, loc := range rawLocs {
			if loc[1] > loc[0] {
				out = append(out, [2]int{loc[0], loc[1]})
			}
		}
		return out
	}

	out := make([][2]int, 0, min(limit, 8))
	pos := 0
	for pos <= len(hay)-len(needle) && len(out) < limit {
		idx := strings.Index(hay[pos:], needle)
		if idx < 0 {
			break
		}
		start := pos + idx
		end := start + len(needle)
		out = append(out, [2]int{start, end})
		pos = end
	}
	return out
}

// utf16CodeUnitLen returns the JavaScript string length (UTF-16 code units)
// of s so match_start and match_end align with JS String.prototype.slice.
func utf16CodeUnitLen(s string) int {
	n := 0
	for _, r := range s {
		if r1, _ := utf16.EncodeRune(r); r1 != unicode.ReplacementChar {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// buildSearchSnippet extracts a clean single-line excerpt around text[start:end]
// and returns (snippet, matchStartUTF16, matchEndUTF16).
func buildSearchSnippet(text string, startByte, endByte int) (string, int, int) {
	if startByte < 0 {
		startByte = 0
	}
	if endByte > len(text) {
		endByte = len(text)
	}
	if endByte < startByte {
		endByte = startByte
	}

	// Walk back searchSnippetContextRunes runes from startByte.
	winStart := startByte
	for walked := 0; walked < searchSnippetContextRunes && winStart > 0; walked++ {
		_, sz := utf8.DecodeLastRuneInString(text[:winStart])
		if sz <= 0 {
			break
		}
		winStart -= sz
	}
	// Snap window start forward to a clean word boundary if close.
	prefixEllipsis := winStart > 0
	if prefixEllipsis {
		if spaceRel := strings.IndexAny(text[winStart:startByte], " \t\r\n"); spaceRel >= 0 && spaceRel < 16 {
			winStart += spaceRel + 1
		}
	}

	// Walk forward from endByte up to searchSnippetMaxRunes total runes.
	winEnd := endByte
	matchRunes := utf8.RuneCountInString(text[winStart:winEnd])
	remaining := searchSnippetMaxRunes - matchRunes
	if remaining < 24 {
		remaining = 24
	}
	for walked := 0; walked < remaining && winEnd < len(text); walked++ {
		_, sz := utf8.DecodeRuneInString(text[winEnd:])
		if sz <= 0 {
			break
		}
		winEnd += sz
	}
	suffixEllipsis := winEnd < len(text)
	if suffixEllipsis {
		if spaceRel := strings.LastIndexAny(text[endByte:winEnd], " \t\r\n"); spaceRel > 0 && (winEnd-(endByte+spaceRel)) < 16 {
			winEnd = endByte + spaceRel
		}
	}

	// Normalize internal whitespace runs into single spaces while tracking the
	// exact match boundaries.
	var sb strings.Builder
	if prefixEllipsis {
		sb.WriteString("…")
	}
	writeCollapsed := func(seg string, trimLeading, trimTrailing bool) {
		if trimLeading {
			seg = strings.TrimLeftFunc(seg, unicode.IsSpace)
		}
		if trimTrailing {
			seg = strings.TrimRightFunc(seg, unicode.IsSpace)
		}
		inSpace := false
		for _, r := range seg {
			if unicode.IsSpace(r) {
				if !inSpace {
					sb.WriteByte(' ')
					inSpace = true
				}
				continue
			}
			inSpace = false
			sb.WriteRune(r)
		}
	}

	before := text[winStart:startByte]
	matched := text[startByte:endByte]
	after := text[endByte:winEnd]

	writeCollapsed(before, true, false)
	matchStartUTF16 := utf16CodeUnitLen(sb.String())
	writeCollapsed(matched, false, false)
	matchEndUTF16 := utf16CodeUnitLen(sb.String())
	writeCollapsed(after, false, true)
	if suffixEllipsis {
		sb.WriteString("…")
	}
	return sb.String(), matchStartUTF16, matchEndUTF16
}

// SearchThreadDetail scans a single thread detail against matcher and scope.
func SearchThreadDetail(td ThreadDetail, matcher *SearchMatcher, scope ThreadSearchScope) (ThreadSearchResult, bool) {
	return SearchThreadDetailWith(td, matcher, ThreadSearchOptions{Scope: scope})
}

// SearchThreadDetailWith is SearchThreadDetail with the options that change
// what a result holds: with NoSnippets it is the first match, without its
// text, and every scope but tools leaves tool output alone.
func SearchThreadDetailWith(td ThreadDetail, matcher *SearchMatcher, opts ThreadSearchOptions) (ThreadSearchResult, bool) {
	if matcher == nil {
		return ThreadSearchResult{}, false
	}
	scope := NormalizeSearchScope(string(opts.Scope))
	if opts.NoSnippets && scope != SearchScopeTools {
		return SearchThreadProse(BuildThreadProse(td, nil, 0), matcher, scope)
	}

	res := ThreadSearchResult{
		Thread:  td.ThreadSummary,
		Matches: make([]ThreadSearchMatch, 0, maxSnippetsPerThread),
	}

	addFieldMatches := func(turnID string, turnIdx int, source, stepID, stepKind, stepLabel, text string) {
		if text == "" || res.MatchCount >= maxMatchesCountedPerThread || (opts.NoSnippets && res.MatchCount > 0) {
			return
		}
		budget := min(maxMatchesCountedPerField, maxMatchesCountedPerThread-res.MatchCount)
		locs := matcher.FindAll(text, budget)
		if len(locs) == 0 {
			return
		}
		res.MatchCount += len(locs)
		if source == "title" {
			res.TitleMatch = true
		}
		if opts.NoSnippets {
			res.MatchCount = 1
			res.Matches = append(res.Matches, ThreadSearchMatch{TurnID: turnID, TurnIdx: turnIdx, Source: source, StepID: stepID, StepKind: stepKind, StepLabel: stepLabel})
			return
		}
		if len(res.Matches) < maxSnippetsPerThread {
			snippet, ms, me := buildSearchSnippet(text, locs[0][0], locs[0][1])
			res.Matches = append(res.Matches, ThreadSearchMatch{
				TurnID:     turnID,
				TurnIdx:    turnIdx,
				Source:     source,
				StepID:     stepID,
				StepKind:   stepKind,
				StepLabel:  stepLabel,
				Snippet:    snippet,
				MatchStart: ms,
				MatchEnd:   me,
			})
		}
	}

	var scanStep func(turnID string, turnIdx int, st ToolStep)
	scanStep = func(turnID string, turnIdx int, st ToolStep) {
		stepLabel := strings.TrimSpace(st.Label)
		if stepLabel == "" {
			stepLabel = strings.TrimSpace(st.FilePath)
		}
		if stepLabel == "" {
			stepLabel = st.Kind
		}
		fields := []string{
			st.Label,
			st.FilePath,
			st.Command,
			st.Summary,
			st.Detail,
			st.Output,
			st.ErrorMsg,
			st.OldString,
			st.NewString,
		}
		if c := st.Compaction; c != nil {
			// What its row shows, as compactionSearchFields does on the page.
			fields = []string{st.Label}
			switch c.State {
			case CompactionFailed:
				fields = append(fields, c.Error)
			case CompactionDone:
				fields = append(fields, c.Focus, c.Summary)
			}
		}
		for _, f := range fields {
			if f != "" {
				addFieldMatches(turnID, turnIdx, "tool", st.ID, st.Kind, stepLabel, f)
			}
		}
		for _, sub := range st.Substeps {
			scanStep(turnID, turnIdx, sub)
		}
	}

	// Title match (included when searching all scopes).
	if scope == SearchScopeAll && td.Title != "" {
		addFieldMatches("", -1, "title", "", "", "", td.Title)
	}

	// Trigger origin metadata (included in all / tools).
	if td.TriggerOrigin != nil && (scope == SearchScopeAll || scope == SearchScopeTools) {
		if td.TriggerOrigin.TriggerName != "" {
			addFieldMatches("", -1, "system", "", "", "", td.TriggerOrigin.TriggerName)
		}
		if td.TriggerOrigin.PayloadPreview != "" {
			addFieldMatches("", -1, "system", "", "", "", td.TriggerOrigin.PayloadPreview)
		}
	}

	for i, turn := range td.Turns {
		turnIdx := turn.Index
		if turnIdx == 0 && i > 0 {
			turnIdx = i
		}
		// The compaction's row stands for the command and the note.
		hasRow := isManualCompactionTurn(turn) && lastCompactionStep(&turn) != nil
		if scope == SearchScopeAll || scope == SearchScopePrompts {
			if turn.Prompt != "" && !hasRow {
				addFieldMatches(turn.ID, turnIdx, "prompt", "", "", "", turn.Prompt)
			}
		}
		if scope == SearchScopeAll || scope == SearchScopeReplies {
			hasTextBlock := false
			for _, blk := range turn.Blocks {
				if blk.Kind == "text" && blk.Text != "" {
					hasTextBlock = true
					addFieldMatches(turn.ID, turnIdx, "reply", "", "", "", blk.Text)
				}
			}
			if !hasTextBlock && turn.AssistantMD != "" {
				addFieldMatches(turn.ID, turnIdx, "reply", "", "", "", turn.AssistantMD)
			}
		}
		if scope == SearchScopeAll || scope == SearchScopeTools {
			for _, st := range turn.Steps {
				scanStep(turn.ID, turnIdx, st)
			}
			for _, ap := range turnApprovalList(turn) {
				if ap.Command != "" {
					addFieldMatches(turn.ID, turnIdx, "tool", "", "approval", "Approval", ap.Command)
				}
				if ap.Reason != "" {
					addFieldMatches(turn.ID, turnIdx, "tool", "", "approval", "Approval", ap.Reason)
				}
			}
		}
		if scope == SearchScopeAll && turn.SystemNote != "" && !hasRow {
			addFieldMatches(turn.ID, turnIdx, "system", "", "", "", turn.SystemNote)
		}
	}

	if res.MatchCount == 0 {
		return ThreadSearchResult{}, false
	}
	return res, true
}

// sortThreadSearchResults ranks title matches first, then open threads over
// settled ones, then recency, then match count.
func sortThreadSearchResults(matches []ThreadSearchResult) {
	sort.Slice(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if a.TitleMatch != b.TitleMatch {
			return a.TitleMatch
		}
		if a.Thread.Settled != b.Thread.Settled {
			return !a.Thread.Settled
		}
		if a.Thread.UpdatedAt != b.Thread.UpdatedAt {
			return a.Thread.UpdatedAt > b.Thread.UpdatedAt
		}
		if a.MatchCount != b.MatchCount {
			return a.MatchCount > b.MatchCount
		}
		return a.Thread.ID < b.Thread.ID
	})
}

// SearchThreadDetails executes a ranked full-text search over a slice of ThreadDetails.
func SearchThreadDetails(ctx context.Context, details []ThreadDetail, query string, opts ThreadSearchOptions) (ThreadSearchResponse, error) {
	q := strings.TrimSpace(query)
	resp := ThreadSearchResponse{
		Query:   q,
		Results: []ThreadSearchResult{},
	}
	if q == "" {
		return resp, nil
	}
	matcher, err := CompileSearchMatcher(q, opts.CaseSensitive, opts.WholeWord, opts.Regex)
	if err != nil {
		return resp, err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultThreadSearchLimit
	}
	if limit > maxThreadSearchLimit {
		limit = maxThreadSearchLimit
	}

	matches := make([]ThreadSearchResult, 0, min(len(details), limit))
	totalMatches := 0
	for _, td := range details {
		if ctx != nil && ctx.Err() != nil {
			return resp, ctx.Err()
		}
		if r, ok := SearchThreadDetailWith(td, matcher, opts); ok {
			matches = append(matches, r)
			totalMatches += r.MatchCount
		}
	}

	sortThreadSearchResults(matches)

	resp.TotalThreads = len(matches)
	resp.TotalMatches = totalMatches
	if len(matches) > limit {
		matches = matches[:limit]
	}
	resp.Results = matches
	return resp, nil
}

// SearchThreads performs a full-text search across all Workspace-owned threads
// for machine (both in-memory managed threads and persisted per-thread JSON files)
// without loading cold persisted threads into r.managed memory.
func (r *ThreadRunner) SearchThreads(ctx context.Context, machine, query string, opts ThreadSearchOptions) (ThreadSearchResponse, error) {
	q := strings.TrimSpace(query)
	resp := ThreadSearchResponse{
		Query:   q,
		Results: []ThreadSearchResult{},
	}
	if q == "" {
		return resp, nil
	}
	matcher, err := CompileSearchMatcher(q, opts.CaseSensitive, opts.WholeWord, opts.Regex)
	if err != nil {
		return resp, err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultThreadSearchLimit
	}
	if limit > maxThreadSearchLimit {
		limit = maxThreadSearchLimit
	}
	if scope := NormalizeSearchScope(string(opts.Scope)); opts.NoSnippets && scope != SearchScopeTools {
		matches, total, complete, err := r.searchProse(ctx, machine, matcher, scope)
		if err != nil {
			return resp, err
		}
		sortThreadSearchResults(matches)
		resp.TotalThreads, resp.TotalMatches, resp.IndexReady = len(matches), total, &complete
		resp.Results = append(resp.Results, matches[:min(len(matches), limit)]...)
		return resp, nil
	}

	type coldTarget struct {
		id      string
		machine string
	}

	r.mu.Lock()
	inMem := make([]ThreadDetail, 0, len(r.managed))
	seen := make(map[string]bool, len(r.managed))
	for k, td := range r.managed {
		if r.deleted[k] {
			continue
		}
		if machine != "" && td.Machine != machine {
			continue
		}
		seen[k] = true
		inMem = append(inMem, cloneThreadDetail(td))
	}
	cold := make([]coldTarget, 0, len(r.persistedIndex))
	for k, sum := range r.persistedIndex {
		if r.deleted[k] || seen[k] {
			continue
		}
		if machine != "" && sum.Machine != machine {
			continue
		}
		cold = append(cold, coldTarget{id: sum.ID, machine: sum.Machine})
	}
	store := r.store
	redactor := r.redactor
	r.mu.Unlock()

	matches := make([]ThreadSearchResult, 0, min(len(inMem)+len(cold), limit))
	totalMatches := 0

	for _, td := range inMem {
		if ctx != nil && ctx.Err() != nil {
			return resp, ctx.Err()
		}
		for i := range td.Turns {
			td.Turns[i] = redactor.ScrubTurn(td.Turns[i], !td.Turns[i].Streaming)
		}
		if res, ok := SearchThreadDetailWith(td, matcher, opts); ok {
			matches = append(matches, res)
			totalMatches += res.MatchCount
		}
	}

	if store != nil {
		needle := matcher.fileNeedle()
		for _, ct := range cold {
			if ctx != nil && ctx.Err() != nil {
				return resp, ctx.Err()
			}
			if !r.fleet.IsLocal(ct.machine) {
				continue
			}
			if needle != "" && !store.mayHold(ct.id, needle) {
				continue
			}
			rec, ok := store.LoadThread(ct.id, ct.machine)
			if !ok {
				continue
			}
			for i := range rec.Detail.Turns {
				rec.Detail.Turns[i] = redactor.ScrubTurn(rec.Detail.Turns[i], true)
			}
			if res, matched := SearchThreadDetailWith(rec.Detail, matcher, opts); matched {
				matches = append(matches, res)
				totalMatches += res.MatchCount
			}
		}
	}

	sortThreadSearchResults(matches)

	resp.TotalThreads = len(matches)
	resp.TotalMatches = totalMatches
	if len(matches) > limit {
		matches = matches[:limit]
	}
	resp.Results = matches
	return resp, nil
}
