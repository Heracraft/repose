package gateway

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// lb-sec F11 (ENG-284): a route lookup that fails in transport is logged
// with its error, and the error used to repeat the URL, whose query is
// login=<slug>.<handle>. A handle is never logged
// (docs/ops/OBSERVABILITY.md).
func TestAnAPITransportErrorCarriesNoLogin(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // nothing listens: the dial is refused
	c, err := NewClient("http://"+addr, nil, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Route(context.Background(), "todo-app.secrethandle")
	if err == nil {
		t.Fatal("a refused dial returned a route")
	}
	if strings.Contains(err.Error(), "secrethandle") || strings.Contains(err.Error(), "login=") {
		t.Fatalf("the error names the login: %v", err)
	}
	if !strings.Contains(err.Error(), "/route") {
		t.Fatalf("the error lost its path: %v", err)
	}
}
