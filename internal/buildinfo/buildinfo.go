package buildinfo

import (
	"fmt"
	"regexp"
	"strings"
)

// CommitSHA is replaced by -ldflags at image build time. Keep a recognizable
// non-authoritative value for local go test/go run. Every non-local deployment
// rejects it instead of emitting fabricated evidence.
var CommitSHA = "development"

var fullGitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func ProducerBuildSHA() string {
	if !fullGitSHA.MatchString(CommitSHA) {
		return ""
	}
	return CommitSHA
}

func ValidateForEnvironment(environment, sha string, allowUnverified bool) error {
	environment = strings.ToLower(strings.TrimSpace(environment))
	if fullGitSHA.MatchString(sha) {
		return nil
	}

	// An unversioned binary requires two explicit local/test signals. Real
	// deployment labels include region/scope suffixes (for example test-aws-cn,
	// uat-aws-hongkong and prod-aws-us-east-1), so exact matching prevents a
	// deployed test-* tier from inheriting the local test bypass. Unknown and
	// empty environments deliberately fail closed.
	if allowUnverified {
		switch environment {
		case "dev", "development", "local", "ci", "test":
			return nil
		}
	}
	return fmt.Errorf(
		"gateway environment %q requires a canonical 40-character lowercase git SHA injected via ldflags",
		environment,
	)
}
