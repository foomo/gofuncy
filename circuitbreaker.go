package gofuncy

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/foomo/gofuncy/semconv/gofuncyconv"
)

// ErrCircuitOpen is returned when the circuit breaker is open and not
// accepting requests.
var ErrCircuitOpen = errors.New("circuit breaker is open")

// CircuitBreakerOption configures circuit breaker behavior.
type CircuitBreakerOption func(*circuitBreakerConfig)

// circuitBreakerConfig holds the settings applied by [CircuitBreakerOption] values.
type circuitBreakerConfig struct {
	threshold     int
	cooldown      time.Duration
	failureIf     func(error) bool // nil selects defaultCircuitBreakerFailureIf
	onStateChange func(from, to CircuitState)
}

// CircuitState represents the current state of a circuit breaker.
type CircuitState int

const (
	// CircuitClosed is the normal operating state where requests pass through.
	CircuitClosed CircuitState = iota
	// CircuitOpen is the state where requests are rejected immediately.
	CircuitOpen
	// CircuitHalfOpen is the state where a single probe request is allowed.
	CircuitHalfOpen
)

// String implements fmt.Stringer for CircuitState.
func (s CircuitState) String() string {
	switch s {
	case CircuitClosed:
		return "closed"
	case CircuitOpen:
		return "open"
	case CircuitHalfOpen:
		return "half-open"
	default:
		return fmt.Sprintf("unknown(%d)", int(s))
	}
}

// CircuitBreaker holds the state for a circuit breaker instance. It is safe for
// concurrent use and should be shared across all calls to the same dependency.
type CircuitBreaker struct {
	mu           sync.Mutex
	state        CircuitState
	failures     int
	lastFailedAt time.Time
	generation   uint64 // incremented on every state change
	cfg          circuitBreakerConfig
}

// NewCircuitBreaker creates a new CircuitBreaker with the given options.
func NewCircuitBreaker(opts ...CircuitBreakerOption) *CircuitBreaker {
	cb := &CircuitBreaker{
		cfg: circuitBreakerConfig{
			threshold: 5,
			cooldown:  30 * time.Second,
		},
	}

	for _, opt := range opts {
		opt(&cb.cfg)
	}

	return cb
}

// middleware returns a Middleware that implements the circuit breaker pattern.
func (cb *CircuitBreaker) middleware(m metric.Meter, name string) Middleware {
	rejected, err := gofuncyconv.NewGoroutinesRejected(m)
	if err != nil {
		otel.Handle(err)
	}

	return func(fn Func) Func {
		return func(ctx context.Context) error {
			var (
				generation uint64
				notify     func(CircuitState, CircuitState)
				from       CircuitState
			)

			cb.mu.Lock()

			switch cb.state {
			case CircuitOpen:
				if time.Since(cb.lastFailedAt) < cb.cfg.cooldown {
					cb.mu.Unlock()

					rejected.Add(ctx, 1, name)

					return ErrCircuitOpen
				}
				// Cooldown elapsed — transition to half-open for a probe
				notify, from = cb.transition(CircuitHalfOpen)
				generation = cb.generation
				cb.mu.Unlock()

			case CircuitHalfOpen:
				// Another probe is already in flight; reject
				cb.mu.Unlock()

				rejected.Add(ctx, 1, name)

				return ErrCircuitOpen

			default: // CircuitClosed
				generation = cb.generation
				cb.mu.Unlock()
			}

			// A panic in fn or a callback must not leave the circuit half-open.
			completed := false

			defer func() {
				if !completed {
					cb.record(generation, false, false)
				}
			}()

			if notify != nil {
				notify(from, CircuitHalfOpen)
			}

			err := fn(ctx)
			failed := err != nil && cb.isFailure(ctx, err)
			completed = true

			cb.record(generation, failed, err == nil)

			return err
		}
	}
}

// record applies the result of a call that was admitted in the given generation.
// A call that neither failed nor succeeded ended with an ignored error or a panic.
// Results from an earlier generation are stale and do not affect the state.
func (cb *CircuitBreaker) record(generation uint64, failed, succeeded bool) {
	cb.mu.Lock()

	if generation != cb.generation {
		cb.mu.Unlock()
		return
	}

	to := cb.state

	switch {
	case failed:
		cb.failures++
		cb.lastFailedAt = time.Now()

		if cb.state == CircuitHalfOpen || cb.failures >= cb.cfg.threshold {
			to = CircuitOpen
		}
	case succeeded:
		cb.failures = 0
		to = CircuitClosed
	case cb.state == CircuitHalfOpen:
		// The probe is inconclusive. The cooldown has already
		// elapsed, so the next call probes again.
		to = CircuitOpen
	}

	if to == cb.state {
		cb.mu.Unlock()
		return
	}

	notify, from := cb.transition(to)
	cb.mu.Unlock()

	if notify != nil {
		notify(from, to)
	}
}

// isFailure reports whether err counts as a failure of the protected dependency.
func (cb *CircuitBreaker) isFailure(ctx context.Context, err error) bool {
	if cb.cfg.failureIf != nil {
		return cb.cfg.failureIf(err)
	}

	return defaultCircuitBreakerFailureIf(ctx, err)
}

// transition sets the new state and returns the callback to invoke after
// the mutex is released (if any). Must be called while cb.mu is held.
func (cb *CircuitBreaker) transition(to CircuitState) (func(CircuitState, CircuitState), CircuitState) {
	prev := cb.state
	cb.state = to
	cb.generation++

	if cb.cfg.onStateChange != nil && prev != to {
		return cb.cfg.onStateChange, prev
	}

	return nil, prev
}

// CircuitBreakerThreshold sets the number of consecutive failures before the
// circuit opens. Defaults to 5.
func CircuitBreakerThreshold(n int) CircuitBreakerOption {
	return func(c *circuitBreakerConfig) {
		c.threshold = n
	}
}

// CircuitBreakerCooldown sets the duration the circuit stays open before
// allowing a probe request. Defaults to 30s.
func CircuitBreakerCooldown(d time.Duration) CircuitBreakerOption {
	return func(c *circuitBreakerConfig) {
		c.cooldown = d
	}
}

// CircuitBreakerIf sets a custom function to determine whether an error counts
// as a failure. By default, all errors count except context.Canceled, panics, and
// context.DeadlineExceeded when the caller's own context has ended. A timeout from
// WithTimeout or from within the function therefore counts.
// Errors that do not count neither reset the failure count nor close the circuit.
func CircuitBreakerIf(fn func(error) bool) CircuitBreakerOption {
	return func(c *circuitBreakerConfig) {
		c.failureIf = fn
	}
}

// CircuitBreakerOnStateChange sets a callback invoked when the circuit
// transitions between states.
func CircuitBreakerOnStateChange(fn func(from, to CircuitState)) CircuitBreakerOption {
	return func(c *circuitBreakerConfig) {
		c.onStateChange = fn
	}
}

// defaultCircuitBreakerFailureIf counts all errors except cancellations, panics,
// and timeouts caused by the caller's context. ctx is the caller's context, which
// is still active when only a per-call timeout has expired.
func defaultCircuitBreakerFailureIf(ctx context.Context, err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}

	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
		return false
	}

	var panicErr *PanicError

	return !errors.As(err, &panicErr)
}
