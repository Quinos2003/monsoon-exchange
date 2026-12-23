package domain

import "errors"

// Sentinel errors. Callers match them with errors.Is.
var (
	ErrUnknownAsset        = errors.New("unknown asset")
	ErrInvalidAccount      = errors.New("invalid account")
	ErrInvalidEntry        = errors.New("invalid journal entry")
	ErrUnbalancedEntry     = errors.New("journal entry does not balance")
	ErrInsufficientFunds   = errors.New("insufficient funds")
	ErrIdempotencyConflict = errors.New("idempotency key reused with a different payload")
)
