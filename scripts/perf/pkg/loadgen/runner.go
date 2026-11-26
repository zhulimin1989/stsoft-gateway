package loadgen

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"
)

func Execute(ctx context.Context, cfg Config) (*Summary, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	plan, err := BuildScenario(cfg)
	if err != nil {
		return nil, err
	}

	startedAt := time.Now()
	client := &http.Client{Timeout: cfg.Timeout}

	overall := newMetricStore()
	perWorkload := make(map[string]*metricStore, len(plan.Workloads))
	for _, workload := range plan.Workloads {
		perWorkload[workload.Name] = newMetricStore()
	}

	runCtx, cancel := context.WithTimeout(ctx, plan.Duration+cfg.Timeout)
	defer cancel()

	var schedulerWG sync.WaitGroup
	var requestWG sync.WaitGroup
	sem := make(chan struct{}, cfg.Workers)

	for _, action := range plan.Background {
		action := action
		if action.Every <= 0 || action.Run == nil {
			continue
		}
		schedulerWG.Add(1)
		go func() {
			defer schedulerWG.Done()
			ticker := time.NewTicker(action.Every)
			defer ticker.Stop()
			for {
				select {
				case <-runCtx.Done():
					return
				case <-ticker.C:
					callCtx, cancel := context.WithTimeout(runCtx, cfg.Timeout)
					_ = action.Run(callCtx)
					cancel()
				}
			}
		}()
	}

	for _, workload := range plan.Workloads {
		workload := workload
		if workload.Rate <= 0 {
			continue
		}
		schedulerWG.Add(1)
		go func() {
			defer schedulerWG.Done()
			interval := time.Second / time.Duration(workload.Rate)
			if interval <= 0 {
				interval = time.Millisecond
			}
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			stop := time.NewTimer(plan.Duration)
			defer stop.Stop()

			var seq int64
			for {
				select {
				case <-runCtx.Done():
					return
				case <-stop.C:
					return
				case <-ticker.C:
					seq++
					sem <- struct{}{}
					requestWG.Add(1)
					go func(n int64) {
						defer requestWG.Done()
						defer func() { <-sem }()
						status, latency, ttfb, reqErr := doRequest(runCtx, client, workload, n, cfg.Timeout)
						overall.record(status, latency, ttfb, reqErr)
						perWorkload[workload.Name].record(status, latency, ttfb, reqErr)
					}(seq)
				}
			}
		}()
	}

	schedulerWG.Wait()
	requestWG.Wait()

	endedAt := time.Now()
	total := endedAt.Sub(startedAt)
	workloads := make(map[string]MetricSummary, len(perWorkload))
	for name, store := range perWorkload {
		workloads[name] = store.snapshot(total)
	}

	return &Summary{
		Scenario:   plan.Name,
		StartedAt:  startedAt,
		EndedAt:    endedAt,
		DurationMs: total.Milliseconds(),
		Config:     cfg.Redacted(),
		Overall:    overall.snapshot(total),
		Workloads:  workloads,
	}, nil
}

func doRequest(ctx context.Context, client *http.Client, workload Workload, seq int64, timeout time.Duration) (int, time.Duration, time.Duration, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	reqRng := rand.New(rand.NewSource(time.Now().UnixNano() + seq*104729))
	req, err := workload.BuildRequest(reqCtx, reqRng, seq)
	if err != nil {
		return 0, 0, 0, err
	}

	startedAt := time.Now()
	var firstByteNanos int64
	trace := &httptrace.ClientTrace{
		GotFirstResponseByte: func() {
			atomic.CompareAndSwapInt64(&firstByteNanos, 0, time.Since(startedAt).Nanoseconds())
		},
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))

	resp, err := client.Do(req)
	if err != nil {
		return 0, time.Since(startedAt), 0, err
	}
	defer resp.Body.Close()

	if _, copyErr := io.Copy(io.Discard, resp.Body); copyErr != nil {
		err = copyErr
	}

	latency := time.Since(startedAt)
	ttfb := time.Duration(atomic.LoadInt64(&firstByteNanos))
	if ttfb == 0 {
		ttfb = latency
	}
	if err != nil {
		err = fmt.Errorf("status=%d drain body: %w", resp.StatusCode, err)
	}
	return resp.StatusCode, latency, ttfb, err
}
