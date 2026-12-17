//go:build !desktopd

package cli

import (
	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/multiplexer"
	"github.com/heracraft/repose/internal/triggerrun"
)

const (
	connectorsGuestPort = connectors.GuestPort
	githubConnectURL    = connectors.SettingsURL + "/connect/github"
	triggerReceiverPort = triggerrun.ReceiverPort
)

var multiplexerNames = multiplexer.Names

func validGitHubRepo(s string) bool  { return connectors.ValidGitHubRepo(s) }
func validMultiplexer(s string) bool { return multiplexer.Valid(s) }
