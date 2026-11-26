package contractsvendor

import _ "embed"

//go:embed runtime/protocol_bindings_contract.json
var protocolBindingsContract []byte

// ProtocolBindingsContractJSON returns the vendored publisher contract bytes.
func ProtocolBindingsContractJSON() []byte {
	out := make([]byte, len(protocolBindingsContract))
	copy(out, protocolBindingsContract)
	return out
}
