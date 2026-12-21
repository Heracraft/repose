package workspace

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	fsMaxTextBytes      = 1 << 20  // 1 MiB inline text cap for /fs JSON
	fsMaxRawBytes       = 50 << 20 // 50 MiB raw streaming cap for /fs/raw
	fsSniffBytes        = 4096
	fsDefaultDirLimit   = 500
	fsMaxDirLimit       = 1000
	fsMaxImageSiblings  = 100
	fsGitStatusTimeout  = 1500 * time.Millisecond
	fsProtectedErrorMsg = "Secret and key files stay on the machine and cannot open in Workspace."
)

var (
	fsHardDeniedPrefixes = []string{
		"/run/repose",
		"/etc",
		"/proc",
		"/sys",
		"/dev",
		"/var",
		"/root",
	}

	fsBlockedDirSegments = map[string]struct{}{
		".ssh":            {},
		".gnupg":          {},
		".gpg":            {},
		".aws":            {},
		".kube":           {},
		".azure":          {},
		".gcloud":         {},
		".password-store": {},
		".repose":         {},
	}

	fsBlockedDirPairs = [][2]string{
		{".config", "gh"},
		{".config", "gcloud"},
		{".config", "op"},
		{".config", "sops"},
		{".config", "repose"},
	}

	fsBlockedExactRelPaths = [][]string{
		{".docker", "config.json"},
		{".claude", ".credentials.json"},
		{".codex", "auth.json"},
		{".local", "share", "opencode", "auth.json"},
		{".gemini", "oauth_creds.json"},
	}

	fsBlockedExactBasenames = map[string]struct{}{
		".claude.json":     {},
		"logto-m2m-secret": {},
		".netrc":           {},
		"_netrc":           {},
		".npmrc":           {},
		".pypirc":          {},
		".pgpass":          {},
		".my.cnf":          {},
		".git-credentials": {},
		".htpasswd":        {},
		".bash_history":    {},
		".zsh_history":     {},
		"credentials":      {},
		"credentials.json": {},
		"auth.json":        {},
		"master.key":       {},
		"vault.key":        {},
	}

	fsAllowedEnvBasenames = map[string]struct{}{
		".env.example":  {},
		".env.sample":   {},
		".env.template": {},
		".env.dist":     {},
	}

	fsBlockedExtensions = map[string]struct{}{
		".pem":      {},
		".key":      {},
		".p12":      {},
		".pfx":      {},
		".ppk":      {},
		".jks":      {},
		".keystore": {},
		".kdbx":     {},
		".ovpn":     {},
		".age":      {},
	}

	fsSSHPrivateKeyRe = regexp.MustCompile(`^id_(rsa|dsa|ecdsa|ed25519)(_sk)?([._-].*)?$`)
)

type fsAPIError struct {
	status      int
	code        string
	msg         string
	displayPath string
	parentPath  string
	breadcrumbs []FsBreadcrumb
}

func (e *fsAPIError) Error() string { return e.code }

func (e *fsAPIError) withLogicalPath(logical, homeDir string, roots fsRootSet) *fsAPIError {
	if e == nil || logical == "" {
		return e
	}
	e.displayPath = formatLogicalDisplayPath(logical, homeDir, roots)
	e.breadcrumbs = buildLogicalBreadcrumbs(logical, homeDir, roots)
	if len(e.breadcrumbs) > 1 {
		parent := e.breadcrumbs[len(e.breadcrumbs)-2].Path
		if parent != "" && !isHardDeniedPath(parent) && !isSensitivePath(parent) && roots.containsLogical(parent) {
			e.parentPath = parent
		}
	}
	return e
}

type fsErrorResponse struct {
	Error       string         `json:"error"`
	Code        string         `json:"code"`
	DisplayPath string         `json:"display_path,omitempty"`
	ParentPath  string         `json:"parent_path,omitempty"`
	Breadcrumbs []FsBreadcrumb `json:"breadcrumbs,omitempty"`
}

func fsErrBadRequest(code, msg string) *fsAPIError {
	return &fsAPIError{status: http.StatusBadRequest, code: code, msg: msg}
}

func fsErrForbidden(code, msg string) *fsAPIError {
	return &fsAPIError{status: http.StatusForbidden, code: code, msg: msg}
}

func fsErrNotFound() *fsAPIError {
	return &fsAPIError{status: http.StatusNotFound, code: "not_found", msg: "File or folder not found."}
}

func fsErrSensitive() *fsAPIError {
	return fsErrForbidden("sensitive_file_blocked", fsProtectedErrorMsg)
}

func fsErrOutsideRoots() *fsAPIError {
	return fsErrForbidden("outside_allowed_roots", "This path is outside allowed workspace directories.")
}

func writeFSError(w http.ResponseWriter, err error) {
	var apiErr *fsAPIError
	if errors.As(err, &apiErr) {
		if apiErr.displayPath != "" || apiErr.parentPath != "" || len(apiErr.breadcrumbs) > 0 {
			writeJSON(w, apiErr.status, fsErrorResponse{
				Error:       apiErr.msg,
				Code:        apiErr.code,
				DisplayPath: apiErr.displayPath,
				ParentPath:  apiErr.parentPath,
				Breadcrumbs: apiErr.breadcrumbs,
			})
			return
		}
		writeJSONErrorWithCode(w, apiErr.status, apiErr.code, apiErr.msg)
		return
	}
	writeJSONErrorWithCode(w, http.StatusInternalServerError, "fs_error", "Unable to read this file.")
}

func writeFSJSON(w http.ResponseWriter, status int, etag string, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type fsRootSet struct {
	canonicalHome string
	canonicalTmp  string
	logicalRoots  []string
	canonRoots    []string
}

func (s *Server) buildFSRootSet(worktrees []Worktree) fsRootSet {
	var rs fsRootSet
	addRoot := func(raw string) string {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return ""
		}
		abs := filepath.Clean(absOr(raw))
		rs.logicalRoots = appendUniqueString(rs.logicalRoots, abs)
		canon := abs
		if resolved, err := filepath.EvalSymlinks(abs); err == nil && resolved != "" {
			canon = filepath.Clean(resolved)
		}
		rs.canonRoots = appendUniqueString(rs.canonRoots, canon)
		return canon
	}

	if s.homeDir != "" {
		rs.canonicalHome = addRoot(s.homeDir)
	}
	rs.canonicalTmp = addRoot("/tmp")
	if s.attachments != nil && s.attachments.BaseDir() != "" {
		addRoot(s.attachments.BaseDir())
	}
	if s.repoRootPath() != "" {
		addRoot(s.repoRootPath())
	}
	for _, wt := range worktrees {
		if wt.Path != "" {
			addRoot(wt.Path)
		}
	}
	return rs
}

func (rs fsRootSet) containsLogical(p string) bool {
	for _, r := range rs.logicalRoots {
		if isWithinDir(p, r) {
			return true
		}
	}
	for _, r := range rs.canonRoots {
		if isWithinDir(p, r) {
			return true
		}
	}
	return false
}

func (rs fsRootSet) containsCanonical(p string) bool {
	for _, r := range rs.canonRoots {
		if isWithinDir(p, r) {
			return true
		}
	}
	return false
}

type resolvedFSPath struct {
	logicalPath string
	realPath    string
	isSymlink   bool
	info        os.FileInfo
}

// resolveFSPath validates a requested path against the allowlist, hard-denied
// system prefixes, symlink escape rules, and the sensitive-file denylist.
// It never returns raw OS error strings so no tenant paths leak into logs or responses.
func (s *Server) resolveFSPath(rawPath, worktreeReq string, worktrees []Worktree, roots fsRootSet, requirePath bool) (resolvedFSPath, error) {
	if hasControlChars(rawPath) || hasControlChars(worktreeReq) {
		return resolvedFSPath{}, fsErrBadRequest("invalid_path", "Invalid file path.")
	}
	trimmedPath := strings.TrimSpace(rawPath)
	if trimmedPath == "" {
		if requirePath {
			return resolvedFSPath{}, fsErrBadRequest("invalid_path", "File path is required.")
		}
	}

	baseDir := s.repoRootPath()
	if wt := strings.TrimSpace(worktreeReq); wt != "" {
		baseDir = ResolveWorktreeByNameOrPath(wt, worktrees, s.repoRootPath())
	}
	if baseDir == "" {
		baseDir = s.homeDir
	}
	if baseDir == "" {
		return resolvedFSPath{}, fsErrOutsideRoots()
	}

	var logical string
	switch {
	case trimmedPath == "":
		logical = baseDir
	case trimmedPath == "~":
		if s.homeDir == "" {
			return resolvedFSPath{}, fsErrOutsideRoots()
		}
		logical = s.homeDir
	case strings.HasPrefix(trimmedPath, "~/"):
		if s.homeDir == "" {
			return resolvedFSPath{}, fsErrOutsideRoots()
		}
		logical = filepath.Join(s.homeDir, strings.TrimPrefix(trimmedPath, "~/"))
	case filepath.IsAbs(trimmedPath):
		logical = trimmedPath
	default:
		logical = filepath.Join(baseDir, trimmedPath)
	}
	logical = filepath.Clean(logical)

	// Evaluate hard-denied prefixes and sensitive rules on the logical path BEFORE
	// touching the filesystem so existence outside allowed roots or of sensitive
	// files can never be probed via 403 vs 404.
	if isHardDeniedPath(logical) {
		return resolvedFSPath{}, fsErrOutsideRoots()
	}
	if !roots.containsLogical(logical) {
		return resolvedFSPath{}, fsErrOutsideRoots()
	}
	if isSensitivePath(logical) {
		return resolvedFSPath{}, fsErrSensitive().withLogicalPath(logical, s.homeDir, roots)
	}

	lstat, lerr := os.Lstat(logical)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			// Check whether an ancestor symlink pointed outside allowed roots or into a sensitive dir.
			if resolvedMissing, ok := resolveExistingAncestor(logical); ok {
				if isHardDeniedPath(resolvedMissing) || !roots.containsCanonical(resolvedMissing) {
					return resolvedFSPath{}, fsErrOutsideRoots()
				}
				if isSensitivePath(resolvedMissing) {
					return resolvedFSPath{}, fsErrSensitive().withLogicalPath(logical, s.homeDir, roots)
				}
			}
			return resolvedFSPath{}, fsErrNotFound().withLogicalPath(logical, s.homeDir, roots)
		}
		if os.IsPermission(lerr) {
			return resolvedFSPath{}, fsErrForbidden("permission_denied", "This file cannot be read.")
		}
		if errors.Is(lerr, syscall.ENOTDIR) {
			return resolvedFSPath{}, fsErrNotFound().withLogicalPath(logical, s.homeDir, roots)
		}
		return resolvedFSPath{}, fsErrBadRequest("invalid_path", "Invalid file path.")
	}

	isSymlink := lstat.Mode()&os.ModeSymlink != 0
	realPath, err := filepath.EvalSymlinks(logical)
	if err != nil {
		if isSymlink {
			// Inspect symlink target so links escaping to /etc, /root, or /run/repose
			// return outside_allowed_roots / sensitive_file_blocked even if dangling or unreadable.
			if target, ok := resolveDanglingSymlinkTarget(logical); ok {
				if isHardDeniedPath(target) || !roots.containsCanonical(target) {
					return resolvedFSPath{}, fsErrOutsideRoots()
				}
				if isSensitivePath(target) {
					return resolvedFSPath{}, fsErrSensitive().withLogicalPath(logical, s.homeDir, roots)
				}
			}
		}
		if os.IsNotExist(err) {
			return resolvedFSPath{}, fsErrNotFound().withLogicalPath(logical, s.homeDir, roots)
		}
		if os.IsPermission(err) {
			return resolvedFSPath{}, fsErrForbidden("permission_denied", "This file cannot be read.")
		}
		return resolvedFSPath{}, fsErrOutsideRoots()
	}
	realPath = filepath.Clean(realPath)

	// Re-check all security invariants on the canonical resolved path.
	if isHardDeniedPath(realPath) || !roots.containsCanonical(realPath) {
		return resolvedFSPath{}, fsErrOutsideRoots()
	}
	if isSensitivePath(realPath) {
		return resolvedFSPath{}, fsErrSensitive().withLogicalPath(logical, s.homeDir, roots)
	}

	realStat, err := os.Lstat(realPath)
	if err != nil {
		if os.IsNotExist(err) {
			return resolvedFSPath{}, fsErrNotFound().withLogicalPath(logical, s.homeDir, roots)
		}
		if os.IsPermission(err) {
			return resolvedFSPath{}, fsErrForbidden("permission_denied", "This file cannot be read.")
		}
		return resolvedFSPath{}, fsErrBadRequest("invalid_path", "Invalid file path.")
	}

	return resolvedFSPath{
		logicalPath: logical,
		realPath:    realPath,
		isSymlink:   isSymlink,
		info:        realStat,
	}, nil
}

// handleFS handles GET /api/v1/machines/{m}/fs.
func (s *Server) handleFS(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if !s.fleet.IsLocal(m) {
		writeJSONErrorWithCode(w, http.StatusServiceUnavailable, "machine_unavailable", "Files are available on connected live machines.")
		return
	}

	q := r.URL.Query()
	rawPath := q.Get("path")
	wtReq := q.Get("worktree")
	showHidden := parseBoolParam(q.Get("show_hidden"))
	offset := parseIntParam(q.Get("offset"), 0, 0, 1_000_000)
	limit := parseIntParam(q.Get("limit"), fsDefaultDirLimit, 1, fsMaxDirLimit)

	worktrees := DiscoverWorktrees(r.Context(), s.repoRootPath())
	roots := s.buildFSRootSet(worktrees)

	resolved, err := s.resolveFSPath(rawPath, wtReq, worktrees, roots, false)
	if err != nil {
		writeFSError(w, err)
		return
	}

	if resolved.info.IsDir() {
		s.serveFSDir(w, r, m, resolved, worktrees, roots, showHidden, offset, limit)
		return
	}
	if !resolved.info.Mode().IsRegular() {
		writeFSError(w, fsErrBadRequest("unsupported_file_type", "Special files cannot be viewed in Workspace."))
		return
	}
	s.serveFSFile(w, r, m, resolved, worktrees, roots)
}

func (s *Server) serveFSDir(
	w http.ResponseWriter,
	r *http.Request,
	machine string,
	resolved resolvedFSPath,
	worktrees []Worktree,
	roots fsRootSet,
	showHidden bool,
	offset int,
	limit int,
) {
	etag := buildFSETag("fs", resolved.info, true, showHidden, offset, limit)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "private, no-cache")
		w.WriteHeader(http.StatusNotModified)
		return
	}

	dirEntries, err := os.ReadDir(resolved.realPath)
	if err != nil {
		if os.IsPermission(err) {
			writeFSError(w, fsErrForbidden("permission_denied", "This folder cannot be read."))
			return
		}
		writeFSError(w, fsErrNotFound())
		return
	}

	wtPath, relDir, _ := resolveGitWorktreeContext(resolved.realPath, worktrees)
	var gitStatusByRel map[string]string
	if wtPath != "" {
		gitState := s.GetGitState(r.Context(), machine, wtPath)
		if len(gitState.Files) > 0 {
			gitStatusByRel = make(map[string]string, len(gitState.Files))
			for _, f := range gitState.Files {
				if _, exists := gitStatusByRel[f.Path]; !exists {
					gitStatusByRel[f.Path] = f.Status
				}
			}
		}
	}

	entries := make([]FsEntry, 0, len(dirEntries))
	hasImages := 0

	for _, de := range dirEntries {
		name := de.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}

		childLogical := filepath.Join(resolved.realPath, name)
		linfo, lerr := de.Info()
		if lerr != nil {
			continue
		}
		isSym := linfo.Mode()&os.ModeSymlink != 0

		entry, ok := buildDirFsEntry(machine, name, childLogical, linfo, isSym, roots)
		if !ok {
			continue
		}
		if !entry.Blocked && (entry.Kind == FsKindImage || entry.Kind == FsKindSVG) {
			hasImages++
		}
		if !entry.Blocked && gitStatusByRel != nil && entry.Kind != FsKindDir {
			relPath := name
			if relDir != "" {
				relPath = relDir + "/" + name
			}
			if st, found := gitStatusByRel[relPath]; found {
				entry.GitStatus = st
			}
		}
		entries = append(entries, entry)
	}

	sortFsEntries(entries)
	total := len(entries)
	start := offset
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}
	page := entries[start:end]
	if page == nil {
		page = []FsEntry{}
	}

	resp := FsResponse{
		Kind:         FsKindDir,
		Path:         resolved.realPath,
		DisplayPath:  formatDisplayPath(resolved.realPath, roots),
		Name:         formatEntryName(resolved.realPath, roots),
		ParentPath:   computeParentPath(resolved.realPath, roots),
		Breadcrumbs:  buildBreadcrumbs(resolved.realPath, roots),
		SizeBytes:    resolved.info.Size(),
		Mtime:        resolved.info.ModTime().UTC().Format(time.RFC3339),
		ETag:         etag,
		MIME:         "inode/directory",
		IsSymlink:    resolved.isSymlink,
		GitWorktree:  wtPath,
		GitRelPath:   relDir,
		Entries:      page,
		TotalEntries: total,
		HasImages:    hasImages,
	}
	writeFSJSON(w, http.StatusOK, etag, resp)
}

func (s *Server) serveFSFile(
	w http.ResponseWriter,
	r *http.Request,
	machine string,
	resolved resolvedFSPath,
	worktrees []Worktree,
	roots fsRootSet,
) {
	f, st, head, err := openSafeRegularFile(resolved.realPath)
	if err != nil {
		writeFSError(w, err)
		return
	}
	defer func() { _ = f.Close() }()

	if containsPrivateKeyHeader(head) {
		writeFSError(w, fsErrSensitive().withLogicalPath(resolved.logicalPath, s.homeDir, roots))
		return
	}

	etag := buildFSETag("fs", st, false, false, 0, 0)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "private, no-cache")
		w.WriteHeader(http.StatusNotModified)
		return
	}

	name := filepath.Base(resolved.realPath)
	kind, mimeType, isSafeRaster := classifyFileContent(name, head)

	var (
		content   string
		truncated bool
		lineCount int
		width     int
		height    int
		siblings  []FsEntry
	)

	switch kind {
	case FsKindText, FsKindMarkdown, FsKindSVG, FsKindHTML:
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			writeFSError(w, fsErrForbidden("permission_denied", "This file cannot be read."))
			return
		}
		buf := make([]byte, fsMaxTextBytes+1)
		n, rerr := io.ReadFull(f, buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			writeFSError(w, fsErrForbidden("permission_denied", "This file cannot be read."))
			return
		}
		raw := buf[:n]
		if len(raw) > fsMaxTextBytes {
			truncated = true
			raw = trimIncompleteUTF8(raw[:fsMaxTextBytes])
		} else if st.Size() > fsMaxTextBytes {
			truncated = true
		}
		content = string(raw)
		lineCount = countTextLines(content)

	case FsKindImage:
		if isSafeRaster {
			width, height = decodeFsImageDimensions(f, mimeType)
		}
	}

	if kind == FsKindImage || kind == FsKindSVG {
		siblings = collectImageSiblings(machine, resolved.realPath, roots)
	}

	wtPath, gitRel, gitStatus := resolveGitFileStatus(r.Context(), resolved.realPath, worktrees)

	resp := FsResponse{
		Kind:        kind,
		Path:        resolved.realPath,
		DisplayPath: formatDisplayPath(resolved.realPath, roots),
		Name:        name,
		ParentPath:  computeParentPath(resolved.realPath, roots),
		Breadcrumbs: buildBreadcrumbs(resolved.realPath, roots),
		SizeBytes:   st.Size(),
		Mtime:       st.ModTime().UTC().Format(time.RFC3339),
		ETag:        etag,
		MIME:        mimeType,
		IsSymlink:   resolved.isSymlink,
		GitStatus:   gitStatus,
		GitWorktree: wtPath,
		GitRelPath:  gitRel,
		Content:     content,
		Truncated:   truncated,
		LineCount:   lineCount,
		Width:       width,
		Height:      height,
		Siblings:    siblings,
		RawURL:      fsRawURL(machine, resolved.realPath),
	}
	writeFSJSON(w, http.StatusOK, etag, resp)
}

// discoverFSWorktrees returns git worktrees using the runner's short-TTL
// coalesced cache when available so parallel /fs/raw requests never spawn
// redundant `git worktree list` subprocesses.
func (s *Server) discoverFSWorktrees(ctx context.Context) []Worktree {
	if s.runner != nil {
		return s.runner.discoverWorktreesCached(ctx, s.repoRootPath())
	}
	return DiscoverWorktrees(ctx, s.repoRootPath())
}

// handleFSRaw handles GET /api/v1/machines/{m}/fs/raw.
func (s *Server) handleFSRaw(w http.ResponseWriter, r *http.Request) {
	m := r.PathValue("m")
	if !isSafeSlug(m) || !s.fleet.Exists(m) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if !s.fleet.IsLocal(m) {
		writeJSONErrorWithCode(w, http.StatusServiceUnavailable, "machine_unavailable", "Files are available on connected live machines.")
		return
	}

	q := r.URL.Query()
	rawPath := q.Get("path")
	wtReq := q.Get("worktree")
	forceDownload := parseBoolParam(q.Get("download"))

	var (
		roots    fsRootSet
		resolved resolvedFSPath
		err      error
	)
	trimmedWT := strings.TrimSpace(wtReq)
	trimmedPath := strings.TrimSpace(rawPath)
	usedFastPath := false
	// Skip worktree discovery completely when no explicit worktree was requested
	// and the path resolves inside the fast roots ($HOME, /tmp, attachments, repoRoot).
	if trimmedWT == "" && trimmedPath != "" {
		fastRoots := s.buildFSRootSet(nil)
		resolved, err = s.resolveFSPath(rawPath, "", nil, fastRoots, true)
		if err == nil {
			roots = fastRoots
			usedFastPath = true
		} else {
			var apiErr *fsAPIError
			if !errors.As(err, &apiErr) || apiErr.code != "outside_allowed_roots" || isHardDeniedPath(filepath.Clean(trimmedPath)) {
				roots = fastRoots
				usedFastPath = true
			}
		}
	}
	if !usedFastPath {
		worktrees := s.discoverFSWorktrees(r.Context())
		roots = s.buildFSRootSet(worktrees)
		resolved, err = s.resolveFSPath(rawPath, wtReq, worktrees, roots, true)
	}
	if err != nil {
		writeFSError(w, err)
		return
	}
	if resolved.info.IsDir() {
		writeFSError(w, fsErrBadRequest("is_directory", "Folders cannot be downloaded directly."))
		return
	}
	if !resolved.info.Mode().IsRegular() {
		writeFSError(w, fsErrBadRequest("unsupported_file_type", "Special files cannot be viewed in Workspace."))
		return
	}

	f, st, head, err := openSafeRegularFile(resolved.realPath)
	if err != nil {
		writeFSError(w, err)
		return
	}
	defer func() { _ = f.Close() }()

	if st.Size() > fsMaxRawBytes {
		writeJSONErrorWithCode(w, http.StatusRequestEntityTooLarge, "file_too_large", "File exceeds 50 MiB limit; use repose cp for larger files.")
		return
	}
	if containsPrivateKeyHeader(head) {
		writeFSError(w, fsErrSensitive().withLogicalPath(resolved.logicalPath, s.homeDir, roots))
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		writeFSError(w, fsErrForbidden("permission_denied", "This file cannot be read."))
		return
	}

	name := filepath.Base(resolved.realPath)
	safeName := sanitizeHeaderFilename(name)
	_, mimeType, isSafeRaster := classifyFileContent(name, head)

	// Extra defense-in-depth: never serve inline unless magic bytes genuinely prove a safe raster image.
	inlineRaster := isSafeRaster && !forceDownload

	etag := buildFSETag("raw", st, false, false, 0, 0)
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) || etagMatches(r.Header.Get("If-None-Match"), buildFSETag("fs", st, false, false, 0, 0)) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if inlineRaster {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'")
		w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", safeName))
	} else {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", safeName))
	}

	http.ServeContent(w, r, safeName, st.ModTime(), f)
}

// openSafeRegularFile opens a canonical path with O_NOFOLLOW|O_NONBLOCK, verifies
// it is a regular file (rejecting FIFOs, sockets, devices, directories), and reads
// up to fsSniffBytes from the start of the file.
func openSafeRegularFile(realPath string) (*os.File, os.FileInfo, []byte, error) {
	f, err := os.OpenFile(realPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil, fsErrNotFound()
		}
		if os.IsPermission(err) {
			return nil, nil, nil, fsErrForbidden("permission_denied", "This file cannot be read.")
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, nil, fsErrOutsideRoots()
		}
		return nil, nil, nil, fsErrBadRequest("invalid_path", "Unable to open file.")
	}

	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, nil, fsErrForbidden("permission_denied", "This file cannot be read.")
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, nil, fsErrBadRequest("unsupported_file_type", "Special files cannot be viewed in Workspace.")
	}

	head := make([]byte, fsSniffBytes)
	n, rerr := io.ReadFull(f, head)
	if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
		_ = f.Close()
		return nil, nil, nil, fsErrForbidden("permission_denied", "This file cannot be read.")
	}
	return f, st, head[:n], nil
}

// ---------- Security & Denylist Helpers ----------

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isWithinDir(path, root string) bool {
	path = filepath.Clean(path)
	root = filepath.Clean(root)
	if path == root {
		return true
	}
	if root == string(filepath.Separator) {
		return strings.HasPrefix(path, string(filepath.Separator))
	}
	return strings.HasPrefix(path, root+string(filepath.Separator))
}

func isHardDeniedPath(p string) bool {
	clean := filepath.Clean(p)
	for _, prefix := range fsHardDeniedPrefixes {
		if isWithinDir(clean, prefix) {
			return true
		}
	}
	return false
}

// isSensitivePath checks every segment, multi-segment subtree, exact filename,
// extension, SSH private key pattern, and secret pattern case-insensitively.
func isSensitivePath(p string) bool {
	clean := filepath.ToSlash(filepath.Clean(p))
	rawSegs := strings.Split(clean, "/")
	segs := make([]string, 0, len(rawSegs))
	for _, seg := range rawSegs {
		if seg == "" {
			continue
		}
		segs = append(segs, strings.ToLower(seg))
	}
	if len(segs) == 0 {
		return false
	}

	// 1. Blocked directory/subtree segments anywhere in the path.
	for i, seg := range segs {
		if _, blocked := fsBlockedDirSegments[seg]; blocked {
			return true
		}
		if i+1 < len(segs) {
			next := segs[i+1]
			for _, pair := range fsBlockedDirPairs {
				if seg == pair[0] && next == pair[1] {
					return true
				}
			}
		}
	}

	// 2. Specific multi-segment sensitive file paths (suffix match).
	for _, suffix := range fsBlockedExactRelPaths {
		if hasSegmentSuffix(segs, suffix) {
			return true
		}
	}

	// 3. Basename checks (exact names, .env*, SSH keys, extensions, glob patterns).
	base := segs[len(segs)-1]
	return isSensitiveBasename(base)
}

func isSensitiveBasename(lowerBase string) bool {
	if lowerBase == "" {
		return false
	}
	if _, blocked := fsBlockedExactBasenames[lowerBase]; blocked {
		return true
	}
	if lowerBase == ".env" || strings.HasPrefix(lowerBase, ".env.") {
		if _, allowed := fsAllowedEnvBasenames[lowerBase]; !allowed {
			return true
		}
		return false
	}

	ext := filepath.Ext(lowerBase)
	if _, blocked := fsBlockedExtensions[ext]; blocked {
		return true
	}

	// SSH private keys (allow .pub public keys).
	if ext != ".pub" && fsSSHPrivateKeyRe.MatchString(lowerBase) {
		return true
	}

	// service-account*.json
	if strings.HasPrefix(lowerBase, "service-account") && strings.HasSuffix(lowerBase, ".json") {
		return true
	}

	// *secret*key*
	if idx := strings.Index(lowerBase, "secret"); idx >= 0 && strings.Contains(lowerBase[idx+len("secret"):], "key") {
		return true
	}

	return false
}

func hasSegmentSuffix(segs, suffix []string) bool {
	if len(segs) < len(suffix) {
		return false
	}
	offset := len(segs) - len(suffix)
	for i := range suffix {
		if segs[offset+i] != suffix[i] {
			return false
		}
	}
	return true
}

func resolveExistingAncestor(p string) (string, bool) {
	cur := filepath.Clean(p)
	var suffix []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{filepath.Clean(resolved)}, suffix...)
			return filepath.Clean(filepath.Join(parts...)), true
		}
	}
}

func resolveDanglingSymlinkTarget(linkPath string) (string, bool) {
	cur := filepath.Clean(linkPath)
	for depth := 0; depth < 16; depth++ {
		st, err := os.Lstat(cur)
		if err != nil {
			if resolved, ok := resolveExistingAncestor(cur); ok {
				return resolved, true
			}
			return cur, true
		}
		if st.Mode()&os.ModeSymlink == 0 {
			if resolved, err := filepath.EvalSymlinks(cur); err == nil {
				return filepath.Clean(resolved), true
			}
			return cur, true
		}
		target, err := os.Readlink(cur)
		if err != nil {
			return "", false
		}
		if !filepath.IsAbs(target) {
			parent := filepath.Dir(cur)
			if rp, err := filepath.EvalSymlinks(parent); err == nil {
				parent = rp
			}
			target = filepath.Join(parent, target)
		}
		cur = filepath.Clean(target)
	}
	return "", false
}

// ---------- Classification & Magic-Byte Detection ----------

// detectVerifiedRasterImageMIME returns (mime, true) ONLY when magic bytes
// prove a safe raster image format (PNG, JPEG, GIF, WebP, ICO, AVIF).
func detectVerifiedRasterImageMIME(head []byte) (string, bool) {
	if len(head) >= len(pngMagicHeader) && bytes.Equal(head[:len(pngMagicHeader)], pngMagicHeader) {
		return "image/png", true
	}
	if len(head) >= 3 && head[0] == 0xff && head[1] == 0xd8 && head[2] == 0xff {
		return "image/jpeg", true
	}
	if len(head) >= 6 && (string(head[:6]) == "GIF87a" || string(head[:6]) == "GIF89a") {
		return "image/gif", true
	}
	if len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WEBP" {
		return "image/webp", true
	}
	if len(head) >= 4 && head[0] == 0x00 && head[1] == 0x00 && head[2] == 0x01 && head[3] == 0x00 {
		return "image/x-icon", true
	}
	if isAVIFMagic(head) {
		return "image/avif", true
	}
	return "", false
}

func isAVIFMagic(head []byte) bool {
	if len(head) < 12 || string(head[4:8]) != "ftyp" {
		return false
	}
	major := string(head[8:12])
	if major == "avif" || major == "avis" {
		return true
	}
	boxSize := int(binary.BigEndian.Uint32(head[0:4]))
	if boxSize <= 16 || boxSize > len(head) {
		boxSize = len(head)
	}
	for off := 16; off+4 <= boxSize; off += 4 {
		brand := string(head[off : off+4])
		if brand == "avif" || brand == "avis" {
			return true
		}
	}
	return false
}

func isPDFMagic(head []byte) bool {
	return bytes.HasPrefix(head, []byte("%PDF-"))
}

// classifyFileContent determines the canonical FsKind, MIME type, and whether
// the payload is a magic-verified safe raster image.
func classifyFileContent(name string, head []byte) (kind FsKind, mimeType string, isSafeRaster bool) {
	if rasterMIME, ok := detectVerifiedRasterImageMIME(head); ok {
		return FsKindImage, rasterMIME, true
	}

	ext := strings.ToLower(filepath.Ext(name))
	detected := ""
	if len(head) > 0 {
		detected = normalizeMIMEType(http.DetectContentType(head))
	}

	if isPDFMagic(head) {
		return FsKindPDF, "application/pdf", false
	}

	if ext == ".svg" && isTextData(head) {
		return FsKindSVG, "image/svg+xml", false
	}
	if (ext == ".html" || ext == ".htm") && isTextData(head) {
		return FsKindHTML, "text/html; charset=utf-8", false
	}

	if audioMIME, ok := audioMIMEByExt(ext); ok {
		return FsKindAudio, audioMIME, false
	}
	if strings.HasPrefix(detected, "audio/") {
		return FsKindAudio, detected, false
	}

	if videoMIME, ok := videoMIMEByExt(ext); ok {
		return FsKindVideo, videoMIME, false
	}
	if strings.HasPrefix(detected, "video/") {
		return FsKindVideo, detected, false
	}

	if (ext == ".md" || ext == ".mdx" || ext == ".markdown") && isTextData(head) {
		return FsKindMarkdown, "text/markdown; charset=utf-8", false
	}

	if isTextData(head) {
		return FsKindText, textMIMEForExt(ext, detected), false
	}

	if detected != "" && !isSafeRasterImageMIME(detected) && detected != "image/x-icon" && detected != "image/avif" {
		return FsKindBinary, detected, false
	}
	return FsKindBinary, "application/octet-stream", false
}

func classifyByExtension(name string) (FsKind, string) {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".png":
		return FsKindImage, "image/png"
	case ".jpg", ".jpeg":
		return FsKindImage, "image/jpeg"
	case ".gif":
		return FsKindImage, "image/gif"
	case ".webp":
		return FsKindImage, "image/webp"
	case ".avif":
		return FsKindImage, "image/avif"
	case ".ico":
		return FsKindImage, "image/x-icon"
	case ".svg":
		return FsKindSVG, "image/svg+xml"
	case ".md", ".mdx", ".markdown":
		return FsKindMarkdown, "text/markdown; charset=utf-8"
	case ".html", ".htm":
		return FsKindHTML, "text/html; charset=utf-8"
	case ".pdf":
		return FsKindPDF, "application/pdf"
	}
	if m, ok := audioMIMEByExt(ext); ok {
		return FsKindAudio, m
	}
	if m, ok := videoMIMEByExt(ext); ok {
		return FsKindVideo, m
	}
	switch ext {
	case ".zip", ".tar", ".gz", ".tgz", ".bz2", ".xz", ".7z", ".rar",
		".wasm", ".exe", ".dll", ".so", ".dylib", ".a", ".o", ".bin",
		".dmg", ".iso", ".img", ".ttf", ".otf", ".woff", ".woff2", ".eot",
		".db", ".sqlite", ".sqlite3", ".pyc", ".class", ".jar", ".parquet":
		return FsKindBinary, "application/octet-stream"
	}
	return FsKindText, textMIMEForExt(ext, "")
}

func audioMIMEByExt(ext string) (string, bool) {
	switch ext {
	case ".mp3":
		return "audio/mpeg", true
	case ".wav":
		return "audio/wav", true
	case ".ogg", ".oga":
		return "audio/ogg", true
	case ".flac":
		return "audio/flac", true
	case ".m4a":
		return "audio/mp4", true
	case ".aac":
		return "audio/aac", true
	case ".opus":
		return "audio/opus", true
	case ".weba":
		return "audio/webm", true
	default:
		return "", false
	}
}

func videoMIMEByExt(ext string) (string, bool) {
	switch ext {
	case ".mp4", ".m4v":
		return "video/mp4", true
	case ".webm":
		return "video/webm", true
	case ".mov":
		return "video/quicktime", true
	case ".ogv":
		return "video/ogg", true
	case ".mkv":
		return "video/x-matroska", true
	default:
		return "", false
	}
}

func textMIMEForExt(ext, detected string) string {
	switch ext {
	case ".json":
		return "application/json; charset=utf-8"
	case ".jsonl", ".ndjson":
		return "application/x-ndjson; charset=utf-8"
	case ".csv":
		return "text/csv; charset=utf-8"
	case ".tsv":
		return "text/tab-separated-values; charset=utf-8"
	case ".yaml", ".yml":
		return "text/yaml; charset=utf-8"
	case ".toml":
		return "application/toml; charset=utf-8"
	case ".xml":
		return "application/xml; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs", ".cjs":
		return "text/javascript; charset=utf-8"
	case ".ts", ".mts", ".cts", ".tsx", ".jsx":
		return "text/plain; charset=utf-8"
	case ".go", ".rs", ".py", ".rb", ".sh", ".bash", ".zsh", ".sql", ".svelte", ".vue", ".txt", ".log", ".ini", ".conf":
		return "text/plain; charset=utf-8"
	}
	if ext != "" {
		if byExt := normalizeMIMEType(mime.TypeByExtension(ext)); byExt != "" &&
			!isSafeRasterImageMIME(byExt) && byExt != "image/x-icon" && byExt != "image/avif" && byExt != "application/pdf" {
			return byExt
		}
	}
	if detected != "" && strings.HasPrefix(detected, "text/") {
		return detected + "; charset=utf-8"
	}
	return "text/plain; charset=utf-8"
}

func isTextData(head []byte) bool {
	if len(head) == 0 {
		return true
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	trimmed := trimIncompleteUTF8(head)
	if !utf8.Valid(trimmed) {
		return false
	}
	controlCount := 0
	for _, b := range trimmed {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\f' && b != '\b' && b != 0x1b {
			controlCount++
		}
	}
	return controlCount*10 <= len(trimmed)
}

func trimIncompleteUTF8(b []byte) []byte {
	// Trim up to 3 trailing bytes if they form a truncated multi-byte UTF-8 sequence.
	for trim := 0; trim < 4 && trim < len(b); trim++ {
		candidate := b[:len(b)-trim]
		if utf8.Valid(candidate) {
			return candidate
		}
	}
	return b
}

func decodeFsImageDimensions(f *os.File, mimeType string) (int, int) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, 0
	}
	if mimeType == "image/webp" {
		head := make([]byte, 32)
		n, _ := io.ReadFull(f, head)
		return parseWebPDimensions(head[:n])
	}
	if mimeType != "image/png" && mimeType != "image/jpeg" && mimeType != "image/gif" {
		return 0, 0
	}
	cfg, format, err := image.DecodeConfig(f)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0
	}
	switch mimeType {
	case "image/png":
		if format != "png" {
			return 0, 0
		}
	case "image/jpeg":
		if format != "jpeg" {
			return 0, 0
		}
	case "image/gif":
		if format != "gif" {
			return 0, 0
		}
	}
	return cfg.Width, cfg.Height
}

// ---------- Directory, Siblings, Breadcrumbs & Git Helpers ----------

func buildDirFsEntry(machine, name, childPath string, linfo os.FileInfo, isSym bool, roots fsRootSet) (FsEntry, bool) {
	entry := FsEntry{
		Name:        name,
		Path:        childPath,
		DisplayPath: formatDisplayPath(childPath, roots),
		IsSymlink:   isSym,
	}

	// Sensitive check on logical path first.
	if isHardDeniedPath(childPath) || isSensitivePath(childPath) {
		entry.Blocked = true
		if linfo.IsDir() {
			entry.Kind = FsKindDir
		} else {
			entry.Kind = FsKindBinary
		}
		return entry, true
	}

	targetInfo := linfo
	targetPath := childPath
	if isSym {
		realTarget, err := filepath.EvalSymlinks(childPath)
		if err != nil {
			// Dangling symlink: if it points outside allowlist or to a sensitive target, flag blocked.
			if dangling, ok := resolveDanglingSymlinkTarget(childPath); ok {
				if isHardDeniedPath(dangling) || !roots.containsCanonical(dangling) || isSensitivePath(dangling) {
					entry.Blocked = true
					entry.Kind = FsKindBinary
					return entry, true
				}
			}
			// Broken internal symlink: omit from listing.
			return FsEntry{}, false
		}
		realTarget = filepath.Clean(realTarget)
		if isHardDeniedPath(realTarget) || !roots.containsCanonical(realTarget) || isSensitivePath(realTarget) {
			entry.Blocked = true
			entry.Kind = FsKindBinary
			return entry, true
		}
		st, err := os.Stat(realTarget)
		if err != nil {
			return FsEntry{}, false
		}
		targetInfo = st
		targetPath = realTarget
	}

	if targetInfo.IsDir() {
		entry.Kind = FsKindDir
		entry.SizeBytes = targetInfo.Size()
		entry.Mtime = targetInfo.ModTime().UTC().Format(time.RFC3339)
		entry.MIME = "inode/directory"
		return entry, true
	}

	if !targetInfo.Mode().IsRegular() {
		// Hide FIFOs, sockets, and device nodes from directory listings.
		return FsEntry{}, false
	}

	kind, mimeType := classifyByExtension(name)
	entry.Kind = kind
	entry.MIME = mimeType
	entry.SizeBytes = targetInfo.Size()
	entry.Mtime = targetInfo.ModTime().UTC().Format(time.RFC3339)
	entry.RawURL = fsRawURL(machine, targetPath)
	return entry, true
}

func collectImageSiblings(machine, realFilePath string, roots fsRootSet) []FsEntry {
	parentDir := filepath.Dir(realFilePath)
	if isHardDeniedPath(parentDir) || !roots.containsCanonical(parentDir) || isSensitivePath(parentDir) {
		return nil
	}
	dirEntries, err := os.ReadDir(parentDir)
	if err != nil {
		return nil
	}
	includeHidden := strings.HasPrefix(filepath.Base(realFilePath), ".")
	all := make([]FsEntry, 0, 16)
	for _, de := range dirEntries {
		name := de.Name()
		if !includeHidden && strings.HasPrefix(name, ".") {
			continue
		}
		childPath := filepath.Join(parentDir, name)
		linfo, err := de.Info()
		if err != nil {
			continue
		}
		isSym := linfo.Mode()&os.ModeSymlink != 0
		entry, ok := buildDirFsEntry(machine, name, childPath, linfo, isSym, roots)
		if !ok || entry.Blocked {
			continue
		}
		if entry.Kind != FsKindImage && entry.Kind != FsKindSVG {
			continue
		}
		all = append(all, entry)
	}
	sortFsEntries(all)
	if len(all) <= fsMaxImageSiblings {
		return all
	}
	// Center window around the currently viewed image when a directory has >100 images.
	curIdx := 0
	for i, e := range all {
		if e.Path == realFilePath {
			curIdx = i
			break
		}
	}
	start := curIdx - fsMaxImageSiblings/2
	if start < 0 {
		start = 0
	}
	if start+fsMaxImageSiblings > len(all) {
		start = len(all) - fsMaxImageSiblings
	}
	return all[start : start+fsMaxImageSiblings]
}

func sortFsEntries(entries []FsEntry) {
	sort.Slice(entries, func(i, j int) bool {
		iDir := entries[i].Kind == FsKindDir
		jDir := entries[j].Kind == FsKindDir
		if iDir != jDir {
			return iDir
		}
		li := strings.ToLower(entries[i].Name)
		lj := strings.ToLower(entries[j].Name)
		if li != lj {
			return li < lj
		}
		return entries[i].Name < entries[j].Name
	})
}

func formatDisplayPath(realPath string, roots fsRootSet) string {
	if roots.canonicalHome != "" && isWithinDir(realPath, roots.canonicalHome) {
		if realPath == roots.canonicalHome {
			return "~"
		}
		if rel, err := filepath.Rel(roots.canonicalHome, realPath); err == nil {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(realPath)
}

func formatLogicalDisplayPath(logical, homeDir string, roots fsRootSet) string {
	cleanHome := ""
	if homeDir != "" {
		cleanHome = filepath.Clean(absOr(homeDir))
	}
	if cleanHome != "" && isWithinDir(logical, cleanHome) {
		if logical == cleanHome {
			return "~"
		}
		if rel, err := filepath.Rel(cleanHome, logical); err == nil {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return formatDisplayPath(logical, roots)
}

func buildLogicalBreadcrumbs(logical, homeDir string, roots fsRootSet) []FsBreadcrumb {
	var rootName, rootPath string
	cleanHome := ""
	if homeDir != "" {
		cleanHome = filepath.Clean(absOr(homeDir))
	}
	switch {
	case cleanHome != "" && isWithinDir(logical, cleanHome):
		rootName = "~"
		rootPath = cleanHome
	case roots.canonicalHome != "" && isWithinDir(logical, roots.canonicalHome):
		rootName = "~"
		rootPath = roots.canonicalHome
	case isWithinDir(logical, "/tmp"):
		rootName = "/tmp"
		rootPath = "/tmp"
	case roots.canonicalTmp != "" && isWithinDir(logical, roots.canonicalTmp):
		rootName = "/tmp"
		rootPath = roots.canonicalTmp
	default:
		bestLen := -1
		for _, r := range append(append([]string(nil), roots.logicalRoots...), roots.canonRoots...) {
			if isWithinDir(logical, r) && len(r) > bestLen {
				bestLen = len(r)
				rootPath = r
				rootName = filepath.Base(r)
			}
		}
	}
	if rootPath == "" {
		return []FsBreadcrumb{{Name: filepath.Base(logical), Path: logical}}
	}
	crumbs := []FsBreadcrumb{{Name: rootName, Path: rootPath}}
	if logical == rootPath {
		return crumbs
	}
	rel, err := filepath.Rel(rootPath, logical)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return crumbs
	}
	cur := rootPath
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		crumbs = append(crumbs, FsBreadcrumb{Name: seg, Path: cur})
	}
	return crumbs
}

func formatEntryName(realPath string, roots fsRootSet) string {
	if roots.canonicalHome != "" && realPath == roots.canonicalHome {
		return "~"
	}
	if roots.canonicalTmp != "" && realPath == roots.canonicalTmp {
		return "/tmp"
	}
	return filepath.Base(realPath)
}

func computeParentPath(realPath string, roots fsRootSet) string {
	if roots.canonicalHome != "" && realPath == roots.canonicalHome {
		return ""
	}
	if roots.canonicalTmp != "" && realPath == roots.canonicalTmp {
		return ""
	}
	parent := filepath.Dir(realPath)
	if parent == realPath {
		return ""
	}
	if isHardDeniedPath(parent) || !roots.containsCanonical(parent) || isSensitivePath(parent) {
		return ""
	}
	return parent
}

func buildBreadcrumbs(realPath string, roots fsRootSet) []FsBreadcrumb {
	// Prefer ~ root first, then /tmp, then longest matching repo/worktree root.
	var rootName, rootPath string
	switch {
	case roots.canonicalHome != "" && isWithinDir(realPath, roots.canonicalHome):
		rootName = "~"
		rootPath = roots.canonicalHome
	case roots.canonicalTmp != "" && isWithinDir(realPath, roots.canonicalTmp):
		rootName = "/tmp"
		rootPath = roots.canonicalTmp
	default:
		bestLen := -1
		for _, r := range roots.canonRoots {
			if isWithinDir(realPath, r) && len(r) > bestLen {
				bestLen = len(r)
				rootPath = r
				rootName = filepath.Base(r)
			}
		}
	}
	if rootPath == "" {
		return []FsBreadcrumb{{Name: filepath.Base(realPath), Path: realPath}}
	}

	crumbs := []FsBreadcrumb{{Name: rootName, Path: rootPath}}
	if realPath == rootPath {
		return crumbs
	}
	rel, err := filepath.Rel(rootPath, realPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return crumbs
	}
	cur := rootPath
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		crumbs = append(crumbs, FsBreadcrumb{Name: seg, Path: cur})
	}
	return crumbs
}

func resolveGitWorktreeContext(realPath string, worktrees []Worktree) (wtPath, relPath, canonWT string) {
	bestLen := -1
	for _, wt := range worktrees {
		if wt.Path == "" {
			continue
		}
		cwt := filepath.Clean(wt.Path)
		if resolved, err := filepath.EvalSymlinks(cwt); err == nil && resolved != "" {
			cwt = filepath.Clean(resolved)
		}
		if isWithinDir(realPath, cwt) && len(cwt) > bestLen {
			bestLen = len(cwt)
			wtPath = wt.Path
			canonWT = cwt
		}
	}
	if canonWT == "" {
		return "", "", ""
	}
	rel, err := filepath.Rel(canonWT, realPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return wtPath, "", canonWT
	}
	return wtPath, filepath.ToSlash(rel), canonWT
}

func resolveGitFileStatus(ctx context.Context, realPath string, worktrees []Worktree) (wtPath, relPath, status string) {
	wtPath, relPath, canonWT := resolveGitWorktreeContext(realPath, worktrees)
	if canonWT == "" || relPath == "" {
		return wtPath, relPath, ""
	}
	gctx, cancel := context.WithTimeout(ctx, fsGitStatusTimeout)
	defer cancel()
	out, err := runGit(gctx, canonWT, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--", relPath)
	if err != nil || len(out) < 4 {
		return wtPath, relPath, ""
	}
	x := out[0]
	y := out[1]
	switch {
	case x == '?' && y == '?':
		status = "U"
	case x == 'A' || y == 'A':
		status = "A"
	case x == 'D' || y == 'D':
		status = "D"
	case x != ' ' || y != ' ':
		status = "M"
	}
	return wtPath, relPath, status
}

// ---------- Utility Helpers ----------

func fsRawURL(machine, canonicalPath string) string {
	return fmt.Sprintf("/api/v1/machines/%s/fs/raw?path=%s", url.PathEscape(machine), url.QueryEscape(canonicalPath))
}

func buildFSETag(prefix string, st os.FileInfo, isDir, showHidden bool, offset, limit int) string {
	var ino uint64
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys != nil {
		ino = sys.Ino
	}
	if isDir {
		return fmt.Sprintf("\"%s-%x-%x-%x-%t-%d-%d\"", prefix, ino, st.Size(), st.ModTime().UnixNano(), showHidden, offset, limit)
	}
	return fmt.Sprintf("\"%s-%x-%x-%x\"", prefix, ino, st.Size(), st.ModTime().UnixNano())
}

func etagMatches(ifNoneMatch, etag string) bool {
	if strings.TrimSpace(ifNoneMatch) == "" || etag == "" {
		return false
	}
	target := stripWeakETagPrefix(etag)
	for _, part := range strings.Split(ifNoneMatch, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" {
			return true
		}
		if stripWeakETagPrefix(cand) == target {
			return true
		}
	}
	return false
}

func stripWeakETagPrefix(tag string) string {
	tag = strings.TrimSpace(tag)
	if strings.HasPrefix(tag, "W/") || strings.HasPrefix(tag, "w/") {
		return strings.TrimSpace(tag[2:])
	}
	return tag
}

func countTextLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

func parseBoolParam(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func parseIntParam(v string, fallback, minVal, maxVal int) int {
	v = strings.TrimSpace(v)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	if n < minVal {
		return minVal
	}
	if n > maxVal {
		return maxVal
	}
	return n
}

func appendUniqueString(list []string, v string) []string {
	for _, item := range list {
		if item == v {
			return list
		}
	}
	return append(list, v)
}
