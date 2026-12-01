package sample

import (
	"fmt"

	"github.com/heracraft/repose/internal/abuse"
)

// sentBefore is every name guestd kept below the top slice before
// DECISIONS I-1826 moved the operator's names out of the source: the
// miners the api stopped for and the watch list of that release. All of
// it is in the repository's public history, so keeping it here tells an
// abuser nothing new, and a guest with more process names than a sample
// carries (a busy box has well over 128) still reports them. guestd only
// keeps them in the sample; whether one stops a guest is the api's list.
const sentBefore = `sgminer*
gminer*
teamredminer*
nanominer*
srbminer*
bzminer*
onezerominer*
wildrig*
kawpowminer*
nheqminer*
hellminer*
cryptodredge*
z-enemy*
claymore*
ethdcrminer*
nsfminer*
verthashminer*
danila-miner*
kdevtmpfsi
kinsing
sysrv
xmr
xmrminer
rigel
miniz
watch:tsm
watch:masscan
watch:zmap
watch:hashcat
watch:john`

// guestList is the shipped list and sentBefore: what guestd keeps below
// the top slice.
var guestList = func() *abuse.List {
	l, bad := abuse.Parse(sentBefore)
	if len(bad) > 0 {
		panic(fmt.Sprintf("sample: sentBefore has bad lines %v", bad))
	}
	return abuse.Default.With(l)
}()

// Watched reports whether guestd keeps comm in a sample below the top
// slice: a miner on the shipped list (internal/abuse.Default, DECISIONS
// I-239) or a name in sentBefore, in any case and with any suffix
// (lolMiner, xmrig-notls), so a throttled miner still reaches the api.
// The operator's own names (ABUSE_LIST, I-1826) never reach a guest,
// whose root could read them; guestd sends enough of the list below the
// top for the api to match them there.
//
// A name on this list is not an accusation. It is a name worth seeing.
func Watched(comm string) bool { return guestList.Watched(comm) }

// WatchList returns the shipped entries, for the SECURITY.md cross-check
// test.
func WatchList() []string { return abuse.Default.Entries() }
