package upstream

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// PrewarmTarget identifies one provider×host endpoint to warm up. A Prewarmer
// will dedup these by transportBucketKey before issuing requests so multiple
// keys / models pointing at the same provider host don't trigger redundant
// dials.
type PrewarmTarget struct {
	ProviderID string
	BaseURL    string
}

// PrewarmResult summarizes a Warm call. Errors are keyed by transportBucketKey
// so an operator can see exactly which (provider, host) pair failed.
type PrewarmResult struct {
	Total   int
	OK      int
	Failed  int
	Errors  map[string]error
	Elapsed time.Duration
}

// Prewarmer dials each target's host through the Transport's bucketed client
// to establish a TCP+TLS+HTTP/2 idle connection, so the first real request
// doesn't pay the handshake cost. Used at startup and after provider
// configuration changes.
//
// Why HEAD: it sets up the connection without requiring a valid endpoint
// path; any 2xx/3xx/4xx response means the dial succeeded. 5xx is still
// success too — the goal is connection setup, not endpoint health.
// Connection-level errors (DNS / TCP / TLS / context deadline) are the
// only true failures.
type Prewarmer struct {
	transport *HTTPTransport
	timeout   time.Duration
}

// NewPrewarmer builds a Prewarmer bound to a Transport. perTargetTimeout
// caps a single bucket's dial — total Warm time is at most
// perTargetTimeout × number-of-unique-buckets.
func NewPrewarmer(t *HTTPTransport, perTargetTimeout time.Duration) *Prewarmer {
	if perTargetTimeout <= 0 {
		perTargetTimeout = 2 * time.Second
	}
	return &Prewarmer{transport: t, timeout: perTargetTimeout}
}

// Warm dials each unique (providerID, host) bucket once, in parallel.
// Connection failures don't abort the rest of the warm-up. Empty BaseURL
// entries are skipped so callers can pass loaded config verbatim.
func (p *Prewarmer) Warm(ctx context.Context, targets []PrewarmTarget) PrewarmResult {
	start := time.Now()
	res := PrewarmResult{Errors: make(map[string]error)}
	if p == nil || p.transport == nil || len(targets) == 0 {
		res.Elapsed = time.Since(start)
		return res
	}

	dedup := make(map[string]PrewarmTarget, len(targets))
	for _, tgt := range targets {
		if strings.TrimSpace(tgt.BaseURL) == "" {
			continue
		}
		key := transportBucketKey(tgt.ProviderID, tgt.BaseURL)
		if _, exists := dedup[key]; !exists {
			dedup[key] = tgt
		}
	}
	if len(dedup) == 0 {
		res.Elapsed = time.Since(start)
		return res
	}

	type outcome struct {
		key string
		err error
	}
	out := make(chan outcome, len(dedup))
	var wg sync.WaitGroup
	for key, tgt := range dedup {
		wg.Add(1)
		go func(key string, tgt PrewarmTarget) {
			defer wg.Done()
			err := p.warmOne(ctx, tgt)
			out <- outcome{key: key, err: err}
		}(key, tgt)
	}
	wg.Wait()
	close(out)

	for o := range out {
		res.Total++
		if o.err != nil {
			res.Failed++
			res.Errors[o.key] = o.err
			continue
		}
		res.OK++
	}
	res.Elapsed = time.Since(start)
	return res
}

func (p *Prewarmer) warmOne(ctx context.Context, tgt PrewarmTarget) error {
	plan := model.AttemptPlan{ProviderID: tgt.ProviderID, BaseURL: tgt.BaseURL}
	clients := p.transport.clientSetForPlan(plan)
	if clients == nil || clients.doClient == nil {
		return fmt.Errorf("prewarm: no transport client for %s", tgt.BaseURL)
	}

	dialCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(dialCtx, http.MethodHead, strings.TrimRight(tgt.BaseURL, "/")+"/", nil)
	if err != nil {
		return fmt.Errorf("prewarm: build request: %w", err)
	}
	req.Header.Set("User-Agent", "tokenplatform-gateway/prewarm")

	resp, err := clients.doClient.Do(req)
	if err != nil {
		return err
	}
	// Drain + close so the connection returns to the idle pool. Body for a
	// HEAD response is empty per RFC 7231 §4.3.2, but some upstreams send a
	// non-empty body anyway (against spec) — drain to be safe.
	_ = resp.Body.Close()
	return nil
}
