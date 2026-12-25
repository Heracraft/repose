package hostinfo

import "testing"

// macOS 27.3.1's vm_stat on the owner's Mac mini, 2026-12-25: 11.6 GB is
// inactive or active, most of it machines' memory, and none of that is
// free.
const vmStatOut = `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                                   311883.
Pages active:                                 314495.
Pages inactive:                               284965.
Pages speculative:                             33210.
Pages wired down:                              61799.
Pages purgeable:                                3536.
"Translation faults":                      292012682.
File-backed pages:                            156306.
Anonymous pages:                              476364.
Pages stored in compressor:                    25973.
Swapins:                                     1292882.
Swapouts:                                    1626845.
`

func TestVMStatCountsNoMachinesMemoryAsFree(t *testing.T) {
	v, err := parseVMStat([]byte(vmStatOut))
	if err != nil {
		t.Fatal(err)
	}
	if want := uint64(311883+156306+3536) * 16384; v.free+v.fileBacked+v.purgeable != want {
		t.Fatalf("available %d, want %d", v.free+v.fileBacked+v.purgeable, want)
	}
	if want := uint64(476364+25973) * 16384; v.anonymous+v.packed != want {
		t.Fatalf("held by programs %d, want %d", v.anonymous+v.packed, want)
	}
	if v.swapOuts != 1626845*16384 {
		t.Fatalf("swapped out %d", v.swapOuts)
	}
	if _, err := parseVMStat([]byte("Pages free: 1.\n")); err == nil {
		t.Fatal("no page size read as an answer")
	}
}
