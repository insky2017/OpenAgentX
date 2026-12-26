package domain

// Only these fixed messages may cross the Worker boundary. Neither transport
// errors nor Runtime output are safe to include in the journal.
const (
	NetworkRecheckRuntimeDiagnostic     = "runtime health or protocol probe failed"
	NetworkRecheckEndpointDiagnostic    = "network endpoint probe failed"
	NetworkRecheckUnsupportedDiagnostic = "runtime cannot verify effective network"
)

func ValidNetworkRecheckDiagnostic(diagnostic string) bool {
	switch diagnostic {
	case NetworkRecheckRuntimeDiagnostic, NetworkRecheckEndpointDiagnostic, NetworkRecheckUnsupportedDiagnostic, NetworkApplyFailedDiagnostic:
		return true
	}
	return false
}
