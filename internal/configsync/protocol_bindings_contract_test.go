package configsync

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

const (
	protocolBindingsContractPath = "testdata/protocol_bindings_contract.json"
	updateProtocolBindingsEnv    = "GATEWAY_UPDATE_PROTOCOL_BINDINGS_CONTRACT"
)

func TestProtocolBindingsContractGolden(t *testing.T) {
	actual, err := json.MarshalIndent(CurrentProtocolBindingsContract(), "", "  ")
	if err != nil {
		t.Fatalf("marshal protocol bindings contract: %v", err)
	}
	actual = append(actual, '\n')

	if os.Getenv(updateProtocolBindingsEnv) == "1" {
		if err := os.MkdirAll(filepath.Dir(protocolBindingsContractPath), 0o755); err != nil {
			t.Fatalf("mkdir contract dir: %v", err)
		}
		if err := os.WriteFile(protocolBindingsContractPath, actual, 0o644); err != nil {
			t.Fatalf("write %s: %v", protocolBindingsContractPath, err)
		}
		t.Logf("updated %s", protocolBindingsContractPath)
		return
	}

	expected, err := os.ReadFile(protocolBindingsContractPath)
	if err != nil {
		t.Fatalf("read %s: %v\n\nIf this is intentional, run:\n  %s=1 go test ./internal/configsync -run TestProtocolBindingsContractGolden",
			protocolBindingsContractPath, err, updateProtocolBindingsEnv)
	}
	if !bytes.Equal(actual, expected) {
		t.Fatalf("protocol bindings contract drifted.\n\nIf this is intentional, update publisher in lockstep and run:\n  %s=1 go test ./internal/configsync -run TestProtocolBindingsContractGolden\n\n--- expected ---\n%s\n--- actual ---\n%s",
			updateProtocolBindingsEnv, expected, actual)
	}
}
