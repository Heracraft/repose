package connectors

import (
	"os"
	"testing"

	"github.com/heracraft/repose/internal/testagents"
)

func TestMain(m *testing.M) { os.Exit(testagents.Run(m)) }
