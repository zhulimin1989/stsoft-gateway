// sniff-proxy: a transparent reverse proxy that tees inbound request and
// outbound response (including streaming SSE frames) for each HTTP exchange
// into a per-request log file. Intended for debugging client/gateway wire-
// shape issues (e.g. claude CLI crash via gateway).
//
// Config (env vars):
//
//	SNIFF_LISTEN     listen addr, default :8089
//	SNIFF_TARGET     upstream base URL, default http://127.0.0.1:8080
//	SNIFF_LOG_DIR    output directory, default ./sniff-logs
//	SNIFF_NO_REDACT  set to 1 to keep Authorization/api-key headers as-is
//
// Per-request file: {ts}_{requestid}.log with INBOUND and OUTBOUND blocks.
// SSE responses are written byte-for-byte as they stream (per-chunk fsync
// is NOT done — rely on OS buffer for tail -f).
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func isSensitive(h string) bool {
	switch strings.ToLower(h) {
	case "authorization", "proxy-authorization", "x-api-key", "x-goog-api-key", "cookie", "set-cookie":
		return true
	}
	return false
}

type teeBody struct {
	src io.ReadCloser
	w   io.Writer
	cls io.Closer
}

func (t *teeBody) Read(p []byte) (int, error) {
	n, err := t.src.Read(p)
	if n > 0 && t.w != nil {
		_, _ = t.w.Write(p[:n])
	}
	return n, err
}

func (t *teeBody) Close() error {
	if t.cls != nil {
		_ = t.cls.Close()
	}
	return t.src.Close()
}

type teeTransport struct {
	base      http.RoundTripper
	logDir    string
	keepAuth  bool
}

func (t *teeTransport) writeHeader(buf *bytes.Buffer, h http.Header) {
	for k, vs := range h {
		for _, v := range vs {
			if !t.keepAuth && isSensitive(k) {
				fmt.Fprintf(buf, "%s: [REDACTED len=%d]\n", k, len(v))
			} else {
				fmt.Fprintf(buf, "%s: %s\n", k, v)
			}
		}
	}
}

func (t *teeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	id := newID()
	ts := time.Now().Format("20060102T150405.000")
	path := filepath.Join(t.logDir, fmt.Sprintf("%s_%s.log", ts, id))

	var hdr bytes.Buffer
	fmt.Fprintf(&hdr, "===== sniff %s_%s =====\n", ts, id)
	fmt.Fprintf(&hdr, "----- INBOUND %s -----\n", time.Now().Format(time.RFC3339Nano))
	fmt.Fprintf(&hdr, "%s %s %s\n", req.Method, req.URL.String(), req.Proto)
	t.writeHeader(&hdr, req.Header)
	hdr.WriteString("\n")

	var reqBody []byte
	if req.Body != nil {
		reqBody, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(reqBody))
		req.ContentLength = int64(len(reqBody))
	}

	f, ferr := os.Create(path)
	if ferr == nil {
		_, _ = f.Write(hdr.Bytes())
		_, _ = f.Write(reqBody)
		fmt.Fprintf(f, "\n\n----- OUTBOUND %s -----\n", time.Now().Format(time.RFC3339Nano))
	} else {
		log.Printf("sniff: cannot create log file %s: %v", path, ferr)
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil {
		if f != nil {
			fmt.Fprintf(f, "TRANSPORT_ERROR: %v\n", err)
			_ = f.Close()
		}
		return resp, err
	}

	if f != nil {
		fmt.Fprintf(f, "HTTP/%d.%d %s\n", resp.ProtoMajor, resp.ProtoMinor, resp.Status)
		var h2 bytes.Buffer
		t.writeHeader(&h2, resp.Header)
		_, _ = f.Write(h2.Bytes())
		fmt.Fprintln(f)
		resp.Body = &teeBody{src: resp.Body, w: f, cls: f}
	}
	return resp, nil
}

func main() {
	listen := envOr("SNIFF_LISTEN", ":8089")
	target := envOr("SNIFF_TARGET", "http://127.0.0.1:8088")
	logDir := envOr("SNIFF_LOG_DIR", "./sniff-logs")
	keepAuth := os.Getenv("SNIFF_NO_REDACT") == "1"

	if err := os.MkdirAll(logDir, 0o755); err != nil {
		log.Fatalf("sniff: mkdir %s: %v", logDir, err)
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		log.Fatalf("sniff: bad SNIFF_TARGET %q: %v", target, err)
	}

	rp := httputil.NewSingleHostReverseProxy(u)
	origDirector := rp.Director
	rp.Director = func(req *http.Request) {
		origDirector(req)
		// NewSingleHostReverseProxy leaves req.Host = original (e.g.
		// 127.0.0.1:8089) — for an ALB / Anthropic-style upstream that
		// vhosts by Host header, this triggers a RST. Override.
		req.Host = req.URL.Host
	}
	rp.Transport = &teeTransport{
		base:     http.DefaultTransport,
		logDir:   logDir,
		keepAuth: keepAuth,
	}
	rp.FlushInterval = -1 // immediate flush per write — required for SSE

	log.Printf("sniff-proxy: listen=%s target=%s logdir=%s redact=%v",
		listen, target, logDir, !keepAuth)
	srv := &http.Server{
		Addr:              listen,
		Handler:           rp,
		ReadHeaderTimeout: 10 * time.Second,
		// No ReadTimeout / WriteTimeout — SSE may be long-lived.
		IdleTimeout: 5 * time.Minute,
	}
	log.Fatal(srv.ListenAndServe())
}
