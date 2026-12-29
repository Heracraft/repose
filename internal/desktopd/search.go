package desktopd

import (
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

	var awake []DesktopMachine
	restingStates := make(map[string]string)
	for _, m := range fleet.Machines {
		if machineFilter != "" && m.Slug != machineFilter && m.ID != machineFilter {
			continue
		}
		isAwake, rState := classifyDesktopMachineState(m)
		if isAwake {
			awake = append(awake, m)
		} else if rState != "" {
			restingStates[m.Slug] = rState
		}
	}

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
		sem := make(chan struct{}, desktopSearchMaxConcurrency)
		var wg sync.WaitGroup
		for i, m := range awake {
			wg.Add(1)
			go func(idx int, dm DesktopMachine) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				qCtx, cancel := context.WithTimeout(r.Context(), desktopSearchLiveTimeout)
				defer cancel()
				resp, statusCode, qerr := c.searchAwakeMachineLive(qCtx, dm.Slug, rawQuery)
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
	var unanswered []string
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

	for _, hit := range archived.Results {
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

	writeJSON(w, http.StatusOK, workspace.ThreadSearchResponse{
		Query:                   query,
		TotalThreads:            totalThreads,
		TotalMatches:            totalMatches,
		Results:                 results,
		RestingSearched:         restingSearched,
		RestingUncached:         restingUncached,
		RestingTotal:            restingTotal,
		UnansweredMachines:      unanswered,
		UncachedRestingMachines: uncachedResting,
	})
}

func (c *cloudBackend) searchAwakeMachineLive(ctx context.Context, slug, rawQuery string) (workspace.ThreadSearchResponse, int, error) {
	var out workspace.ThreadSearchResponse
	p, _, err := c.resolveProjectCached(ctx, slug)
	if err != nil {
		return out, http.StatusNotFound, err
	}
	if p.State != "running" || p.Resting != nil {
		return out, http.StatusConflict, errors.New("machine not running")
	}

	targetPath := "/api/v1/machines/" + url.PathEscape(p.Slug) + "/threads/search"

	// Fast path: use warm SSH workspace tunnel when already connected (never opens a new tunnel for search).
	if tun := c.tryGetWarmWorkspaceTunnel(p); tun != nil {
		reqURL := "http://localhost" + targetPath
		if rawQuery != "" {
			reqURL += "?" + rawQuery
		}
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if rerr == nil {
			req.Host = "localhost"
			req.Header.Set("Accept", "application/json")
			client := &http.Client{Transport: tun.readTr}
			resp, derr := client.Do(req)
			if derr == nil {
				defer func() { _ = resp.Body.Close() }()
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
				switch resp.StatusCode {
				case http.StatusOK:
					if jerr := json.Unmarshal(body, &out); jerr == nil {
						return out, http.StatusOK, nil
					}
				case http.StatusBadRequest:
					return out, http.StatusBadRequest, errors.New("invalid search query")
				}
			}
		}
	}

	// Standard cloud API workspace proxy fallback.
	env, _ := c.getEnv()
	tok, err := cli.ClientAccessToken(ctx, env.Client, false)
	if err != nil {
		return out, http.StatusUnauthorized, err
	}
	apiBase := strings.TrimSuffix(env.Cfg.APIURL, "/")
	fullURL := apiBase + "/projects/" + url.PathEscape(p.ID) + "/workspace/machines/" + url.PathEscape(p.Slug) + "/threads/search"
	if rawQuery != "" {
		fullURL += "?" + rawQuery
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return out, http.StatusInternalServerError, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Transport: c.wsReadTransport}
	resp, err := client.Do(req)
	if err != nil {
		return out, http.StatusBadGateway, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return out, http.StatusBadGateway, err
	}
	if resp.StatusCode != http.StatusOK {
		return out, resp.StatusCode, fmt.Errorf("guest search status %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, http.StatusBadGateway, err
	}
	return out, http.StatusOK, nil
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
	scope := workspace.NormalizeSearchScope(string(opts.Scope))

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
		res, matched := workspace.SearchThreadDetail(td, matcher, scope)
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
