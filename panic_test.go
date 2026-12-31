package gofuncy_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/foomo/gofuncy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/semaphore"
)

func TestPanicError_Error(t *testing.T) {
	t.Parallel()

	err := &gofuncy.PanicError{Value: "something went wrong"}
	assert.Equal(t, "panic: something went wrong", err.Error())
}

func TestPanicError_ErrorAs(t *testing.T) {
	t.Parallel()

	original := &gofuncy.PanicError{Value: 42, Stack: []byte("stack")}

	var wrapped error = original

	var target *gofuncy.PanicError

	require.ErrorAs(t, wrapped, &target)
	assert.Equal(t, 42, target.Value)
	assert.Equal(t, []byte("stack"), target.Stack)
}

func TestPanicError_NonStringValue(t *testing.T) {
	t.Parallel()

	err := &gofuncy.PanicError{Value: 42}
	assert.Equal(t, "panic: 42", err.Error())

	err2 := &gofuncy.PanicError{Value: struct{ X int }{X: 7}}
	assert.Equal(t, "panic: {7}", err2.Error())
}

func TestRecover_userCallbacks(t *testing.T) {
	t.Parallel()

	fail := func(context.Context) error { return errors.New("fail") }

	tests := map[string]gofuncy.GoOption{
		"middleware": gofuncy.WithMiddleware(func(gofuncy.Func) gofuncy.Func {
			return func(context.Context) error { panic("boom") }
		}),
		"fallback": gofuncy.WithFallback(func(context.Context, error) error { panic("boom") }),
		"retry": gofuncy.WithRetry(2,
			gofuncy.RetryBackoff(gofuncy.BackoffConstant(0)),
			gofuncy.RetryOnRetry(func(context.Context, int, error) { panic("boom") }),
		),
		"circuit breaker": gofuncy.WithCircuitBreaker(gofuncy.NewCircuitBreaker(
			gofuncy.CircuitBreakerIf(func(error) bool { panic("boom") }),
		)),
	}

	for name, opt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var panicErr *gofuncy.PanicError

			require.ErrorAs(t, gofuncy.Wait(t.Context(), fail, opt)(), &panicErr)
			assert.Equal(t, "boom", panicErr.Value)
			assert.NotEmpty(t, panicErr.Stack)
		})
	}
}

func TestRecover_errorHandler(t *testing.T) {
	t.Parallel()

	logs := make(chan string, 1)
	limiter := semaphore.NewWeighted(1)

	gofuncy.Go(t.Context(), func(context.Context) error { return errors.New("fail") },
		gofuncy.WithName("handler"),
		gofuncy.WithLimiter(limiter),
		gofuncy.WithLogger(slog.New(slog.NewTextHandler(chanWriter(logs), nil))),
		gofuncy.WithErrorHandler(func(context.Context, error) { panic("boom") }),
	)

	select {
	case line := <-logs:
		assert.Contains(t, line, "error handler panicked")
		assert.Contains(t, line, "name=handler")
		assert.Contains(t, line, "panic=boom")
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the log line")
	}

	// The slot is released
	require.NoError(t, limiter.Acquire(t.Context(), 1))
}

func TestRecover_stallHandler(t *testing.T) {
	t.Parallel()

	logs := make(chan string, 1)

	err := gofuncy.Do(t.Context(), func(context.Context) error {
		select {
		case line := <-logs:
			assert.Contains(t, line, "stall handler panicked")
			assert.Contains(t, line, "panic=boom")
		case <-time.After(time.Second):
			t.Error("timed out waiting for the log line")
		}

		return nil
	},
		gofuncy.WithLogger(slog.New(slog.NewTextHandler(chanWriter(logs), nil))),
		gofuncy.WithStallThreshold(time.Millisecond),
		gofuncy.WithStallHandler(func(context.Context, string, time.Duration) { panic("boom") }),
	)
	require.NoError(t, err)
}

// chanWriter sends each write to the channel as a string.
type chanWriter chan string

func (w chanWriter) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}
