package sample

import "github.com/heracraft/repose/internal/abuse"

// Watched reports whether comm is a miner on the shipped list
// (internal/abuse.Default, DECISIONS I-239), in any case and with any
// suffix (lolMiner, xmrig-notls), so a throttled miner below the top slice
// still reaches the api. The operator's own names (ABUSE_LIST, I-1826)
// never reach a guest, whose root could read them; guestd sends enough of
// the list below the top for the api to match them there.
//
// A name on this list is not an accusation. It is a name worth seeing.
func Watched(comm string) bool { return abuse.Default.Watched(comm) }

// WatchList returns the shipped entries, for the SECURITY.md cross-check
// test.
func WatchList() []string { return abuse.Default.Entries() }
