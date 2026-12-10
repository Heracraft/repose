package hostrollout

import (
	"os"
	"strings"
	"testing"
)

// The Mac's compiled-in channel key and the Linux hosts' channel.pub are
// one key: both empty (no channel yet), or the same PEM block.
func TestChannelKeyMatchesTheLinuxFile(t *testing.T) {
	b, err := os.ReadFile("../../images/hostd-bundle/host/etc/repose/channel.pub")
	if err != nil {
		t.Fatal(err)
	}
	file := string(b)
	pem := ""
	if i := strings.Index(file, "-----BEGIN PUBLIC KEY-----"); i >= 0 {
		pem = strings.TrimSpace(file[i:])
	}
	if strings.TrimSpace(ChannelPubKeyPEM) != pem {
		t.Fatalf("hostrollout.ChannelPubKeyPEM and channel.pub differ:\n%q\n%q", ChannelPubKeyPEM, pem)
	}
	if pem != "" {
		if _, err := ParsePublicKey(pem); err != nil {
			t.Fatalf("channel.pub: %v", err)
		}
	}
}
