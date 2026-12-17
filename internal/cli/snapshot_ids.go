//go:build !desktopd

package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// Short ids (DECISIONS I-619). Snapshot and revision ids are UUIDv7: the
// first characters are a timestamp that changes about once a minute, so
// two snapshots of one afternoon share their first eight. Tables show the
// random last eight, as `repose questions` does, and every command that
// takes such an id takes the whole id, its end or its start.

// minIDPart is the shortest end or start of an id a command takes.
const minIDPart = 4

// matchID returns the ids that part names: the one equal to it, else
// each that ends with it, starts with it, or whose shown form (its last
// eight, shortID) starts with it (ENG-218). A part that starts one id and
// ends, or starts the shown form of, another names both: the start of an
// id is a timestamp that snapshots minutes apart share, and picking
// either one could restore the wrong snapshot over a project, so the
// caller lists them and picks none (ENG-410).
func matchID(ids []string, part string) []string {
	part = strings.ToLower(strings.TrimSpace(part))
	for _, id := range ids {
		if id == part {
			return []string{id}
		}
	}
	if len(part) < minIDPart {
		return nil
	}
	var out []string
	for _, id := range ids {
		if strings.HasSuffix(id, part) || strings.HasPrefix(id, part) || strings.HasPrefix(shortID(id), part) {
			out = append(out, id)
		}
	}
	return out
}

// ambiguousSnapshot is the refusal for a part that names several of the
// project's snapshots: each one it names, as the list shows it, so the
// user can copy one (ENG-410).
func ambiguousSnapshot(part, of string, hits []string, snaps []Snapshot) error {
	taken := map[string]time.Time{}
	for _, s := range snaps {
		taken[s.ID] = s.CreatedAt
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s names %d snapshots of %s. Give one of these:", part, len(hits), of)
	for _, id := range hits {
		fmt.Fprintf(&b, "\n  %s  %s", shortID(id), taken[id].Local().Format("2006-01-02 15:04:05"))
	}
	return exitf(ExitUsage, "%s", b.String())
}

// resolveSnapshotID is the full id of the project's snapshot that idArg
// names. A full id passes as it is, with no extra call; the api answers
// for one that does not exist.
func resolveSnapshotID(ctx context.Context, e *Env, projectArg, idArg string) (string, error) {
	if looksLikeUUID(idArg) {
		return idArg, nil
	}
	project, err := projectForSnapshots(ctx, e, projectArg)
	if err != nil {
		return "", err
	}
	snaps, err := e.Client.ListSnapshots(ctx, project.ID)
	if err != nil {
		return "", err
	}
	ids := make([]string, len(snaps))
	for i, s := range snaps {
		ids[i] = s.ID
	}
	switch hits := matchID(ids, idArg); len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", exitf(ExitUsage, "%s has no snapshot %s. `repose snapshots list %s` lists them.", project.Slug, idArg, project.Slug)
	default:
		return "", ambiguousSnapshot(idArg, project.Slug, hits, snaps)
	}
}

// completeSnapshotRestore completes `snapshots restore [PROJECT]
// SNAPSHOT_ID`: projects and the checkout's snapshots first, then the
// named project's snapshots.
func completeSnapshotRestore(env func() (*Env, error), g *globalFlags) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		switch len(args) {
		case 0:
			return append(projectSlugsForCompletion(env), snapshotIDsForCompletion(env, g.project)...), cobra.ShellCompDirectiveNoFileComp
		case 1:
			return snapshotIDsForCompletion(env, args[0]), cobra.ShellCompDirectiveNoFileComp
		}
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
}

// snapshotIDsForCompletion is the project's snapshot ids, newest first
// (two seconds at most, a shell is waiting).
func snapshotIDsForCompletion(env func() (*Env, error), projectArg string) []string {
	e, err := env()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	project, err := projectForSnapshots(ctx, e, projectArg)
	if err != nil {
		return nil
	}
	snaps, err := e.Client.ListSnapshots(ctx, project.ID)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(snaps))
	for _, s := range snaps {
		out = append(out, s.ID)
	}
	return out
}

// revisionIDsForCompletion is the project's revisions that built, for
// `config apply --revision`.
func revisionIDsForCompletion(env func() (*Env, error), projectArg string) []string {
	e, err := env()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	project, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return nil
	}
	revs, err := e.Client.ListRevisions(ctx, project.ID)
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range revs {
		if r.Status == "built" || r.Status == "applied" {
			out = append(out, r.ID)
		}
	}
	return out
}
