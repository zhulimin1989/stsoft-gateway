package upstream

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptrace"
	"testing"
	"time"
)

// fakeTLSConn fakes the surface withStreamConnCapture inspects: a net.Conn
// that also reports a negotiated ALPN protocol the way *tls.Conn does.
type fakeTLSConn struct {
	net.Conn
	proto string
}

func (f fakeTLSConn) ConnectionState() tls.ConnectionState {
	return tls.ConnectionState{NegotiatedProtocol: f.proto}
}

func (f fakeTLSConn) SetReadDeadline(time.Time) error { return nil }

func triggerGotConn(t *testing.T, req *http.Request, conn net.Conn) {
	t.Helper()
	trace := httptrace.ContextClientTrace(req.Context())
	if trace == nil || trace.GotConn == nil {
		t.Fatal("withStreamConnCapture must install a GotConn trace hook")
	}
	trace.GotConn(httptrace.GotConnInfo{Conn: conn})
}

// H1: HTTP/2 multiplexes many concurrent streams over one shared conn whose
// readLoop blocks on a single Read. arming a read deadline on that conn would
// wake the readLoop with a timeout and kill EVERY stream on the connection —
// sibling requests that never touched the drain path. The holder must refuse
// to capture h2 conns so idle/hard fuses fall back to ctx-cancel unblocking.
func TestWithStreamConnCapture_H2ConnNotHeld(t *testing.T) {
	h := &streamConnHolder{}
	req, err := http.NewRequest(http.MethodPost, "https://upstream.test/v1/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req = withStreamConnCapture(req, h)
	triggerGotConn(t, req, fakeTLSConn{proto: "h2"})

	if h.setReadDeadline(time.Now().Add(time.Second)) {
		t.Fatal("h2 conn must NOT be held: a read deadline on the shared conn would kill sibling streams")
	}
}

// Negative control: HTTP/1.1 conns are per-request; arming a read deadline on
// them is the intended unblock mechanism and must keep working.
func TestWithStreamConnCapture_H1ConnHeld(t *testing.T) {
	h := &streamConnHolder{}
	req, err := http.NewRequest(http.MethodPost, "https://upstream.test/v1/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req = withStreamConnCapture(req, h)
	triggerGotConn(t, req, fakeTLSConn{proto: "http/1.1"})

	if !h.setReadDeadline(time.Now().Add(time.Second)) {
		t.Fatal("h1 conn should be held so idle fuses can deadline the body read")
	}
}

// Plain (non-TLS) conns are h1 by definition; they must also stay held.
func TestWithStreamConnCapture_PlainConnHeld(t *testing.T) {
	h := &streamConnHolder{}
	req, err := http.NewRequest(http.MethodPost, "https://upstream.test/v1/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req = withStreamConnCapture(req, h)
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	triggerGotConn(t, req, c1)

	if !h.setReadDeadline(time.Now().Add(time.Second)) {
		t.Fatal("plain conn should be held so idle fuses can deadline the body read")
	}
}
