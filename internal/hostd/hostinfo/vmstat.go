package hostinfo

import (
	"errors"
	"strconv"
	"strings"
)

// vmStat is the part of macOS's vm_stat hostd reads, in bytes.
type vmStat struct {
	page, free, fileBacked, purgeable, swapOuts uint64
	// anonymous is programs' own memory, and packed what the compressor
	// and swap hold of it, at its full size.
	anonymous, packed uint64
}

func parseVMStat(out []byte) (vmStat, error) {
	var v vmStat
	for l := range strings.Lines(string(out)) {
		if _, rest, ok := strings.Cut(l, "page size of "); ok {
			size, _, _ := strings.Cut(rest, " ")
			v.page, _ = strconv.ParseUint(size, 10, 64)
			continue
		}
		k, n, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		pages, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(n), "."), 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(k) {
		case "Pages free":
			v.free = pages * v.page
		case "File-backed pages":
			v.fileBacked = pages * v.page
		case "Pages purgeable":
			v.purgeable = pages * v.page
		case "Anonymous pages":
			v.anonymous = pages * v.page
		case "Pages stored in compressor":
			v.packed = pages * v.page
		case "Swapouts":
			v.swapOuts = pages * v.page
		}
	}
	if v.page == 0 {
		return v, errors.New("hostinfo: vm_stat printed no page size")
	}
	return v, nil
}
