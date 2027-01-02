//go:build !linux && !darwin

package basedisk

import (
	"context"
	"errors"
	"log/slog"
	"os"
)

type disks struct{}

func newDisks(string, *slog.Logger) *disks { return &disks{} }

func (*disks) count() int                           { return 0 }
func (*disks) takeOver(*image)                      {}
func (*disks) reap(context.Context)                 {}
func (*disks) drop(string)                          {}
func (*disks) leave()                               {}
func (*disks) dropAll()                             {}
func (*disks) finish(context.Context, string) error { return nil }

func (*disks) attach(context.Context, *image, attachRequest) (Disk, error) {
	return Disk{}, errors.ErrUnsupported
}

func reserve(f *os.File, size int64) error { return f.Truncate(size) }

func dataFrom(_ *os.File, off int64) (int64, bool) { return off, true }

func readDisks(string) []struct{} { return nil }

func detachDead(string, string) {}

// Supported is whether this host can start a machine on part of an image.
func Supported() bool { return false }
