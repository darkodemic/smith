// Package ops defines the error model shared by the CLI, the daemon and the
// helpers. Every failure carries a category, a human-readable message, a
// remediation hint and, when it happened inside a tracked operation, the
// operation ID, so that the CLI can render it uniformly in text or JSON.
package ops

import (
	"errors"
	"fmt"
	"strings"
)

// Category classifies a failure so that callers and the CLI can react
// uniformly without parsing messages.
type Category string

// Known categories. The set is closed on purpose: a new kind of failure is a
// design change, not a one-off string.
const (
	CategoryInvalidInput Category = "invalid_input"
	CategoryNotFound     Category = "not_found"
	CategoryConflict     Category = "conflict"
	CategoryUnauthorized Category = "unauthorized"
	CategoryPolicy       Category = "policy_denied"
	CategoryUnsupported  Category = "unsupported"
	CategoryPrecondition Category = "precondition_failed"
	CategoryBackend      Category = "backend_failure"
	CategoryTimeout      Category = "timeout"
	CategoryInternal     Category = "internal"
)

// ExitCode maps a category to a stable process exit code. Zero is never
// returned; success is decided by the caller.
func (c Category) ExitCode() int {
	switch c {
	case CategoryInvalidInput:
		return 2
	case CategoryNotFound:
		return 3
	case CategoryConflict:
		return 4
	case CategoryUnauthorized:
		return 5
	case CategoryPolicy:
		return 6
	case CategoryUnsupported:
		return 7
	case CategoryPrecondition:
		return 8
	case CategoryBackend:
		return 9
	case CategoryTimeout:
		return 10
	default:
		return 1
	}
}

// Error is the structured failure type. It is safe to marshal to JSON; the
// wrapped cause is only used for logging and errors.Is/As.
type Error struct {
	Category Category `json:"category"`
	// Code is an optional stable machine-readable identifier finer than the
	// category, for example AUTH_POLICY_DENIED. Clients match on it; the
	// message stays free to change.
	Code        string `json:"code,omitempty"`
	Message     string `json:"message"`
	Remediation string `json:"remediation,omitempty"`
	OperationID string `json:"operation_id,omitempty"`
	cause       error
	// answer marks an error the other end of a control call sent as its
	// answer, as opposed to one this side made because no answer came.
	// It is not part of the encoding: only the receiving side sets it.
	answer bool
}

// New creates an error with a category and message.
func New(category Category, message string) *Error {
	return &Error{Category: category, Message: message}
}

// Newf creates an error with a formatted message.
func Newf(category Category, format string, args ...any) *Error {
	return &Error{Category: category, Message: fmt.Sprintf(format, args...)}
}

// Wrap attaches a cause to a new categorized error. The cause is not shown in
// Message; callers add context deliberately.
func Wrap(category Category, cause error, message string) *Error {
	return &Error{Category: category, Message: message, cause: cause}
}

// WithRemediation sets the remediation hint and returns the same error.
func (e *Error) WithRemediation(hint string) *Error {
	e.Remediation = hint
	return e
}

// AsAnswer marks the error as the answer the other end of a call sent,
// and returns the same error. Only the receiving side of a control call
// sets it, on the error it decoded from the answer.
func (e *Error) AsAnswer() *Error {
	e.answer = true
	return e
}

// IsAnswer reports whether err is an error the other end of a control
// call sent as its answer: that end received the request and is done with
// it. Any other error, a transport failure or a time-out among them, says
// nothing about whether the other end is still at work.
//
// Only the error itself counts, not one it wraps: whoever wraps an answer
// makes an error of their own, whatever the wrapping.
func IsAnswer(err error) bool {
	e, ok := err.(*Error)
	return ok && e != nil && e.answer
}

// WithCode sets the stable code and returns the same error.
func (e *Error) WithCode(code string) *Error {
	e.Code = code
	return e
}

// CodeOf returns the stable code of a structured error, or "".
func CodeOf(err error) string {
	if e, ok := As(err); ok {
		return e.Code
	}
	return ""
}

// WithOperation records the operation this error belongs to.
func (e *Error) WithOperation(id string) *Error {
	e.OperationID = id
	return e
}

// Error renders "category: message" with the remediation and operation
// appended when present. A nil receiver renders a placeholder rather than
// panicking: a typed nil can reach here through an error interface.
func (e *Error) Error() string {
	if e == nil {
		return "internal: nil error value"
	}
	var b strings.Builder
	b.WriteString(string(e.Category))
	b.WriteString(": ")
	b.WriteString(e.Message)
	if e.Remediation != "" {
		b.WriteString(" (remediation: ")
		b.WriteString(e.Remediation)
		b.WriteString(")")
	}
	if e.OperationID != "" {
		b.WriteString(" [operation ")
		b.WriteString(e.OperationID)
		b.WriteString("]")
	}
	return b.String()
}

// Unwrap exposes the cause for errors.Is and errors.As.
func (e *Error) Unwrap() error { return e.cause }

// As extracts a structured error from an error chain. A typed nil inside a
// non-nil interface is not a structured error: reporting it as one would
// hand callers a pointer they cannot use.
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) && e != nil {
		return e, true
	}
	return nil, false
}

// CategoryOf returns the category of err, or CategoryInternal when err is not
// a structured error. A nil error has no category and returns "".
func CategoryOf(err error) Category {
	if err == nil {
		return ""
	}
	if e, ok := As(err); ok {
		return e.Category
	}
	return CategoryInternal
}

// Coerce turns any error into a structured error without losing the original
// as the cause. Structured errors are returned unchanged.
func Coerce(err error) *Error {
	if err == nil {
		return nil
	}
	if e, ok := As(err); ok {
		return e
	}
	return Wrap(CategoryInternal, err, err.Error())
}
