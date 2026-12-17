//go:build !desktopd

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// selfProjectInfo is the subset of ~/.repose/project.json that identifies
// the guest machine the CLI is running inside (DECISIONS I-2583).
type selfProjectInfo struct {
	ProjectID string `json:"project_id"`
	Slug      string `json:"slug"`
}

// selfGuestIdentity reads <homeDir>/.repose/project.json and returns the
// guest's project ID and slug. Missing, unreadable, or invalid files return
// empty strings so laptops and isolated tests never false-trigger.
func selfGuestIdentity(homeDir string) (projectID, slug string) {
	if homeDir == "" {
		return "", ""
	}
	raw, err := os.ReadFile(filepath.Join(homeDir, ".repose", "project.json"))
	if err != nil {
		return "", ""
	}
	var info selfProjectInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return "", ""
	}
	return strings.TrimSpace(info.ProjectID), strings.TrimSpace(info.Slug)
}

// isSelfGuest reports whether p is the guest identified by selfID/selfSlug.
// When selfID is present, ID match is authoritative; slug match is only used
// as a fallback when project.json carries no project_id.
func isSelfGuest(selfID, selfSlug string, p *Project) bool {
	if p == nil {
		return false
	}
	if selfID != "" {
		return p.ID == selfID
	}
	return selfSlug != "" && p.Slug == selfSlug
}

// selfGuestIdentity returns the guest identity for e, using e.HomeDir when set
// and falling back to os.UserHomeDir() when e.HomeDir is empty.
func (e *Env) selfGuestIdentity() (projectID, slug string) {
	if e == nil {
		return "", ""
	}
	home := e.HomeDir
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", ""
		}
	}
	return selfGuestIdentity(home)
}

// refuseSelfTarget returns an ExitUsage error if any resolved project is the
// guest machine the CLI is currently running inside (DECISIONS I-2583).
// Never bypassed by --yes or non-TTY execution.
func refuseSelfTarget(e *Env, projects []*Project, action string) error {
	if e == nil {
		return nil
	}
	selfID, selfSlug := e.selfGuestIdentity()
	if selfID == "" && selfSlug == "" {
		return nil
	}
	for _, p := range projects {
		if isSelfGuest(selfID, selfSlug, p) {
			slug := p.Slug
			if slug == "" {
				slug = selfSlug
			}
			if slug == "" {
				slug = p.ID
			}
			return exitf(ExitUsage, "Cannot %s %s from inside %s. Run this from your laptop or the dashboard.", action, slug, slug)
		}
	}
	return nil
}
