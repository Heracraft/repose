package ops

import (
	"context"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
)

// hostd's codes for a base image that did not reach the host (grpc-hostd.md,
// DECISIONS I-2677). `internal` with one of the two texts below is a file the
// source does not have or has wrong and, from a hostd before the codes, any
// download that failed.
const (
	codeBaseDownload = "base_download_failed"
	codeBaseNoRoom   = "base_no_room"

	oldBaseFetch    = "base image fetch failed"
	oldBaseChecksum = "base image checksum mismatch"
)

// baseError is the sentence for a create or start that waited for Ubuntu and
// did not get it: what did not work, on which host, and the one thing to do.
// Only the account's own host is named; the rest is ours to mend.
func (e *Engine) baseError(ctx context.Context, op *store.Op, code, msg string) (string, bool) {
	fetch := code == "internal" && strings.HasPrefix(msg, oldBaseFetch)
	// The published file is wrong or missing: no host can mend that.
	ours := code == "internal" && strings.HasPrefix(msg, oldBaseChecksum) || fetch && strings.Contains(msg, "the server answered")
	if code != codeBaseDownload && code != codeBaseNoRoom && !fetch && !ours {
		return "", false
	}
	host := ""
	if op.HostID != nil {
		_ = e.pool.QueryRow(ctx, "select name from hosts where id = $1 and owner_account_id is not null", *op.HostID).Scan(&host) // no name: ours
	}
	switch {
	case host == "" || ours:
		return "Ubuntu did not reach the machine's host. Try again in a few minutes", true
	case code == codeBaseNoRoom:
		return host + " has no disk space left for Ubuntu, about 5 GB. Free some there, then try again", true
	}
	return "Ubuntu did not download to " + host + ". Check " + host + "'s internet connection, then try again", true
}

// basePrefix starts the log lines a waiting create or start writes; N% ends
// them, and 100% says that the wait is over.
const basePrefix = "downloading the base "

// BaseDownload is how much of the base image is on the host, in percent,
// while projectID's create or start waits for it; ok is false when none
// does. It is the newest line of the operation's log.
func BaseDownload(ctx context.Context, q store.Querier, projectID uuid.UUID) (percent int, ok bool, err error) {
	var line string
	rows, err := q.Query(ctx, `select l.line from ops o join lateral
		(select line from build_logs where op_id = o.id order by seq desc limit 1) l on true
		where o.project_id = $1 and o.state = 'running' order by o.created_at desc limit 1`, projectID)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&line); err != nil {
			return 0, false, err
		}
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	percent, ok = BasePercent(line)
	return percent, ok, nil
}

// BasePercent reads one log line of a create or start that waits for the
// base; ok is false for any other line and once the wait is over.
func BasePercent(line string) (percent int, ok bool) {
	n, found := strings.CutPrefix(line, basePrefix)
	if !found {
		return 0, false
	}
	percent, err := strconv.Atoi(strings.TrimSuffix(n, "%"))
	return percent, err == nil && percent >= 0 && percent < 100
}
