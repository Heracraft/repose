package desktopd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/cli"
	"github.com/heracraft/repose/internal/workspace"
)

const (
	desktopSearchDefaultLimit   = 25
	desktopSearchMaxLimit       = 100
	desktopSearchMaxConcurrency = 6
	desktopSearchLiveTimeout    = 8 * time.Second

	// desktopSearchFastLiveTimeout bounds one machine's answer to a search
	// without snippets, which runs as the person types. The machine answers
	// from memory in 1 to 14 ms, or within its proseColdBudget (1.2 s) while it
	// still reads its threads; the rest is the network. A machine that takes
	// longer counts as unanswered and the local archive answers for it.
	desktopSearchFastLiveTimeout = 2500 * time.Millisecond

	// desktopDigestLiveTimeout bounds one machine's digests, which it makes
	// under the same proseColdBudget.
	desktopDigestLiveTimeout = 2500 * time.Millisecond

	// desktopFindLiveTimeout bounds a find across the machines it is tried on:
	// the machine's finderLLMTimeout (4.5 s) and the network. Past it the
	// threads are ranked here.
	desktopFindLiveTimeout = 7 * time.Second
)

func parseDesktopSearchParams(r *http.Request) (string, workspace.ThreadSearchOptions, string, error) {
	q := r.URL.Query()
	query := strings.TrimSpace(q.Get("q"))
	limit := desktopSearchDefaultLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 {
			limit = min(n, desktopSearchMaxLimit)
		}
	}
	parseBool := func(raw string) bool {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "1", "true", "yes", "on":
			return true
		default:
			return false
		}
	}
	opts := workspace.ThreadSearchOptions{
		Scope:         workspace.NormalizeSearchScope(q.Get("scope")),
		CaseSensitive: parseBool(q.Get("case")),
		WholeWord:     parseBool(q.Get("word")),
		Regex:         parseBool(q.Get("regex")),
		Limit:         limit,
		NoSnippets:    strings.TrimSpace(q.Get("snippets")) == "0",
	}
	machineFilter := strings.TrimSpace(q.Get("machine"))
	if query != "" {
		if _, err := workspace.CompileSearchMatcher(query, opts.CaseSensitive, opts.WholeWord, opts.Regex); err != nil {
			return "", opts, machineFilter, err
		}
	}
	return query, opts, machineFilter, nil
}

func buildGuestSearchQuery(query string, opts workspace.ThreadSearchOptions) string {
	v := url.Values{}
	v.Set("q", query)
	if opts.Scope != "" && opts.Scope != workspace.SearchScopeAll {
		v.Set("scope", string(opts.Scope))
	}
	if opts.CaseSensitive {
		v.Set("case", "1")
	}
	if opts.WholeWord {
		v.Set("word", "1")
	}
	if opts.Regex {
		v.Set("regex", "1")
	}
	if opts.Limit > 0 {
		v.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.NoSnippets {
		v.Set("snippets", "0")
	}
	return v.Encode()
}

func classifyDesktopMachineState(m DesktopMachine) (awake bool, restingState string) {
	if m.State == "destroyed" {
		return false, ""
	}
	if m.State == "running" {
		if m.Resting == nil {
			return true, ""
		}
		if m.Resting.Tier == "frozen" {
			return false, "frozen"
		}
		return false, "paused"
	}
	if m.State == "stopped" {
		return false, "stopped"
	}
	return false, ""
}

func sortDesktopSearchResults(results []workspace.ThreadSearchResult) {
	sort.Slice(results, func(i, j int) bool {
		a, b := results[i], results[j]
		if a.TitleMatch != b.TitleMatch {
			return a.TitleMatch
		}
		if a.Cached != b.Cached {
			return !a.Cached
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
		if a.Thread.Machine != b.Thread.Machine {
			return a.Thread.Machine < b.Thread.Machine
		}
		return a.Thread.ID < b.Thread.ID
	})
}

// ---------- Cloud Backend Search & Archive ----------

func (c *cloudBackend) SearchThreads(w http.ResponseWriter, r *http.Request) {
	query, opts, machineFilter, err := parseDesktopSearchParams(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if query == "" {
		writeJSON(w, http.StatusOK, workspace.ThreadSearchResponse{
			Query:   "",
			Results: []workspace.ThreadSearchResult{},
		})
		return
	}

	fleet, err := c.fleetWithForce(r.Context(), false)
	if err != nil {
		writeHTTPError(w, err)
		return
	}

	awake, restingStates := fleetByRest(fleet, machineFilter)

	// Query every awake running machine live (bounded concurrency 6, never dropping >6).
	type liveOutcome struct {
		slug       string
		resp       workspace.ThreadSearchResponse
		statusCode int
		err        error
	}
	liveOutcomes := make([]liveOutcome, len(awake))
	if len(awake) > 0 {
		rawQuery := buildGuestSearchQuery(query, opts)
		timeout := desktopSearchLiveTimeout
		if opts.NoSnippets {
			timeout = desktopSearchFastLiveTimeout
		}
		sem := make(chan struct{}, desktopSearchMaxConcurrency)
		var wg sync.WaitGroup
		for i, m := range awake {
			wg.Add(1)
			go func(idx int, dm DesktopMachine) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				qCtx, cancel := context.WithTimeout(r.Context(), timeout)
				defer cancel()
				var resp workspace.ThreadSearchResponse
				statusCode, qerr := c.guestJSON(qCtx, dm.Slug, http.MethodGet, "threads/search", rawQuery, nil, &resp)
				liveOutcomes[idx] = liveOutcome{
					slug:       dm.Slug,
					resp:       resp,
					statusCode: statusCode,
					err:        qerr,
				}
			}(i, m)
		}
		wg.Wait()
	}

	mergedByKey := make(map[string]workspace.ThreadSearchResult)
	totalThreads := 0
	totalMatches := 0
	indexReady := true
	var answered, unanswered []string
	var firstInvalidMsg string
	for _, lo := range liveOutcomes {
		if lo.err != nil {
			if lo.statusCode == http.StatusBadRequest {
				if firstInvalidMsg == "" {
					firstInvalidMsg = lo.err.Error()
				}
				continue
			}
			unanswered = append(unanswered, lo.slug)
			continue
		}
		answered = append(answered, lo.slug)
		if lo.resp.IndexReady != nil && !*lo.resp.IndexReady {
			indexReady = false
		}
		totalThreads += lo.resp.TotalThreads
		totalMatches += lo.resp.TotalMatches
		for _, hit := range lo.resp.Results {
			if hit.Thread.Machine == "" {
				hit.Thread.Machine = lo.slug
			}
			hit.MachineState = "running"
			mergedByKey[archiveKey(hit.Thread.Machine, hit.Thread.ID)] = hit
		}
	}

	// Search resting/stopped machines AND any unanswered running machines from the local bbolt archive.
	archiveStates := make(map[string]string, len(restingStates)+len(unanswered))
	for slug, st := range restingStates {
		archiveStates[slug] = st
	}
	for _, slug := range unanswered {
		if _, exists := archiveStates[slug]; !exists {
			archiveStates[slug] = "running"
		}
	}

	archived, aerr := c.archive.Search(r.Context(), query, opts, archiveStates)
	if aerr != nil && errors.Is(aerr, workspace.ErrInvalidSearchQuery) {
		writeError(w, http.StatusBadRequest, "invalid_argument", aerr.Error(), nil)
		return
	}

	// Done threads a running machine dropped at its cap are only here.
	pruned, _ := c.archive.SearchPruned(r.Context(), query, opts, answered)

	for _, hit := range append(archived.Results, pruned.Results...) {
		key := archiveKey(hit.Thread.Machine, hit.Thread.ID)
		if _, exists := mergedByKey[key]; !exists {
			mergedByKey[key] = hit
			totalThreads++
			totalMatches += hit.MatchCount
		}
	}

	if len(mergedByKey) == 0 && firstInvalidMsg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", firstInvalidMsg, nil)
		return
	}

	restingSearched := 0
	var uncachedResting []string
	for slug := range restingStates {
		if _, ok := archived.CoveredMachines[slug]; ok {
			restingSearched++
		} else {
			uncachedResting = append(uncachedResting, slug)
		}
	}
	sort.Strings(uncachedResting)
	restingTotal := len(restingStates)
	restingUncached := len(uncachedResting)

	results := make([]workspace.ThreadSearchResult, 0, len(mergedByKey))
	for _, r := range mergedByKey {
		results = append(results, r)
	}
	sortDesktopSearchResults(results)
	if opts.Limit > 0 && len(results) > opts.Limit {
		results = results[:opts.Limit]
	}

	out := workspace.ThreadSearchResponse{
		Query:                   query,
		TotalThreads:            totalThreads,
		TotalMatches:            totalMatches,
		Results:                 results,
		RestingSearched:         restingSearched,
		RestingUncached:         restingUncached,
		RestingTotal:            restingTotal,
		UnansweredMachines:      unanswered,
		UncachedRestingMachines: uncachedResting,
	}
	if opts.NoSnippets {
		out.IndexReady = &indexReady
	}
	writeJSON(w, http.StatusOK, out)
}

// guestJSON calls one route of a running machine's Workspace and decodes the
// answer. It never wakes a machine and never opens a tunnel. body is sent as
// JSON when it is not nil.
func (c *cloudBackend) guestJSON(ctx context.Context, slug, method, route, rawQuery string, body []byte, out any) (int, error) {
	p, _, err := c.resolveProjectCached(ctx, slug)
	if err != nil {
		return http.StatusNotFound, err
	}
	if p.State != "running" || p.Resting != nil {
		return http.StatusConflict, errors.New("machine not running")
	}
	do := func(base string, tr *http.Transport, token string) (int, error) {
		reqURL := base + "/machines/" + url.PathEscape(p.Slug) + "/" + route
		if rawQuery != "" {
			reqURL += "?" + rawQuery
		}
		req, err := http.NewRequestWithContext(ctx, method, reqURL, bytes.NewReader(body))
		if err != nil {
			return http.StatusInternalServerError, err
		}
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := (&http.Client{Transport: tr}).Do(req)
		if err != nil {
			return http.StatusBadGateway, err
		}
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return http.StatusBadGateway, err
		}
		if resp.StatusCode != http.StatusOK {
			return resp.StatusCode, fmt.Errorf("guest status %d", resp.StatusCode)
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return http.StatusBadGateway, err
		}
		return http.StatusOK, nil
	}

	// Fast path: the SSH workspace tunnel, when it is already up.
	if tun := c.tryGetWarmWorkspaceTunnel(p); tun != nil {
		status, err := do("http://localhost/api/v1", tun.readTr, "")
		if err == nil {
			return status, nil
		}
		if status == http.StatusBadRequest {
			return status, errors.New("invalid search query")
		}
	}

	env, _ := c.getEnv()
	tok, err := cli.ClientAccessToken(ctx, env.Client, false)
	if err != nil {
		return http.StatusUnauthorized, err
	}
	return do(strings.TrimSuffix(env.Cfg.APIURL, "/")+"/projects/"+url.PathEscape(p.ID)+"/workspace", c.wsReadTransport, tok)
}

// fleetByRest splits the fleet the filter allows into running machines and
// resting ones by state.
func fleetByRest(fleet FleetResponse, machineFilter string) (awake []DesktopMachine, resting map[string]string) {
	resting = make(map[string]string)
	for _, m := range fleet.Machines {
		if machineFilter != "" && m.Slug != machineFilter && m.ID != machineFilter {
			continue
		}
		isAwake, rState := classifyDesktopMachineState(m)
		if isAwake {
			awake = append(awake, m)
		} else if rState != "" {
			resting[m.Slug] = rState
		}
	}
	return awake, resting
}

// collectDigests asks every running machine for its digests and reads the
// archive for the rest: resting machines, machines that did not answer, and
// Done threads a running machine dropped.
func (c *cloudBackend) collectDigests(ctx context.Context, awake []DesktopMachine, resting map[string]string) []workspace.ThreadDigest {
	live := make([]*workspace.ThreadDigestsResponse, len(awake))
	sem := make(chan struct{}, desktopSearchMaxConcurrency)
	var wg sync.WaitGroup
	for i, m := range awake {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			qCtx, cancel := context.WithTimeout(ctx, desktopDigestLiveTimeout)
			defer cancel()
			var resp workspace.ThreadDigestsResponse
			if _, err := c.guestJSON(qCtx, m.Slug, http.MethodGet, "threads/digests", "", nil, &resp); err == nil {
				live[i] = &resp
			}
		}()
	}
	wg.Wait()

	out := []workspace.ThreadDigest{}
	seen := make(map[string]bool)
	answered := make(map[string]bool, len(awake))
	for i, m := range awake {
		if live[i] == nil {
			continue
		}
		answered[m.Slug] = true
		for _, d := range live[i].Digests {
			d.Machine = m.Slug
			seen[archiveKey(d.Machine, d.ID)] = true
			out = append(out, d)
		}
	}
	unanswered := make(map[string]bool)
	for _, m := range awake {
		unanswered[m.Slug] = !answered[m.Slug]
	}
	archived, _ := c.archive.listDigests(func(m archiveMeta) bool {
		return resting[m.Machine] != "" || unanswered[m.Machine] || (answered[m.Machine] && m.Pruned)
	})
	for _, d := range archived {
		if !seen[archiveKey(d.Machine, d.ID)] {
			out = append(out, d)
		}
	}
	sortDigests(out)
	return out
}

func sortDigests(digests []workspace.ThreadDigest) {
	sort.SliceStable(digests, func(i, j int) bool { return digests[i].UpdatedAt > digests[j].UpdatedAt })
}

func (c *cloudBackend) ThreadDigests(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	fleet, err := c.fleetWithForce(r.Context(), false)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	awake, resting := fleetByRest(fleet, strings.TrimSpace(r.URL.Query().Get("machine")))
	writeJSON(w, http.StatusOK, workspace.ThreadDigestsResponse{Digests: c.collectDigests(r.Context(), awake, resting)})
}

// decodeFindRequest reads a find's body. It answers the request itself and
// returns false when there is nothing to find.
func decodeFindRequest(w http.ResponseWriter, r *http.Request) (workspace.FindThreadsRequest, bool) {
	w.Header().Set("Cache-Control", "no-store")
	var req workspace.FindThreadsRequest
	if err := decodeJSONBody(r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid JSON body.", nil)
		return req, false
	}
	req = workspace.NormalizeFindRequest(req)
	if req.Query == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "Say which thread to find.", nil)
		return req, false
	}
	return req, true
}

// rankFindLocally answers a find without a model.
func rankFindLocally(req workspace.FindThreadsRequest, start time.Time) workspace.FindThreadsResponse {
	return workspace.FindThreadsResponse{
		Query:      req.Query,
		Hits:       workspace.FallbackRankFindCandidates(req.Query, req.Candidates, req.Limit),
		Fallback:   true,
		DurationMs: time.Since(start).Milliseconds(),
	}
}

// keepAskedHits drops hits that name no candidate of the request.
func keepAskedHits(req workspace.FindThreadsRequest, hits []workspace.FindThreadHit) []workspace.FindThreadHit {
	asked := make(map[string]workspace.FindThreadHit, len(req.Candidates))
	for _, c := range req.Candidates {
		asked[c.Key] = workspace.FindThreadHit{Key: c.Key, Machine: c.Machine, ID: c.ID}
	}
	out := []workspace.FindThreadHit{}
	for _, h := range hits {
		if hit, ok := asked[h.Key]; ok {
			out = append(out, hit)
		}
	}
	return out
}

// FindThreads has a running machine's finder answer: the one ?machine= names,
// then one with a tunnel up, then the others. It wakes no machine.
func (c *cloudBackend) FindThreads(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeFindRequest(w, r)
	if !ok {
		return
	}
	start := time.Now()
	fleet, err := c.fleetWithForce(r.Context(), false)
	if err != nil && len(req.Candidates) == 0 {
		writeHTTPError(w, err)
		return
	}
	prefer := strings.TrimSpace(r.URL.Query().Get("machine"))
	awake, resting := fleetByRest(fleet, "")
	if len(req.Candidates) == 0 {
		req.Candidates = workspace.FindCandidates(c.collectDigests(r.Context(), awake, resting))
	}
	if len(req.Candidates) == 0 {
		writeJSON(w, http.StatusOK, rankFindLocally(req, start))
		return
	}
	rank := func(m DesktopMachine) int {
		if prefer != "" && (m.Slug == prefer || m.ID == prefer) {
			return 0
		}
		if p, _, err := c.resolveProjectCached(r.Context(), m.Slug); err == nil && c.tryGetWarmWorkspaceTunnel(p) != nil {
			return 1
		}
		return 2
	}
	sort.SliceStable(awake, func(i, j int) bool { return rank(awake[i]) < rank(awake[j]) })

	body, err := json.Marshal(req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "Could not encode the request.", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), desktopFindLiveTimeout)
	defer cancel()
	for _, m := range awake {
		if ctx.Err() != nil {
			break
		}
		var resp workspace.FindThreadsResponse
		// A machine with an older Workspace has no such route: ask the next.
		if _, err := c.guestJSON(ctx, m.Slug, http.MethodPost, "threads/find", "", body, &resp); err != nil {
			continue
		}
		resp.Query, resp.Hits = req.Query, keepAskedHits(req, resp.Hits)
		resp.DurationMs = time.Since(start).Milliseconds()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeJSON(w, http.StatusOK, rankFindLocally(req, start))
}

func (c *cloudBackend) GetArchivedThread(w http.ResponseWriter, r *http.Request, id, tid string) {
	w.Header().Set("Cache-Control", "no-store")
	slug := id
	if p, _, err := c.resolveProjectCached(r.Context(), id); err == nil && p.Slug != "" {
		slug = p.Slug
	}
	td, ok, err := c.archive.GetThread(slug, tid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "archive_error", "Could not read local thread archive.", nil)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "Thread is not saved in the local archive.", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"thread": td,
		"cached": true,
	})
}

func (c *cloudBackend) GetArchiveIndex(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	slug := id
	if p, _, err := c.resolveProjectCached(r.Context(), id); err == nil && p.Slug != "" {
		slug = p.Slug
	}
	idx, err := c.archive.MachineUpdatedAtMap(slug)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "archive_error", "Could not read local thread archive index.", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"threads": idx})
}

// ---------- Demo Backend Search & Archive ----------

func (d *demoBackend) SearchThreads(w http.ResponseWriter, r *http.Request) {
	query, opts, machineFilter, err := parseDesktopSearchParams(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if query == "" {
		writeJSON(w, http.StatusOK, workspace.ThreadSearchResponse{
			Query:   "",
			Results: []workspace.ThreadSearchResult{},
		})
		return
	}

	matcher, err := workspace.CompileSearchMatcher(query, opts.CaseSensitive, opts.WholeWord, opts.Regex)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), nil)
		return
	}

	d.mu.RLock()
	restingTotal := 0
	restingCovered := make(map[string]struct{})
	machineStateBySlug := make(map[string]string, len(d.machines))
	for _, m := range d.machines {
		if machineFilter != "" && m.Slug != machineFilter && m.ID != machineFilter {
			continue
		}
		isAwake, rState := classifyDesktopMachineState(*m)
		if isAwake {
			machineStateBySlug[m.Slug] = "running"
		} else if rState != "" {
			machineStateBySlug[m.Slug] = rState
			restingTotal++
		}
	}

	results := make([]workspace.ThreadSearchResult, 0)
	totalThreads := 0
	totalMatches := 0
	for _, tid := range d.threadOrder {
		th := d.threads[tid]
		if th == nil {
			continue
		}
		mState, ok := machineStateBySlug[th.Machine]
		if !ok {
			continue
		}
		if mState != "running" {
			restingCovered[th.Machine] = struct{}{}
		}
		td := d.demoThreadToDetailLocked(th)
		res, matched := workspace.SearchThreadDetailWith(td, matcher, opts)
		if !matched {
			continue
		}
		res.MachineState = mState
		if mState != "running" {
			res.Cached = true
		}
		results = append(results, res)
		totalThreads++
		totalMatches += res.MatchCount
	}
	d.mu.RUnlock()

	sortDesktopSearchResults(results)
	if opts.Limit > 0 && len(results) > opts.Limit {
		results = results[:opts.Limit]
	}
	writeJSON(w, http.StatusOK, workspace.ThreadSearchResponse{
		Query:           query,
		TotalThreads:    totalThreads,
		TotalMatches:    totalMatches,
		Results:         results,
		RestingSearched: len(restingCovered),
		RestingUncached: max(0, restingTotal-len(restingCovered)),
		RestingTotal:    restingTotal,
	})
}

// demoDigests describes the threads of one machine, or of all.
func (d *demoBackend) demoDigests(machine string) []workspace.ThreadDigest {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := []workspace.ThreadDigest{}
	for _, tid := range d.threadOrder {
		if th := d.threads[tid]; th != nil && (machine == "" || th.Machine == machine) {
			out = append(out, workspace.BuildThreadProse(d.demoThreadToDetailLocked(th), nil, 0).Digest)
		}
	}
	sortDigests(out)
	return out
}

func (d *demoBackend) ThreadDigests(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, workspace.ThreadDigestsResponse{Digests: d.demoDigests(strings.TrimSpace(r.URL.Query().Get("machine")))})
}

func (d *demoBackend) FindThreads(w http.ResponseWriter, r *http.Request) {
	d.findThreads(w, r, "")
}

func (d *demoBackend) findThreads(w http.ResponseWriter, r *http.Request, machine string) {
	req, ok := decodeFindRequest(w, r)
	if !ok {
		return
	}
	if len(req.Candidates) == 0 {
		req.Candidates = workspace.FindCandidates(d.demoDigests(machine))
	}
	writeJSON(w, http.StatusOK, rankFindLocally(req, time.Now()))
}

func (d *demoBackend) GetArchivedThread(w http.ResponseWriter, _ *http.Request, id, tid string) {
	w.Header().Set("Cache-Control", "no-store")
	d.mu.RLock()
	m, err := d.resolveMachineLocked(id)
	if err != nil {
		d.mu.RUnlock()
		writeHTTPError(w, err)
		return
	}
	th := d.threads[tid]
	if th == nil || th.Machine != m.Slug {
		d.mu.RUnlock()
		writeError(w, http.StatusNotFound, "not_found", "Thread is not saved in the local archive.", nil)
		return
	}
	td := d.demoThreadToDetailLocked(th)
	d.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"thread": td,
		"cached": true,
	})
}

func (d *demoBackend) GetArchiveIndex(w http.ResponseWriter, _ *http.Request, _ string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"threads": map[string]int64{}})
}

// ---------- Local Backend Search & Archive ----------

func (l *localBackend) SearchThreads(w http.ResponseWriter, r *http.Request) {
	query, opts, machineFilter, err := parseDesktopSearchParams(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if query == "" {
		writeJSON(w, http.StatusOK, workspace.ThreadSearchResponse{
			Query:   "",
			Results: []workspace.ThreadSearchResult{},
		})
		return
	}
	l.mu.RLock()
	slug := l.slug
	l.mu.RUnlock()
	if machineFilter != "" && machineFilter != slug && machineFilter != l.machineID {
		writeJSON(w, http.StatusOK, workspace.ThreadSearchResponse{
			Query:   query,
			Results: []workspace.ThreadSearchResult{},
		})
		return
	}

	rawQuery := buildGuestSearchQuery(query, opts)
	searchPath := "/api/v1/machines/" + url.PathEscape(slug) + "/threads/search"
	if rawQuery != "" {
		searchPath += "?" + rawQuery
	}

	var live workspace.ThreadSearchResponse
	liveOK := false
	if l.wsHandler != nil {
		req := httptest.NewRequest(http.MethodGet, searchPath, nil).WithContext(r.Context())
		rec := httptest.NewRecorder()
		l.wsHandler.ServeHTTP(rec, req)
		if rec.Code == http.StatusBadRequest {
			writeError(w, http.StatusBadRequest, "invalid_argument", "invalid search query", nil)
			return
		}
		if rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), &live) == nil {
			liveOK = true
		}
	} else if l.upstream != nil {
		if err := l.getUpstreamJSON(r.Context(), searchPath, &live); err == nil {
			liveOK = true
		}
	}

	if liveOK {
		for i := range live.Results {
			live.Results[i].MachineState = "running"
		}
		writeJSON(w, http.StatusOK, live)
		return
	}

	// Fallback to local archive when upstream is unreachable.
	archived, aerr := l.archive.Search(r.Context(), query, opts, map[string]string{slug: "running"})
	if aerr != nil && errors.Is(aerr, workspace.ErrInvalidSearchQuery) {
		writeError(w, http.StatusBadRequest, "invalid_argument", aerr.Error(), nil)
		return
	}
	sortDesktopSearchResults(archived.Results)
	results := archived.Results
	if opts.Limit > 0 && len(results) > opts.Limit {
		results = results[:opts.Limit]
	}
	writeJSON(w, http.StatusOK, workspace.ThreadSearchResponse{
		Query:              query,
		TotalThreads:       len(archived.Results),
		TotalMatches:       archived.TotalMatches,
		Results:            results,
		UnansweredMachines: []string{slug},
	})
}

// workspaceJSON calls one route of the local machine's Workspace.
func (l *localBackend) workspaceJSON(ctx context.Context, method, route string, body []byte, out any) error {
	l.mu.RLock()
	target := "/api/v1/machines/" + url.PathEscape(l.slug) + "/" + route
	l.mu.RUnlock()
	if l.wsHandler != nil {
		req := httptest.NewRequest(method, target, bytes.NewReader(body)).WithContext(ctx)
		rec := httptest.NewRecorder()
		l.wsHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			return fmt.Errorf("workspace status %d", rec.Code)
		}
		return json.Unmarshal(rec.Body.Bytes(), out)
	}
	if l.upstream == nil {
		return errors.New("no workspace")
	}
	return l.upstreamJSON(ctx, method, target, body, out)
}

func (l *localBackend) digests(ctx context.Context) ([]workspace.ThreadDigest, error) {
	ctx, cancel := context.WithTimeout(ctx, desktopDigestLiveTimeout)
	defer cancel()
	var live workspace.ThreadDigestsResponse
	if err := l.workspaceJSON(ctx, http.MethodGet, "threads/digests", nil, &live); err == nil && live.Digests != nil {
		return live.Digests, nil
	}
	l.mu.RLock()
	slug := l.slug
	l.mu.RUnlock()
	archived, err := l.archive.ListDigests(slug)
	sortDigests(archived)
	return archived, err
}

func (l *localBackend) ThreadDigests(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	digests := []workspace.ThreadDigest{}
	if _, err := l.matchLocal(strings.TrimSpace(r.URL.Query().Get("machine"))); err == nil {
		if digests, err = l.digests(r.Context()); err != nil {
			writeError(w, http.StatusInternalServerError, "archive_error", "Could not read the local thread archive.", nil)
			return
		}
	}
	writeJSON(w, http.StatusOK, workspace.ThreadDigestsResponse{Digests: digests})
}

func (l *localBackend) FindThreads(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeFindRequest(w, r)
	if !ok {
		return
	}
	start := time.Now()
	if len(req.Candidates) == 0 {
		digests, _ := l.digests(r.Context())
		req.Candidates = workspace.FindCandidates(digests)
	}
	body, err := json.Marshal(req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "Could not encode the request.", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), desktopFindLiveTimeout)
	defer cancel()
	var resp workspace.FindThreadsResponse
	if len(req.Candidates) == 0 || l.workspaceJSON(ctx, http.MethodPost, "threads/find", body, &resp) != nil {
		writeJSON(w, http.StatusOK, rankFindLocally(req, start))
		return
	}
	resp.Hits = keepAskedHits(req, resp.Hits)
	writeJSON(w, http.StatusOK, resp)
}

func (l *localBackend) GetArchivedThread(w http.ResponseWriter, _ *http.Request, id, tid string) {
	w.Header().Set("Cache-Control", "no-store")
	slug, err := l.matchLocal(id)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	td, ok, err := l.archive.GetThread(slug, tid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "archive_error", "Could not read local thread archive.", nil)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "Thread is not saved in the local archive.", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"thread": td,
		"cached": true,
	})
}

func (l *localBackend) GetArchiveIndex(w http.ResponseWriter, _ *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	slug, err := l.matchLocal(id)
	if err != nil {
		writeHTTPError(w, err)
		return
	}
	idx, err := l.archive.MachineUpdatedAtMap(slug)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "archive_error", "Could not read local thread archive index.", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"threads": idx})
}
