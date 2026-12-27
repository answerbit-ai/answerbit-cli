// Package exitcode defines stable, script-friendly process exit codes.
package exitcode

import (
	"context"
	"errors"
)

const (
	// OK indicates successful command completion.
	OK = 0
	// General indicates an unexpected client, transport, or server failure.
	General = 1
	// Usage indicates invalid arguments, flags, or missing local prerequisites.
	Usage = 2
	// Auth indicates missing, invalid, or revoked credentials or permissions.
	Auth = 3
	// Canceled indicates the run was canceled by signal/user or timed out.
	Canceled = 4
	// InsufficientCredits indicates the workspace or brand has insufficient credits.
	InsufficientCredits = 5
)

// Error wraps an underlying cause with a deterministic exit code and optional remediation hint.
type Error struct {
	Code int
	Msg  string
	Hint string
	Err  error
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "command failed"
}

// Unwrap exposes the underlying error for errors.Is and errors.As checks.
func (e *Error) Unwrap() error {
	return e.Err
}

// New constructs a coded error with a human-readable message.
func New(code int, msg string) *Error {
	return &Error{Code: code, Msg: msg}
}

// WithHint constructs a coded error paired with an actionable remediation hint.
func WithHint(code int, msg, hint string) *Error {
	return &Error{Code: code, Msg: msg, Hint: hint}
}

// Wrap associates an exit code with an existing error while preserving its chain.
func Wrap(code int, msg string, err error) *Error {
	return &Error{Code: code, Msg: msg, Err: err}
}

// FromError resolves the exit code for any error value.
func FromError(err error) int {
	if err == nil {
		return OK
	}
	var coded *Error
	if errors.As(err, &coded) {
		return coded.Code
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Canceled
	}
	return General
}

// HintFromError returns the remediation hint attached to err, if any.
func HintFromError(err error) string {
	var coded *Error
	if errors.As(err, &coded) {
		return coded.Hint
	}
	return ""
}
