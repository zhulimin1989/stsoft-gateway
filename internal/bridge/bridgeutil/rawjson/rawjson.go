package rawjson

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Object unmarshals a JSON object into raw fields while preserving each field's
// original JSON representation.
func Object(raw []byte) (map[string]json.RawMessage, error) {
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]json.RawMessage{}
	}
	return out, nil
}

func Clone(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

func IsNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

func IsPresent(raw json.RawMessage) bool {
	return len(raw) > 0
}

func String(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func Compact(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return nil, err
	}
	return append(json.RawMessage(nil), buf.Bytes()...), nil
}

func TrimmedString(raw json.RawMessage) string {
	return strings.TrimSpace(string(raw))
}
