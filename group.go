package gofuncy

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/semaphore"

	"github.com/foomo/gofuncy/semconv"
	"github.com/foomo/gofuncy/semconv/gofuncyconv"
)

// Group manages a set of concurrently executing functions with shared
// lifecycle control.
type Group struct {
	ctx    context.Context //nolint:containedctx
	cancel context.CancelFunc
	o      options

	wg   sync.WaitGroup
	sem  chan struct{}
	once sync.Once

	mu   sync.Mutex
	errs []error
	err  error

	span  trace.Span
	start time.Time
}

// NewGroup creates a new Group with the given context and options.
// Use WithName to set a custom metric/tracing label; defaults to "noname".
func NewGroup(ctx context.Context, opts ...GroupOption) *Group {
	o := newGroupOptions(opts)
	if o.name == "" {
		o.name = NameNoName
	}

	g := &Group{
		ctx: ctx,
	}

	if o.failFast {
		g.ctx, g.cancel = context.WithCancel(ctx)
	}

	if o.limit > 0 {
		g.sem = make(chan struct{}, o.limit)
	}

	if o.tracing || o.durationHistogram {
		g.start = time.Now()
	}

	if o.tracing {
		startOpts := []trace.SpanStartOption{
			trace.WithAttributes(semconv.GroupName(o.name)),
		}

		if o.detachedTrace {
			if parentSpan := trace.SpanFromContext(ctx); parentSpan.SpanContext().IsValid() {
				startOpts = append(startOpts,
					trace.WithNewRoot(),
					trace.WithLinks(trace.Link{SpanContext: parentSpan.SpanContext()}),
				)
			}
		}

		recordSpawnEvent(ctx, &o, o.callerSkip+2)

		g.ctx, g.span = o.tracer().Start(g.ctx, "gofuncy.group", startOpts...) //nolint:spancheck
		o.detachedTrace = false
	}

	g.o = o

	return g
}

// Add spawns a goroutine to execute fn immediately. It blocks while the limits set by
// WithLimit and WithLimiter are reached.
// Per-function opts are applied on top of the group options: middlewares are appended,
// all other options override the group value.
// User middlewares and panic recovery are applied per fn.
// Errors are returned by Wait, so WithErrorHandler has no effect here.
// Use WithName to set a per-task label; defaults to the group name, or to
// "gofuncy.group.add" if the group has no name.
func (g *Group) Add(fn Func, opts ...GoOption) {
	o := g.o
	o.middlewares = slices.Clip(o.middlewares) // appending must not write to the group's slice

	for _, opt := range opts {
		if opt != nil {
			opt.applyGo(&o)
		}
	}

	if o.name == "" || o.name == NameNoName {
		o.name = "gofuncy.group.add"
	}

	run := withContextInjection(fn, o.name)
	run = buildChain(run, &o, "gofuncy.group.add", o.callerSkip+3)

	g.mu.Lock()
	idx := len(g.errs)
	g.errs = append(g.errs, nil)
	g.mu.Unlock()

	if err := g.acquire(o.limiter); err != nil {
		g.done(idx, err)
		return
	}

	g.wg.Go(func() {
		defer g.release(o.limiter)

		g.done(idx, run(g.ctx))
	})
}

// Wait blocks until all added functions complete and returns the joined errors.
// It is safe to call multiple times — the result is computed once.
func (g *Group) Wait() error {
	g.once.Do(func() {
		g.wg.Wait()

		hasErr := false

		if g.span != nil {
			g.span.SetAttributes(semconv.GroupSize(len(g.errs)))

			for _, e := range g.errs {
				if e != nil {
					hasErr = true

					g.span.RecordError(e)
				}
			}

			if hasErr {
				g.span.SetStatus(codes.Error, "group completed with errors")
			}

			g.span.End()
		}

		if g.o.durationHistogram {
			if !hasErr {
				for _, e := range g.errs {
					if e != nil {
						hasErr = true

						break
					}
				}
			}

			dur := time.Since(g.start).Truncate(time.Millisecond).Seconds()

			groupDuration, err := gofuncyconv.NewGroupsDuration(g.o.meter())
			if err != nil {
				otel.Handle(err)
			}

			groupDuration.Record(context.WithoutCancel(g.ctx), dur, g.o.name, hasErr)
		}

		if g.cancel != nil {
			g.cancel()
		}

		g.err = errors.Join(g.errs...)
	})

	return g.err
}

// acquire waits for a slot of the group limit and then of the limiter, if set. The
// shared limiter comes last, so its slots are not held while waiting for the group.
func (g *Group) acquire(limiter *semaphore.Weighted) error {
	if g.sem != nil {
		select {
		case g.sem <- struct{}{}:
		case <-g.ctx.Done():
			return g.ctx.Err()
		}
	}

	if limiter != nil {
		if err := limiter.Acquire(g.ctx, 1); err != nil {
			if g.sem != nil {
				<-g.sem
			}

			return err
		}
	}

	return nil
}

// release frees the slots taken by acquire.
func (g *Group) release(limiter *semaphore.Weighted) {
	if limiter != nil {
		limiter.Release(1)
	}

	if g.sem != nil {
		<-g.sem
	}
}

// done stores the result of the function at idx and cancels a fail-fast group on error.
func (g *Group) done(idx int, err error) {
	g.mu.Lock()
	g.errs[idx] = err
	g.mu.Unlock()

	if err != nil && g.cancel != nil {
		g.cancel()
	}
}
