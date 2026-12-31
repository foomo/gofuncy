package gofuncy

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
)

// PanicError wraps a recovered panic value with its stack trace.
type PanicError struct {
	Value any
	Stack []byte
}

// Error implements the error interface for PanicError.
func (e *PanicError) Error() string {
	return fmt.Sprintf("panic: %v", e.Value)
}

// Unwrap returns the underlying error if the panic value implements error.
func (e *PanicError) Unwrap() error {
	if err, ok := e.Value.(error); ok {
		return err
	}

	return nil
}

// recoverError converts a panic into a *PanicError assigned to the given error pointer.
// Usage: defer recoverError(&err)
func recoverError(err *error) {
	if r := recover(); r != nil {
		*err = &PanicError{
			Value: r,
			Stack: debug.Stack(),
		}
	}
}

// logPanic recovers a panic from a handler that has no caller to return an error to.
// Usage: defer logPanic(ctx, l, msg, name)
func logPanic(ctx context.Context, l *slog.Logger, msg, name string) {
	if r := recover(); r != nil {
		if l == nil {
			l = slog.Default()
		}

		l.ErrorContext(ctx, msg, "name", name, "panic", r, "stack", string(debug.Stack()))
	}
}
