// Package apperror classifies CLI usage/config errors, runtime errors, and
// cancellation errors into consistent process exit codes.
package apperror

import (
	"context"
	"errors"
	"fmt"
)

// Process exit codes defined by the ruyi-deck CLI specification.
const (
	ExitOK       = 0
	ExitRuntime  = 1
	ExitUsage    = 2
	ExitCanceled = 130
)

// Kind identifies the error category used for exit code mapping.
type Kind int

const (
	KindRuntime Kind = iota + 1
	KindUsage
	KindCanceled
)

// Error wraps an underlying error with a CLI error category.
type Error struct {
	Kind Kind
	Err  error
}

// Error returns the wrapped error message.
func (e *Error) Error() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

// Unwrap exposes the underlying error for errors.Is and errors.As.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Usage wraps an error as a CLI argument or configuration validation error (exit 2).
func Usage(err error) error {
	if err == nil {
		return nil
	}
	return &Error{Kind: KindUsage, Err: err}
}

// Usagef formats a new CLI argument or configuration validation error (exit 2).
func Usagef(format string, args ...any) error {
	return &Error{Kind: KindUsage, Err: fmt.Errorf(format, args...)}
}

// Runtime wraps an error as a runtime operational error (exit 1).
func Runtime(err error) error {
	if err == nil {
		return nil
	}
	return &Error{Kind: KindRuntime, Err: err}
}

// Runtimef formats a new runtime operational error (exit 1).
func Runtimef(format string, args ...any) error {
	return &Error{Kind: KindRuntime, Err: fmt.Errorf(format, args...)}
}

// Canceled wraps an error as an interrupted/canceled operation error (exit 130).
func Canceled(err error) error {
	if err == nil {
		err = context.Canceled
	}
	return &Error{Kind: KindCanceled, Err: err}
}

// ExitCode maps an error to its CLI exit code.
// Cancellation takes precedence so interrupted operations consistently return 130.
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	if errors.Is(err, context.Canceled) {
		return ExitCanceled
	}
	var appErr *Error
	if errors.As(err, &appErr) {
		switch appErr.Kind {
		case KindCanceled:
			return ExitCanceled
		case KindUsage:
			return ExitUsage
		case KindRuntime:
			return ExitRuntime
		}
	}
	return ExitRuntime
}
