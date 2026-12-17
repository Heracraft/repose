package admin

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/heracraft/repose/internal/keys"
)

func init() {
	secretsCmdHandler = (*Env).secretsCmdWS
}

func (e *Env) secretsCmdWS(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "rewrap" {
		return ErrUsage
	}
	fs, err := flagsFor("secrets rewrap", args[1:], func(fs *flag.FlagSet) {
		fs.Bool("verify", false, "assert 0 non-primary rows remain across all 6 DEK tables after rewrap")
	})
	if err != nil {
		return err
	}
	verify := fs.Lookup("verify").Value.String() == "true"

	sec, err := e.secretsStore(ctx)
	if err != nil {
		return err
	}
	n, err := sec.Rewrap(ctx)
	if err != nil {
		return err
	}
	if _, err := e.audited(ctx, "secrets_rewrap", "", map[string]any{"rows": n, "verify": verify}); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(e.Stdout, "rewrapped %d row(s) under the current key version; ciphertext untouched\n", n)
	if !verify {
		return nil
	}
	current, counts, err := sec.RewrapStatus(ctx)
	if err != nil {
		return err
	}
	rows := [][]string{{"TABLE", "REMAINING"}}
	var total int64
	for _, c := range counts {
		total += c.Remaining
		rows = append(rows, []string{c.Table, strconv.FormatInt(c.Remaining, 10)})
	}
	e.table(rows)
	if total > 0 {
		return fmt.Errorf("secrets rewrap verify: %d row(s) remain outside %s", total, current)
	}
	_, _ = fmt.Fprintf(e.Stdout, "verified 0 remaining non-primary rows across %d tables (current: %s)\n", len(counts), current)
	return nil
}

func (e *Env) keysCmd(_ context.Context, args []string) error {
	if len(args) == 0 || args[0] != "init" {
		return ErrUsage
	}
	fs, err := flagsFor("keys init", args[1:], func(fs *flag.FlagSet) {
		fs.String("dir", "", "base key directory (defaults to KEY_FILE_DIR)")
	})
	if err != nil {
		return err
	}
	dir := strings.TrimSpace(fs.Lookup("dir").Value.String())
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv("KEY_FILE_DIR"))
	}
	if dir == "" {
		return fmt.Errorf("%w: keys init needs --dir or KEY_FILE_DIR", ErrUsage)
	}
	results, err := keys.InitDir(dir)
	if err != nil {
		return err
	}
	rows := [][]string{{"PURPOSE", "STATUS", "VERSION", "FILE"}}
	for _, r := range results {
		status := "existing"
		if r.Created {
			status = "created"
		}
		rows = append(rows, []string{r.Purpose, status, r.Version, r.File})
	}
	e.table(rows)
	return nil
}
