// The WindsorError is a user-facing error with a remediation and a wrapped cause.
// It provides New for user-facing errors, Wrap for named breadcrumb frames, and Errorf for other errors.
// Breadcrumbs reads frame messages from the chain structure, and Find gets the WindsorError to render.

package werror

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// =============================================================================
// Types
// =============================================================================

// WindsorError is an error with a user-facing message and a remediation.
type WindsorError struct {
	Message     string
	Remediation string
	Cause       error
}

// frame is one named breadcrumb in an error chain.
type frame struct {
	msg string
	err error
}

// mappedError replaces the text of an error from outside this package.
type mappedError struct {
	text  string
	cause error
}

// =============================================================================
// Constructor
// =============================================================================

// New returns a WindsorError. Cause may be nil when the error starts a new condition.
func New(message, remediation string, cause error) *WindsorError {
	return &WindsorError{Message: message, Remediation: remediation, Cause: cause}
}

// Wrap returns err with one named breadcrumb frame added, or nil when err is nil.
// The frame message is the formatted text. errors.Is and errors.As see through the frame.
func Wrap(err error, format string, args ...any) error {
	if err == nil {
		return nil
	}
	return &frame{msg: fmt.Sprintf(format, args...), err: err}
}

// Errorf returns the error that fmt.Errorf returns, so %w wraps a cause and Breadcrumbs adds no entry.
// Use New when the user can fix the problem, and Wrap to add context.
func Errorf(format string, args ...any) error {
	return fmt.Errorf(format, args...) //nolint:forbidigo // Only werror constructs an error with fmt.Errorf.
}

// =============================================================================
// Public Methods
// =============================================================================

// Error returns the user-facing message without the cause.
func (e *WindsorError) Error() string {
	return e.Message
}

// Unwrap returns the wrapped cause.
func (e *WindsorError) Unwrap() error {
	return e.Cause
}

// LogValue returns the message and remediation as structured log attributes.
func (e *WindsorError) LogValue() slog.Value {
	attrs := []slog.Attr{slog.String("message", e.Message)}
	if e.Remediation != "" {
		attrs = append(attrs, slog.String("remediation", e.Remediation))
	}
	return slog.GroupValue(attrs...)
}

// Error returns the frame message followed by the wrapped error text.
func (f *frame) Error() string {
	return f.msg + ": " + f.err.Error()
}

// Unwrap returns the wrapped error.
func (f *frame) Unwrap() error {
	return f.err
}

// Breadcrumbs returns one message per Wrap frame and WindsorError in the chain, outermost first.
// It ends with the text of the innermost error when that error is neither a frame nor a
// WindsorError. Intermediate fmt.Errorf wraps add no entry, because their text repeats the chain.
// Each entry has no surrounding whitespace. A message that ends the previous entry adds no entry.
func Breadcrumbs(err error) []string {
	var crumbs []string
	for err != nil {
		switch e := err.(type) {
		case *frame:
			crumbs = appendCrumb(crumbs, e.msg)
		case *WindsorError:
			crumbs = appendCrumb(crumbs, e.Message)
		default:
			if errors.Unwrap(err) == nil {
				crumbs = appendCrumb(crumbs, err.Error())
			}
		}
		err = errors.Unwrap(err)
	}
	return crumbs
}

// Find returns the outermost WindsorError in the single-cause chain of err, or nil when there is none.
// It does not look inside an error that joins several causes, such as one from errors.Join, because
// the message of one cause would then hide the others.
func Find(err error) *WindsorError {
	for err != nil {
		if we, ok := err.(*WindsorError); ok {
			return we
		}
		err = errors.Unwrap(err)
	}
	return nil
}

// MapText returns err with mapping applied to each message and remediation in its single-cause chain.
// The result keeps its Wrap frames and WindsorErrors, so Breadcrumbs and Find still read it.
// An error whose text does not change keeps its type, unless one of its causes changes.
func MapText(err error, mapping func(string) string) error {
	mapped, _ := mapText(err, mapping)
	return mapped
}

// Error returns the mapped text.
func (m *mappedError) Error() string {
	return m.text
}

// Unwrap returns the mapped cause.
func (m *mappedError) Unwrap() error {
	return m.cause
}

// =============================================================================
// Helpers
// =============================================================================

// mapText applies mapping to err and its causes, and reports whether a text changed.
func mapText(err error, mapping func(string) string) (error, bool) {
	if err == nil {
		return nil, false
	}
	cause, changed := mapText(errors.Unwrap(err), mapping)
	var mapped error
	switch e := err.(type) {
	case *frame:
		msg := mapping(e.msg)
		changed = changed || msg != e.msg
		mapped = &frame{msg: msg, err: cause}
	case *WindsorError:
		message, remediation := mapping(e.Message), mapping(e.Remediation)
		changed = changed || message != e.Message || remediation != e.Remediation
		mapped = &WindsorError{Message: message, Remediation: remediation, Cause: cause}
	default:
		text := mapping(err.Error())
		changed = changed || text != err.Error()
		mapped = &mappedError{text: text, cause: cause}
	}
	if !changed {
		return err, false
	}
	return mapped, true
}

// appendCrumb adds msg to crumbs without surrounding whitespace, unless the last entry ends with it.
func appendCrumb(crumbs []string, msg string) []string {
	msg = strings.TrimSpace(msg)
	if n := len(crumbs); n > 0 && strings.HasSuffix(crumbs[n-1], msg) {
		return crumbs
	}
	return append(crumbs, msg)
}
