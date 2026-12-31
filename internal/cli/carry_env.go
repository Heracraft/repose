//go:build !desktopd

package cli

import (
	"archive/tar"
	"crypto/sha256"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// The .env part of the carry (I-197): gitignored `.env` and `.env.*` files
// anywhere in the checkout outside dependency directories, up to 1 MB
// each, laptop to guest over the sync's own ssh, mode 0600, never through
// the api. As with tool logins, a guest copy newer than the laptop's is
// kept and named. They are written at the end of the sync's apply, after
// the checkout, so the guest's .gitignore already covers them when an
// agent next stashes or cleans.
//
// Their contents never reach a log line; the CLI prints the count, and the
// name of a file it kept.

const envFileCap = 1 << 20

type envFile struct {
	Rel   string // slash-separated, relative to the checkout
	Body  []byte
	Mtime int64
}

// isEnvName is `.env` or `.env.<anything>`.
func isEnvName(base string) bool {
	return base == ".env" || strings.HasPrefix(base, ".env.")
}

// buildEnvCarry lists the checkout's ignored, untracked files (collapsing
// ignored directories, so a node_modules tree costs one line) and keeps
// the .env files among them, in every checked-out submodule too (I-263),
// with paths relative to the superproject.
func buildEnvCarry(repoDir string) ([]envFile, error) {
	files, err := envFilesIn(repoDir, "")
	if err != nil {
		return nil, err
	}
	for _, sub := range populatedSubmodules(repoDir) {
		more, err := envFilesIn(repoDir, sub.Path)
		if err != nil {
			return nil, err
		}
		files = append(files, more...)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
	return files, nil
}

// envFilesIn lists the .env files of the repository at top/sub ("" for
// top itself), as paths relative to top.
func envFilesIn(top, sub string) ([]envFile, error) {
	repoDir := filepath.Join(top, filepath.FromSlash(sub))
	out, err := gitCmdStdin(repoDir, "", "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return nil, err
	}
	var files []envFile
	for _, rel := range strings.Split(out, "\x00") {
		if rel == "" || strings.HasSuffix(rel, "/") || !isEnvName(path.Base(rel)) {
			continue
		}
		if skippedDir(rel) != "" || strings.HasPrefix(rel, "../") || path.IsAbs(rel) {
			continue
		}
		p := filepath.Join(repoDir, filepath.FromSlash(rel))
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() || info.Size() > envFileCap {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		files = append(files, envFile{Rel: path.Join(sub, rel), Body: b, Mtime: info.ModTime().Unix()})
	}
	return files, nil
}

// envHash is the marker for a set of .env files: names, times and bytes.
func envHash(files []envFile) string {
	var parts [][]byte
	for _, f := range files {
		parts = append(parts, []byte(f.Rel), []byte(fmt.Sprint(f.Mtime)), f.Body)
	}
	return carryHash(parts...)
}

// envPathsCheck is the probe's half of the env marker. The last carry
// listed its files in ~/.repose/env-paths as "<mtime> <path>", the mtime
// each had when the carry ended. When one is gone from the checkout
// (deleted in the guest, or a restore of an older snapshot) the probe
// says #envmissing and the marker is not trusted, so the set is sent
// again. When one is newer than recorded (edited in the guest while the
// laptop's copy did not change) it says "#envnewer <path>" and records
// the new mtime, so the laptop names the kept file once per change, not
// on every run (15-dev-ergonomics §6, DECISIONS I-215). A line without
// an mtime is the older paths-only shape; it is read as a path and
// rewritten with one. Run in the checkout.
const envPathsCheck = `if [ -f ~/.repose/env-paths ]; then
  : > ~/.repose/env-paths.new
  while IFS= read -r line; do
    m=${line%% *}; p=${line#* }
    case $m in ''|*[!0-9]*) m=; p=$line ;; esac
    if [ ! -e "$p" ]; then echo '#envmissing'; continue; fi
    now=$(stat -c %Y "$p")
    if [ -n "$m" ] && [ "$now" -gt "$m" ]; then printf '#envnewer %s\n' "$p"; fi
    printf '%s %s\n' "$now" "$p" >> ~/.repose/env-paths.new
  done < ~/.repose/env-paths
  mv -f ~/.repose/env-paths.new ~/.repose/env-paths
fi
`

// addEnvToApply puts the files in the apply's tar and returns the shell
// that writes them, or "" when the guest already has this exact set.
// The paths travel in a file, never on a command line.
func addEnvToApply(tw *tar.Writer, files []envFile, markers map[string]string) (string, error) {
	if len(files) == 0 {
		return "", nil
	}
	hash := envHash(files)
	if markers != nil && markers["env"] == hash {
		return "", nil
	}
	var list strings.Builder
	for i, f := range files {
		if err := tarAddBytes(tw, fmt.Sprintf("env/%d", i), f.Body); err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(&list, "%d %d %s\n", i, f.Mtime, f.Rel)
	}
	if err := tarAddBytes(tw, "env/list", []byte(list.String())); err != nil {
		return "", err
	}
	return `n=0
while IFS= read -r line; do
  i=${line%% *}; rest=${line#* }; m=${rest%% *}; p=${rest#* }
  if [ -e "$p" ] && [ "$(stat -c %Y "$p")" -gt "$m" ]; then echo "#kept $p"; continue; fi
  mkdir -p "$(dirname "$p")"
  install -m 0600 "$t/env/$i" "$p"
  touch -d "@$m" "$p"
  n=$((n+1))
done < "$t/env/list"
echo "#envfiles $n"
mkdir -p ~/.repose
cut -d' ' -f3- "$t/env/list" | while IFS= read -r p; do
  if [ -e "$p" ]; then printf '%s %s\n' "$(stat -c %Y "$p")" "$p"; fi
done > ~/.repose/env-paths
` + setMarker("env", hash), nil
}

// envRemoveList is the guest's half of the removal: one
// "<sha256> <path>" line per laptop .env file, paths relative to the
// checkout. Hashes only, never a value.
func envRemoveList(files []envFile) []byte {
	var list strings.Builder
	for _, f := range files {
		_, _ = fmt.Fprintf(&list, "%x %s\n", sha256.Sum256(f.Body), f.Rel)
	}
	return []byte(list.String())
}

// envRemoveScript runs in the checkout with the list at "$t/env/rm": it
// removes each copy whose SHA-256 is the laptop file's, names the ones
// that differ (edited on the machine), then forgets the carry (marker and
// env-paths), so turning env back on sends the set again.
const envRemoveScript = `n=0
while IFS= read -r line; do
  s=${line%% *}; p=${line#* }
  [ -f "$p" ] || continue
  if [ "$(sha256sum "$p" | cut -c1-64)" = "$s" ]; then rm -f "$p"; n=$((n+1)); else echo "#envleft $p"; fi
done < "$t/env/rm"
echo "#envremoved $n"
rm -f ~/.repose/env-paths ` + carryMarkerDir + `/env
`

// addEnvRemoveToApply is the apply's .env part when config.toml leaves the
// files on the laptop (DECISIONS I-422). It is "" when no earlier carry
// wrote files here (carried false).
func addEnvRemoveToApply(tw *tar.Writer, files []envFile, carried bool) (string, error) {
	if !carried {
		return "", nil
	}
	if err := tarAddBytes(tw, "env/rm", envRemoveList(files)); err != nil {
		return "", err
	}
	return envRemoveScript, nil
}

// envCloudKeyNames lists high-signal cloud credential variable names
// covered by repose's seven built-in connectors (AWS, Cloudflare, GitHub,
// GCP, Azure, Grafana, Coolify).
var envCloudKeyNames = map[string]bool{
	// AWS
	"AWS_ACCESS_KEY_ID":     true,
	"AWS_SECRET_ACCESS_KEY": true,
	"AWS_SESSION_TOKEN":     true,
	// Cloudflare
	"CLOUDFLARE_API_TOKEN": true,
	"CLOUDFLARE_API_KEY":   true,
	"CF_API_TOKEN":         true,
	"CF_API_KEY":           true,
	// GitHub
	"GITHUB_TOKEN": true,
	"GH_TOKEN":     true,
	"GITHUB_PAT":   true,
	// GCP
	"GOOGLE_APPLICATION_CREDENTIALS": true,
	"GCP_SERVICE_ACCOUNT_KEY":        true,
	"GOOGLE_CLOUD_KEYFILE_JSON":      true,
	// Azure
	"AZURE_CLIENT_SECRET": true,
	"ARM_CLIENT_SECRET":   true,
	// Grafana
	"GRAFANA_SERVICE_ACCOUNT_TOKEN": true,
	"GRAFANA_API_KEY":               true,
	// Coolify
	"COOLIFY_API_TOKEN": true,
	"COOLIFY_TOKEN":     true,
}

// envCloudKeyValuePrefixes matches token formats that identify a cloud
// credential even under a custom variable name.
var envCloudKeyValuePrefixes = []string{
	"ghp_",
	"github_pat_",
	"gho_",
	"ghs_",
	"glsa_",
}

// envCloudKeyExcludedNames lists non-secret configuration variables that
// never hold credentials.
var envCloudKeyExcludedNames = map[string]bool{
	"AWS_REGION":            true,
	"AWS_ENDPOINT_URL":      true,
	"CLOUDFLARE_ACCOUNT_ID": true,
	"AZURE_TENANT_ID":       true,
	"AZURE_CLIENT_ID":       true,
	"GRAFANA_URL":           true,
	"COOLIFY_URL":           true,
}

var envCloudKeyExcludedPrefixes = []string{
	"NEXT_PUBLIC_",
	"VITE_",
}

var envExampleSuffixes = []string{
	".example",
	".sample",
	".template",
	".dist",
}

func isEnvExampleFile(rel string) bool {
	base := strings.ToLower(path.Base(rel))
	for _, sfx := range envExampleSuffixes {
		if strings.HasSuffix(base, sfx) {
			return true
		}
	}
	return false
}

func isEnvPlaceholder(val string) bool {
	v := strings.TrimSpace(val)
	if v == "" {
		return true
	}
	if (strings.HasPrefix(v, "<") && strings.HasSuffix(v, ">")) ||
		(strings.HasPrefix(v, "${") && strings.HasSuffix(v, "}")) {
		return true
	}
	lower := strings.ToLower(v)
	if strings.HasPrefix(lower, "repose-connector-placeholder") {
		return true
	}
	switch lower {
	case "changeme", "change_me", "change-me", "placeholder", "todo":
		return true
	}
	if strings.HasPrefix(lower, "your_") || strings.HasPrefix(lower, "your-") {
		return true
	}
	if len(lower) >= 3 && strings.Trim(lower, "x") == "" {
		return true
	}
	return false
}

func isEnvCloudKeyExcluded(upperName string) bool {
	if envCloudKeyExcludedNames[upperName] {
		return true
	}
	for _, pfx := range envCloudKeyExcludedPrefixes {
		if strings.HasPrefix(upperName, pfx) {
			return true
		}
	}
	return false
}

func isEnvCloudKey(upperName, val string) bool {
	if envCloudKeyNames[upperName] {
		return true
	}
	for _, pfx := range envCloudKeyValuePrefixes {
		if strings.HasPrefix(val, pfx) && len(val) > len(pfx) {
			return true
		}
	}
	return false
}

const envCloudKeyMaxVars = 4

// scanEnvCloudKeys inspects carried .env files for high-signal cloud
// credentials across the seven built-in connectors (DECISIONS I-2805) and
// returns one non-blocking warning line, or "" when none match. Parse errors
// are ignored silently and secret values never appear in the returned line.
func scanEnvCloudKeys(files []envFile) string {
	var matchedFiles []string
	var matchedVars []string
	seenFile := map[string]bool{}
	seenVar := map[string]bool{}

	for _, f := range files {
		if isEnvExampleFile(f.Rel) {
			continue
		}
		entries, err := parseDotenv(string(f.Body))
		if err != nil {
			continue
		}
		fileMatched := false
		for _, en := range entries {
			val := strings.TrimSpace(en.Value)
			if isEnvPlaceholder(val) {
				continue
			}
			upper := strings.ToUpper(strings.TrimSpace(en.Name))
			if upper == "" || isEnvCloudKeyExcluded(upper) {
				continue
			}
			if !isEnvCloudKey(upper, val) {
				continue
			}
			fileMatched = true
			if !seenVar[upper] {
				seenVar[upper] = true
				matchedVars = append(matchedVars, en.Name)
			}
		}
		if fileMatched {
			rel := f.Rel
			if rel == "" {
				rel = ".env"
			}
			if !seenFile[rel] {
				seenFile[rel] = true
				matchedFiles = append(matchedFiles, rel)
			}
		}
	}
	if len(matchedVars) == 0 {
		return ""
	}

	var filePart, verb string
	switch len(matchedFiles) {
	case 1:
		filePart = matchedFiles[0]
		verb = "has"
	case 2:
		filePart = matchedFiles[0] + " and " + matchedFiles[1]
		verb = "have"
	case 3:
		filePart = matchedFiles[0] + ", " + matchedFiles[1] + " and " + matchedFiles[2]
		verb = "have"
	default:
		filePart = fmt.Sprintf("%s, %s and %d more", matchedFiles[0], matchedFiles[1], len(matchedFiles)-2)
		verb = "have"
	}

	var varPart string
	if len(matchedVars) <= envCloudKeyMaxVars {
		varPart = strings.Join(matchedVars, ", ")
	} else {
		varPart = fmt.Sprintf("%s and %d more", strings.Join(matchedVars[:envCloudKeyMaxVars], ", "), len(matchedVars)-envCloudKeyMaxVars)
	}

	return fmt.Sprintf("Warning: %s %s cloud keys (%s). Use `repose connectors` instead of copying them into the machine, or disable .env copy with `repose secrets choose --off env`.", filePart, verb, varPart)
}
