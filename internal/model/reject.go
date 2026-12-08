package model

import "fmt"

// Rejection reasons shown to the user.
const (
	RejectDRM         = "drm"
	RejectUnsupported = "unsupported"
	RejectDamaged     = "damaged"
	RejectTooLarge    = "too_large"
	RejectUnsafe      = "unsafe"
)

// Reject is returned by the pipeline when a file cannot be accepted. Message is
// a complete, user-facing sentence.
type Reject struct {
	Code    string
	Reason  string
	Message string
}

func (r *Reject) Error() string { return r.Message }

// Rejectf builds a Reject.
func Rejectf(code, reason, format string, args ...any) *Reject {
	return &Reject{Code: code, Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// Finding severities.
const (
	SevInfo  = "info"
	SevWarn  = "warn"
	SevError = "error"
)

// NewFinding builds a Finding; path may be "".
func NewFinding(code, severity, path, format string, args ...any) Finding {
	f := Finding{Code: code, Severity: severity, Message: fmt.Sprintf(format, args...)}
	if path != "" {
		p := path
		f.Path = &p
	}
	return f
}
