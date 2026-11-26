package response

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// deadlineWriter is a fake inner writer that satisfies the SetWriteDeadline
// method http.NewResponseController looks for. If the wrapper chain
// implements Unwrap correctly, the controller walks the chain and ends
// up calling this method. If a wrapper is missing Unwrap, the controller
// returns an error without reaching here.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (d *deadlineWriter) SetWriteDeadline(t time.Time) error {
	d.deadlines = append(d.deadlines, t)
	return nil
}

// TestSSEDisclosureWriter_UnwrapReachesInnerWriter guards against the
// regression where SSEDisclosureWriter lacks Unwrap, breaking
// http.NewResponseController.SetWriteDeadline. Symptom: long SSE
// streams get killed by server.WriteTimeout instead of the
// per-request deadline transport sets.
func TestSSEDisclosureWriter_UnwrapReachesInnerWriter(t *testing.T) {
	inner := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}

	w := NewSSEDisclosureWriter(inner, &model.RequestContext{}, configsync.AnonymizedDisclosure)

	// Direct method probe: the wrapper must expose Unwrap returning the
	// inner writer. Go's http.NewResponseController uses this exact
	// signature to walk the writer chain.
	got := w.Unwrap()
	if got == nil {
		t.Fatal("SSEDisclosureWriter.Unwrap returned nil — server.WriteTimeout will kill long streams")
	}
	if _, ok := got.(*deadlineWriter); !ok {
		t.Fatalf("Unwrap chain broken: got %T, want *deadlineWriter", got)
	}
}

// TestSSETransformWriter_UnwrapReachesInnerWriter mirrors the disclosure
// case. Both wrappers must Unwrap so the writer chain is traversable
// regardless of which order they're applied in.
func TestSSETransformWriter_UnwrapReachesInnerWriter(t *testing.T) {
	inner := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}

	// SSETransformWriter needs parser + formatter; for the unwrap test
	// they can be nil because we never call Write.
	w := NewSSETransformWriter(inner, nil, nil, &model.RequestContext{})

	got := w.Unwrap()
	if got == nil {
		t.Fatal("SSETransformWriter.Unwrap returned nil — server.WriteTimeout will kill long streams")
	}
	if _, ok := got.(*deadlineWriter); !ok {
		t.Fatalf("Unwrap chain broken: got %T, want *deadlineWriter", got)
	}
}

// TestNestedUnwrapChain_ReachesInner asserts both wrappers stacked
// (the production order) still traverse all the way down. This is the
// real failure shape: SSE transport sees the outermost SSEDisclosureWriter,
// has to walk through SSETransformWriter, then reach inner.
func TestNestedUnwrapChain_ReachesInner(t *testing.T) {
	inner := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	rc := &model.RequestContext{}
	transform := NewSSETransformWriter(inner, nil, nil, rc)
	disclosure := NewSSEDisclosureWriter(transform, rc, configsync.AnonymizedDisclosure)

	// Walk: disclosure → transform → inner
	first := disclosure.Unwrap()
	if first == nil {
		t.Fatal("disclosure.Unwrap returned nil")
	}
	transformUW, ok := first.(*SSETransformWriter)
	if !ok {
		t.Fatalf("first unwrap should be SSETransformWriter, got %T", first)
	}
	second := transformUW.Unwrap()
	if _, ok := second.(*deadlineWriter); !ok {
		t.Fatalf("second unwrap should be *deadlineWriter, got %T", second)
	}
}

