package capabilityprofile

const (
	FieldActionPreserve            = "preserve"
	FieldActionAdapt               = "adapt"
	FieldActionDrop                = "drop"
	FieldActionReject              = "reject"
	FieldActionPreserveVendorExtra = "preserve_vendor_extra"
	FieldActionPassthroughRaw      = "passthrough_raw"
)

func IsFieldDispositionAction(action string) bool {
	switch action {
	case FieldActionPreserve,
		FieldActionAdapt,
		FieldActionDrop,
		FieldActionReject,
		FieldActionPreserveVendorExtra,
		FieldActionPassthroughRaw:
		return true
	default:
		return false
	}
}

func RegisteredFieldDispositionActions() []string {
	return []string{
		FieldActionPreserve,
		FieldActionAdapt,
		FieldActionDrop,
		FieldActionReject,
		FieldActionPreserveVendorExtra,
		FieldActionPassthroughRaw,
	}
}
