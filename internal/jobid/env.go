package jobid

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// ParseSecretsSpec parses the GATEWAY_VIDEO_JOBID_SECRETS wire format
// (ADR-0017 §4 codec configuration):
//
//	kid1:<base64>,kid2:<base64>
//
// Values are standard base64; both padded and unpadded forms are accepted.
// Whitespace around kids, values, and separators is tolerated. Duplicate
// kids, empty kids, empty values, and undecodable values are errors —
// callers treat any error as "codec unconfigured" and fail closed.
func ParseSecretsSpec(spec string) (map[string][]byte, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, errors.New("jobid: empty secrets spec")
	}
	out := make(map[string][]byte)
	for _, entry := range strings.Split(spec, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue // tolerate trailing / doubled commas
		}
		kid, val, ok := strings.Cut(entry, ":")
		if !ok {
			return nil, fmt.Errorf("jobid: secrets spec entry %q missing ':'", entry)
		}
		kid = strings.TrimSpace(kid)
		val = strings.TrimSpace(val)
		if kid == "" {
			return nil, errors.New("jobid: secrets spec entry with empty kid")
		}
		if val == "" {
			return nil, fmt.Errorf("jobid: secrets spec kid %q has empty value", kid)
		}
		if _, dup := out[kid]; dup {
			return nil, fmt.Errorf("jobid: duplicate kid %q in secrets spec", kid)
		}
		secret, err := base64.StdEncoding.DecodeString(val)
		if err != nil {
			secret, err = base64.RawStdEncoding.DecodeString(val)
		}
		if err != nil {
			return nil, fmt.Errorf("jobid: kid %q value is not base64: %w", kid, err)
		}
		out[kid] = secret
	}
	if len(out) == 0 {
		return nil, errors.New("jobid: secrets spec has no entries")
	}
	return out, nil
}

// NewCodecFromSpec parses spec (see ParseSecretsSpec) and builds a Codec
// signing with activeKID. Kid validity (no '_', non-empty secret, active kid
// present) is enforced by NewCodec.
func NewCodecFromSpec(spec, activeKID string) (*Codec, error) {
	secrets, err := ParseSecretsSpec(spec)
	if err != nil {
		return nil, err
	}
	return NewCodec(secrets, activeKID)
}

// ActiveKID returns the kid Encode signs with.
func (c *Codec) ActiveKID() string {
	return c.activeKID
}

// SecretFor returns a copy of the secret registered under kid. The scope-hash
// computation (ScopeHash) reuses the job-id HMAC secrets keyed by the same
// kid, so verifiers need read access; a copy preserves codec immutability.
func (c *Codec) SecretFor(kid string) ([]byte, bool) {
	secret, ok := c.secrets[kid]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), secret...), true
}

// KIDFromID extracts the kid segment from a job id without verifying it.
// Used to pick the matching scope-hash secret before DecodeAndVerify has
// authenticated the payload — callers MUST still call DecodeAndVerify.
func KIDFromID(id string) (string, bool) {
	rest, ok := strings.CutPrefix(id, Prefix)
	if !ok {
		return "", false
	}
	kid, _, ok := strings.Cut(rest, "_")
	if !ok || kid == "" {
		return "", false
	}
	return kid, true
}
