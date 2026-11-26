package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/tokenplatform/gateway/scripts/perf/pkg/loadgen"
)

type profile struct {
	minSuccess float64
	max5xxRate float64
	maxP99Ms   float64
}

func main() {
	report := flag.String("report", "", "Path to summary.json")
	name := flag.String("profile", "baseline", "Profile: baseline|mixed|degrade|fallback")
	flag.Parse()

	if *report == "" {
		fmt.Fprintln(os.Stderr, "-report is required")
		os.Exit(1)
	}

	summary, err := loadgen.ReadSummary(*report)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read summary failed: %v\n", err)
		os.Exit(1)
	}

	p, ok := profiles()[*name]
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown profile %q\n", *name)
		os.Exit(1)
	}

	failures := evaluate(summary, p, *name)
	if len(failures) > 0 {
		for _, failure := range failures {
			fmt.Fprintf(os.Stderr, "threshold failed: %s\n", failure)
		}
		os.Exit(1)
	}

	fmt.Printf("thresholds passed: profile=%s report=%s\n", *name, *report)
}

func profiles() map[string]profile {
	return map[string]profile{
		"baseline": {minSuccess: 0.995, max5xxRate: 0.001, maxP99Ms: 3000},
		"mixed":    {minSuccess: 0.990, max5xxRate: 0.005, maxP99Ms: 4000},
		"degrade":  {minSuccess: 0.950, max5xxRate: 0.050, maxP99Ms: 6000},
		"fallback": {minSuccess: 0.970, max5xxRate: 0.020, maxP99Ms: 5000},
	}
}

func evaluate(summary *loadgen.Summary, p profile, name string) []string {
	var failures []string
	overall := summary.Overall
	if overall.Requests == 0 {
		return []string{"no requests recorded"}
	}
	if overall.SuccessRate < p.minSuccess {
		failures = append(failures, fmt.Sprintf("success_rate %.4f < %.4f", overall.SuccessRate, p.minSuccess))
	}
	status5xxRate := 0.0
	if overall.Requests > 0 {
		status5xxRate = float64(overall.Status5xx) / float64(overall.Requests)
	}
	if status5xxRate > p.max5xxRate {
		failures = append(failures, fmt.Sprintf("status_5xx_rate %.4f > %.4f", status5xxRate, p.max5xxRate))
	}
	if overall.LatencyMs.P99 > p.maxP99Ms {
		failures = append(failures, fmt.Sprintf("latency_p99 %.0fms > %.0fms", overall.LatencyMs.P99, p.maxP99Ms))
	}
	if name == "mixed" {
		for workload, metrics := range summary.Workloads {
			if metrics.Requests == 0 {
				failures = append(failures, fmt.Sprintf("workload %s has no requests", workload))
				continue
			}
			if metrics.SuccessRate < 0.98 {
				failures = append(failures, fmt.Sprintf("workload %s success_rate %.4f < 0.9800", workload, metrics.SuccessRate))
			}
		}
	}
	return failures
}
