package app

import "github.com/heracraft/repose/internal/hostd/snapshot"

func init() {
	// Wire Wave 0's --blob-api hook to PresignedBlob backed by hostd's rotated
	// mTLS gRPC dialer (DECISIONS I-2592, I-2597).
	newAPIBlob = func(d *Daemon) (snapshot.Blob, error) {
		return snapshot.NewPresignedBlob(d.DialHostService), nil
	}
}
