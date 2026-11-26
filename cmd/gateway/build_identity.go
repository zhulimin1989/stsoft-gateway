package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tokenplatform/gateway/internal/buildinfo"
	"github.com/tokenplatform/gateway/internal/infra"
)

func validateProducerBuild(cfg *infra.Config) error {
	allowUnverified := strings.EqualFold(
		strings.TrimSpace(os.Getenv("GATEWAY_ALLOW_UNVERIFIED_BUILD")),
		"true",
	)
	return buildinfo.ValidateForEnvironment(
		resolveEnv(cfg),
		buildinfo.CommitSHA,
		allowUnverified,
	)
}

// writeProducerBuildSHA handles the artifact-inspection command without
// loading config or connecting to infrastructure. Release automation uses it
// to prove that the built binary contains the same immutable commit identity
// that was supplied to the Docker build.
func writeProducerBuildSHA(args []string, output io.Writer) (bool, error) {
	if len(args) != 1 || args[0] != "--build-sha" {
		return false, nil
	}
	sha := buildinfo.ProducerBuildSHA()
	if sha == "" {
		return true, fmt.Errorf("binary does not contain a canonical producer build SHA")
	}
	_, err := fmt.Fprintln(output, sha)
	return true, err
}
