package inventory

// =============================================================================
// Types
// =============================================================================

// PermanentError is a download failure that another attempt cannot repair, such as a 404.
type PermanentError struct {
	Err error
}

// =============================================================================
// Public Methods
// =============================================================================

// Error returns the message of the failure.
func (e *PermanentError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the failure itself, so errors.Is and errors.As see it.
func (e *PermanentError) Unwrap() error {
	return e.Err
}
