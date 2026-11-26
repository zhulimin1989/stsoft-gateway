package diagnostics

const (
	ActionDrop      = "drop"
	ActionStrip     = "strip"
	ActionReject    = "reject"
	ActionSerialize = "serialize"
	ActionClamp     = "clamp"
)

// Decision records a request bridge's explicit handling of a field whose wire
// shape was not simply copied through.
type Decision struct {
	Path   string `json:"path"`
	Action string `json:"action"`
	Reason string `json:"reason"`
}

func Add(decisions *[]Decision, path, action, reason string) {
	if decisions == nil {
		return
	}
	*decisions = append(*decisions, Decision{Path: path, Action: action, Reason: reason})
}
