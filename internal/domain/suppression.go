package domain

import "time"

// Reasons of a suppression.
const (
	ReasonBounce    = "bounce"
	ReasonComplaint = "complaint"
	ReasonManual    = "manual"
)

// ValidReason tells whether s is a reason of a suppression.
func ValidReason(s string) bool {
	return s == ReasonBounce || s == ReasonComplaint || s == ReasonManual
}

// Suppression is an address that the service does not send to.
type Suppression struct {
	ID      string
	Address string
	Reason  string
	// MessageID is the ID of the message that caused the suppression. It is
	// empty when no message caused it.
	MessageID string
	CreatedAt time.Time
}

// NewSuppressionInput is the input to create a manual suppression.
type NewSuppressionInput struct {
	Address string
}

// Validate checks the address.
func (in NewSuppressionInput) Validate() *Violation {
	return newViolation(CodeValidationFailed, CheckAddress("/address", in.Address))
}
