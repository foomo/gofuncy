package gofuncy_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/foomo/gofuncy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCircuitBreaker_passesWhenClosed(t *testing.T) {
	t.Parallel()

	cb := gofuncy.NewCircuitBreaker(gofuncy.CircuitBreakerThreshold(3))

	g := gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		return nil
	}, gofuncy.WithCircuitBreaker(cb))

	require.NoError(t, g.Wait())
}

func TestCircuitBreaker_opensAfterThreshold(t *testing.T) {
	t.Parallel()

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(3),
		gofuncy.CircuitBreakerCooldown(time.Hour),
	)

	// Trip the circuit with 3 failures
	for range 3 {
		g := gofuncy.NewGroup(t.Context())
		g.Add(func(ctx context.Context) error {
			return fmt.Errorf("fail")
		}, gofuncy.WithCircuitBreaker(cb))
		_ = g.Wait()
	}

	// Next call should be rejected
	g := gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		t.Fatal("should not be called")
		return nil
	}, gofuncy.WithCircuitBreaker(cb))

	err := g.Wait()
	require.ErrorIs(t, err, gofuncy.ErrCircuitOpen)
}

func TestCircuitBreaker_resetsOnSuccess(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32

	cb := gofuncy.NewCircuitBreaker(gofuncy.CircuitBreakerThreshold(3))

	// 2 failures (under threshold)
	for range 2 {
		g := gofuncy.NewGroup(t.Context())
		g.Add(func(ctx context.Context) error {
			calls.Add(1)
			return fmt.Errorf("fail")
		}, gofuncy.WithCircuitBreaker(cb))
		_ = g.Wait()
	}

	// 1 success — resets counter
	g := gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		calls.Add(1)
		return nil
	}, gofuncy.WithCircuitBreaker(cb))
	require.NoError(t, g.Wait())

	// 2 more failures — still under threshold (counter was reset)
	for range 2 {
		g := gofuncy.NewGroup(t.Context())
		g.Add(func(ctx context.Context) error {
			calls.Add(1)
			return fmt.Errorf("fail")
		}, gofuncy.WithCircuitBreaker(cb))
		_ = g.Wait()
	}

	// Should still pass through (2 < 3)
	g = gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		calls.Add(1)
		return nil
	}, gofuncy.WithCircuitBreaker(cb))
	require.NoError(t, g.Wait())
}

func TestCircuitBreaker_halfOpenProbeSucceeds(t *testing.T) {
	t.Parallel()

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(2),
		gofuncy.CircuitBreakerCooldown(10*time.Millisecond),
	)

	// Trip the circuit
	for range 2 {
		g := gofuncy.NewGroup(t.Context())
		g.Add(func(ctx context.Context) error {
			return fmt.Errorf("fail")
		}, gofuncy.WithCircuitBreaker(cb))
		_ = g.Wait()
	}

	// Wait for cooldown
	time.Sleep(20 * time.Millisecond)

	// Probe should succeed and close the circuit
	g := gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		return nil
	}, gofuncy.WithCircuitBreaker(cb))
	require.NoError(t, g.Wait())

	// Circuit should be closed — normal calls work
	g = gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		return nil
	}, gofuncy.WithCircuitBreaker(cb))
	require.NoError(t, g.Wait())
}

func TestCircuitBreaker_halfOpenProbeFails(t *testing.T) {
	t.Parallel()

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(2),
		gofuncy.CircuitBreakerCooldown(10*time.Millisecond),
	)

	// Trip the circuit
	for range 2 {
		g := gofuncy.NewGroup(t.Context())
		g.Add(func(ctx context.Context) error {
			return fmt.Errorf("fail")
		}, gofuncy.WithCircuitBreaker(cb))
		_ = g.Wait()
	}

	// Wait for cooldown
	time.Sleep(20 * time.Millisecond)

	// Probe fails — circuit should reopen
	g := gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		return fmt.Errorf("still broken")
	}, gofuncy.WithCircuitBreaker(cb))
	err := g.Wait()
	require.EqualError(t, err, "still broken")

	// Next call should be rejected immediately
	g = gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		t.Fatal("should not be called")
		return nil
	}, gofuncy.WithCircuitBreaker(cb))
	err = g.Wait()
	require.ErrorIs(t, err, gofuncy.ErrCircuitOpen)
}

func TestCircuitBreaker_ignoresContextErrors(t *testing.T) {
	t.Parallel()

	cb := gofuncy.NewCircuitBreaker(gofuncy.CircuitBreakerThreshold(1))

	g := gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		return context.Canceled
	}, gofuncy.WithCircuitBreaker(cb))
	_ = g.Wait()

	// Circuit should still be closed
	g = gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		return nil
	}, gofuncy.WithCircuitBreaker(cb))
	require.NoError(t, g.Wait())
}

func TestCircuitBreaker_customFailureIf(t *testing.T) {
	t.Parallel()

	retryable := fmt.Errorf("retryable")

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(1),
		gofuncy.CircuitBreakerIf(func(err error) bool {
			return !errors.Is(err, retryable)
		}),
	)

	// This error should not count as a failure
	g := gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		return retryable
	}, gofuncy.WithCircuitBreaker(cb))
	_ = g.Wait()

	// Circuit should still be closed
	g = gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		return nil
	}, gofuncy.WithCircuitBreaker(cb))
	require.NoError(t, g.Wait())
}

func TestCircuitBreaker_onStateChange(t *testing.T) {
	t.Parallel()

	var transitions []string

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(2),
		gofuncy.CircuitBreakerCooldown(10*time.Millisecond),
		gofuncy.CircuitBreakerOnStateChange(func(from, to gofuncy.CircuitState) {
			transitions = append(transitions, fmt.Sprintf("%s->%s", from, to))
		}),
	)

	// Trip the circuit: closed -> open
	for range 2 {
		g := gofuncy.NewGroup(t.Context())
		g.Add(func(ctx context.Context) error {
			return fmt.Errorf("fail")
		}, gofuncy.WithCircuitBreaker(cb))
		_ = g.Wait()
	}

	// Wait for cooldown
	time.Sleep(20 * time.Millisecond)

	// Probe succeeds: open -> half-open -> closed
	g := gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		return nil
	}, gofuncy.WithCircuitBreaker(cb))
	require.NoError(t, g.Wait())

	assert.Equal(t, []string{
		"closed->open",
		"open->half-open",
		"half-open->closed",
	}, transitions)
}

func TestCircuitBreaker_composesWithRetry(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(5),
		gofuncy.CircuitBreakerCooldown(time.Hour),
	)

	// Circuit breaker wraps outside retry
	g := gofuncy.NewGroup(t.Context())
	g.Add(func(ctx context.Context) error {
		calls.Add(1)
		return fmt.Errorf("fail")
	},
		gofuncy.WithRetry(3, gofuncy.RetryBackoff(gofuncy.BackoffConstant(0))),
		gofuncy.WithCircuitBreaker(cb),
	)

	err := g.Wait()
	require.Error(t, err)
	// Retry exhausted 3 attempts, circuit sees 1 final failure
	assert.Equal(t, int32(3), calls.Load())
}

func TestCircuitBreaker_lateSuccessKeepsProbeRecoverable(t *testing.T) {
	t.Parallel()

	const cooldown = 10 * time.Millisecond

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(2),
		gofuncy.CircuitBreakerCooldown(cooldown),
	)
	fail := func(context.Context) error { return errors.New("fail") }
	succeed := func(context.Context) error { return nil }

	// A slow call is admitted while the circuit is closed
	started := make(chan struct{})
	release := make(chan struct{})
	wait := gofuncy.Wait(t.Context(), func(context.Context) error {
		close(started)
		<-release

		return nil
	}, gofuncy.WithCircuitBreaker(cb))

	<-started

	for range 2 {
		require.EqualError(t, gofuncy.Do(t.Context(), fail, gofuncy.WithCircuitBreaker(cb)), "fail")
	}

	// It succeeds after the circuit opened
	close(release)
	require.NoError(t, wait())

	// A single failed probe reopens the circuit
	time.Sleep(2 * cooldown)
	require.EqualError(t, gofuncy.Do(t.Context(), fail, gofuncy.WithCircuitBreaker(cb)), "fail")

	// The next probe is admitted after another cooldown
	time.Sleep(2 * cooldown)
	require.NoError(t, gofuncy.Do(t.Context(), succeed, gofuncy.WithCircuitBreaker(cb)))
}

func TestCircuitBreaker_staleSuccessDoesNotCloseHalfOpen(t *testing.T) {
	t.Parallel()

	const cooldown = 10 * time.Millisecond

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(1),
		gofuncy.CircuitBreakerCooldown(cooldown),
	)

	block := func(started, release chan struct{}) gofuncy.Func {
		return func(context.Context) error {
			close(started)
			<-release

			return nil
		}
	}

	staleStarted, staleRelease := make(chan struct{}), make(chan struct{})
	waitStale := gofuncy.Wait(t.Context(), block(staleStarted, staleRelease), gofuncy.WithCircuitBreaker(cb))

	<-staleStarted

	require.Error(t, gofuncy.Do(t.Context(), func(context.Context) error {
		return errors.New("fail")
	}, gofuncy.WithCircuitBreaker(cb)))
	time.Sleep(2 * cooldown)

	probeStarted, probeRelease := make(chan struct{}), make(chan struct{})
	waitProbe := gofuncy.Wait(t.Context(), block(probeStarted, probeRelease), gofuncy.WithCircuitBreaker(cb))

	<-probeStarted

	// The stale call succeeds while the probe is in flight
	close(staleRelease)
	require.NoError(t, waitStale())

	succeed := func(context.Context) error { return nil }
	require.ErrorIs(t, gofuncy.Do(t.Context(), succeed, gofuncy.WithCircuitBreaker(cb)), gofuncy.ErrCircuitOpen)

	// Only the probe closes the circuit
	close(probeRelease)
	require.NoError(t, waitProbe())
	require.NoError(t, gofuncy.Do(t.Context(), succeed, gofuncy.WithCircuitBreaker(cb)))
}

func TestCircuitBreaker_ignoredErrorDoesNotCloseHalfOpen(t *testing.T) {
	t.Parallel()

	const cooldown = 10 * time.Millisecond

	var transitions []string

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(1),
		gofuncy.CircuitBreakerCooldown(cooldown),
		gofuncy.CircuitBreakerOnStateChange(func(from, to gofuncy.CircuitState) {
			transitions = append(transitions, fmt.Sprintf("%s->%s", from, to))
		}),
	)

	require.Error(t, gofuncy.Do(t.Context(), func(context.Context) error {
		return errors.New("fail")
	}, gofuncy.WithCircuitBreaker(cb)))
	time.Sleep(2 * cooldown)

	// An inconclusive probe returns to open
	require.ErrorIs(t, gofuncy.Do(t.Context(), func(context.Context) error {
		return context.Canceled
	}, gofuncy.WithCircuitBreaker(cb)), context.Canceled)

	// The next call probes again without another cooldown
	require.NoError(t, gofuncy.Do(t.Context(), func(context.Context) error {
		return nil
	}, gofuncy.WithCircuitBreaker(cb)))

	assert.Equal(t, []string{
		"closed->open",
		"open->half-open",
		"half-open->open",
		"open->half-open",
		"half-open->closed",
	}, transitions)
}

func TestCircuitBreaker_ignoredErrorKeepsFailureCount(t *testing.T) {
	t.Parallel()

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(2),
		gofuncy.CircuitBreakerCooldown(time.Hour),
	)
	fail := errors.New("fail")

	for _, want := range []error{fail, context.Canceled, fail} {
		require.ErrorIs(t, gofuncy.Do(t.Context(), func(context.Context) error {
			return want
		}, gofuncy.WithCircuitBreaker(cb)), want)
	}

	require.ErrorIs(t, gofuncy.Do(t.Context(), func(context.Context) error {
		return nil
	}, gofuncy.WithCircuitBreaker(cb)), gofuncy.ErrCircuitOpen)
}

func TestCircuitBreaker_timeoutCountsAsFailure(t *testing.T) {
	t.Parallel()

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(2),
		gofuncy.CircuitBreakerCooldown(time.Hour),
	)
	hang := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}

	for range 2 {
		require.ErrorIs(t, gofuncy.Do(t.Context(), hang,
			gofuncy.WithTimeout(time.Millisecond),
			gofuncy.WithCircuitBreaker(cb),
		), context.DeadlineExceeded)
	}

	require.ErrorIs(t, gofuncy.Do(t.Context(), hang, gofuncy.WithCircuitBreaker(cb)), gofuncy.ErrCircuitOpen)
}

func TestCircuitBreaker_ignoresCallerDeadline(t *testing.T) {
	t.Parallel()

	cb := gofuncy.NewCircuitBreaker(
		gofuncy.CircuitBreakerThreshold(1),
		gofuncy.CircuitBreakerCooldown(time.Hour),
	)

	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()

	require.ErrorIs(t, gofuncy.Do(ctx, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	},
		gofuncy.WithTimeout(time.Hour),
		gofuncy.WithCircuitBreaker(cb),
	), context.DeadlineExceeded)

	require.NoError(t, gofuncy.Do(t.Context(), func(context.Context) error {
		return nil
	}, gofuncy.WithCircuitBreaker(cb)))
}

func TestCircuitBreaker_panicInProbeCallbackKeepsProbeRecoverable(t *testing.T) {
	t.Parallel()

	const cooldown = 10 * time.Millisecond

	tests := map[string]struct {
		cbOpts   []gofuncy.CircuitBreakerOption
		callOpts []gofuncy.GoOption
	}{
		"retry callback": {
			callOpts: []gofuncy.GoOption{gofuncy.WithRetry(2, gofuncy.RetryOnRetry(func(context.Context, int, error) {
				panic("boom")
			}))},
		},
		"state change callback": {
			cbOpts: []gofuncy.CircuitBreakerOption{gofuncy.CircuitBreakerOnStateChange(func() func(_, to gofuncy.CircuitState) {
				var once sync.Once

				return func(_, to gofuncy.CircuitState) {
					if to == gofuncy.CircuitHalfOpen {
						once.Do(func() { panic("boom") })
					}
				}
			}())},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cb := gofuncy.NewCircuitBreaker(append(tt.cbOpts,
				gofuncy.CircuitBreakerThreshold(1),
				gofuncy.CircuitBreakerCooldown(cooldown),
			)...)
			fail := func(context.Context) error { return errors.New("fail") }

			require.EqualError(t, gofuncy.Do(t.Context(), fail, gofuncy.WithCircuitBreaker(cb)), "fail")
			time.Sleep(2 * cooldown)

			var panicErr *gofuncy.PanicError

			require.ErrorAs(t, gofuncy.Do(t.Context(), fail, append(tt.callOpts, gofuncy.WithCircuitBreaker(cb))...), &panicErr)

			// The next call probes again
			require.NoError(t, gofuncy.Do(t.Context(), func(context.Context) error {
				return nil
			}, gofuncy.WithCircuitBreaker(cb)))
		})
	}
}
