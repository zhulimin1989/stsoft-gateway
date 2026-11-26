package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/tokenplatform/gateway/internal/conformance"
)

func main() {
	dir := flag.String("dir", "internal/conformance/testdata", "fixture directory")
	release := flag.Bool("release", false, "require the built-in release provider/scenario matrix")
	providers := flag.String("providers", "", "comma-separated required providers")
	scenarios := flag.String("scenarios", "", "comma-separated required scenarios")
	jsonOut := flag.Bool("json", false, "print JSON report")
	flag.Parse()

	opts := conformance.ValidationOptions{RequireFixtures: true}
	if *release {
		opts = conformance.DefaultReleaseValidationOptions()
	}
	if *providers != "" {
		opts.RequiredProviders = splitCSV(*providers)
	}
	if *scenarios != "" {
		opts.RequiredScenarios = splitCSV(*scenarios)
	}

	result := conformance.ValidateFixtureDir(*dir, opts)
	if *jsonOut {
		data, err := conformance.FormatValidationJSON(result)
		if err != nil {
			fmt.Fprintf(os.Stderr, "format JSON report: %v\n", err)
			os.Exit(2)
		}
		fmt.Println(string(data))
	} else {
		fmt.Print(conformance.FormatValidationText(result))
	}
	if len(result.Failures) > 0 {
		os.Exit(1)
	}
}

func splitCSV(in string) []string {
	parts := strings.Split(in, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
