package testutil

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"
)

// IPv4Server is a test HTTP server bound explicitly to 127.0.0.1 (tcp4).
// httptest.NewServer may bind to ::1 on dual-stack hosts, causing connection
// failures in environments where IPv6 loopback is unavailable.
type IPv4Server struct {
	URL      string
	server   *http.Server
	listener net.Listener
}

// NewIPv4Server starts a tcp4-only test server. Calls t.Skip if loopback is unavailable.
func NewIPv4Server(t *testing.T, handler http.Handler) *IPv4Server {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("loopback listen unavailable in this environment: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() {
		_ = srv.Serve(listener)
	}()
	return &IPv4Server{
		URL:      "http://" + listener.Addr().String(),
		server:   srv,
		listener: listener,
	}
}

func (s *IPv4Server) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.server.Shutdown(ctx)
	_ = s.listener.Close()
}
