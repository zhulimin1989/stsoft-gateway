package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/tokenplatform/gateway/scripts/perf/pkg/loadgen"
)

func main() {
	cfg := loadgen.DefaultConfig()
	loadgen.BindFlags(flag.CommandLine, &cfg)
	flag.Parse()
	cfg.Finalize(time.Now())

	summary, err := loadgen.Execute(context.Background(), cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "run scenario failed: %v\n", err)
		os.Exit(1)
	}
	if err := loadgen.WriteSummary(cfg.ReportDir, summary); err != nil {
		fmt.Fprintf(os.Stderr, "write summary failed: %v\n", err)
		os.Exit(1)
	}
	if err := loadgen.WriteRunNotes(cfg.ReportDir, cfg, summary); err != nil {
		fmt.Fprintf(os.Stderr, "write notes failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("scenario=%s requests=%d success_rate=%.4f p99_ms=%.0f summary=%s\n",
		summary.Scenario,
		summary.Overall.Requests,
		summary.Overall.SuccessRate,
		summary.Overall.LatencyMs.P99,
		filepath.Join(cfg.ReportDir, "summary.json"),
	)
}
