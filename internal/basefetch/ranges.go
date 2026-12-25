package basefetch

import (
	"context"
	"errors"
	"io"
)

// Stream writes the file lay describes to out from byte at on, in order and
// in pieces over a few connections, and returns how far it came. Nothing is
// checked; that is out's to do.
func (f *Fetcher) Stream(ctx context.Context, lay Layout, at int64, out io.Writer) (int64, error) {
	if lay.Size < 0 {
		return at, errNoRange
	}
	return f.pieces(ctx, lay, at, out)
}

// Range fills b with the file's bytes from off on.
func (f *Fetcher) Range(ctx context.Context, lay Layout, b []byte, off int64) error {
	if lay.Size < 0 {
		return errNoRange
	}
	if off < 0 || off+int64(len(b)) > lay.Size {
		return errors.New("range past the end of the file")
	}
	for _, a := range lay.assets {
		if off >= a.size {
			off -= a.size
			continue
		}
		n := min(int64(len(b)), a.size-off)
		if err := f.piece(ctx, &piece{a: a, off: off, buf: b[:n]}); err != nil {
			return err
		}
		if b = b[n:]; len(b) == 0 {
			return nil
		}
		off = 0
	}
	return nil
}
