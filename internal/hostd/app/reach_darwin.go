package app

import (
	"os"

	"github.com/heracraft/repose/internal/machost"
)

// canPass delegates to machost.CanPass.
func canPass(st os.FileInfo, uid, gid int) bool {
	return machost.CanPass(st, uid, gid)
}
