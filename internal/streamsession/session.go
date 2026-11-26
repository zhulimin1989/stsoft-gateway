package streamsession

import "github.com/tokenplatform/gateway/internal/model"

// StreamParserSession incrementally normalizes upstream stream payloads into a
// provider-agnostic StandardEvent sequence.
type StreamParserSession interface {
	Feed(data []byte) ([]model.StandardEvent, error)
	Finalize() ([]model.StandardEvent, error)
	FinalizeOnError(err error) ([]model.StandardEvent, error)
}
