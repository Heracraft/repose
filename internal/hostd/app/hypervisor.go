package app

import (
	"context"

	"github.com/heracraft/repose/internal/hostd/shell"
)

// hypervisorVersion asks the installed hypervisor its version each time:
// it may be replaced while hostd runs.
func hypervisorVersion(r shell.Runner) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		res, err := r.Run(ctx, "cloud-hypervisor", "--version")
		return string(res.Stdout), err
	}
}
