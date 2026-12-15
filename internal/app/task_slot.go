package app

import (
	"context"
	"runtime/debug"
	"sync"

	"github.com/meimingqi222/quick-cleaner/internal/core"
)

// taskSlot coordinates a cancellable asynchronous work stream on Root.
// Starting new work or cancelling increments generation atomically so stale
// background callbacks are dropped before mutating main-thread presentation state.
type taskSlot struct {
	mu     sync.Mutex
	gen    uint64
	ctx    context.Context
	cancel context.CancelFunc
}

// Begin cancels any prior work on this slot, advances the generation, and
// returns a fresh cancellable child context paired with its generation token.
func (s *taskSlot) Begin(parent context.Context) (context.Context, uint64) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	s.mu.Lock()
	prev := s.cancel
	s.gen++
	gen := s.gen
	s.ctx = ctx
	s.cancel = cancel
	s.mu.Unlock()
	if prev != nil {
		prev()
	}
	return ctx, gen
}

// Context returns the slot's active context and generation for work batches
// that share a single cancellation boundary until Begin or Cancel is called.
func (s *taskSlot) Context(parent context.Context) (context.Context, uint64) {
	if parent == nil {
		parent = context.Background()
	}
	s.mu.Lock()
	if s.ctx != nil && s.ctx.Err() == nil {
		ctx, gen := s.ctx, s.gen
		s.mu.Unlock()
		return ctx, gen
	}
	prev := s.cancel
	if s.gen == 0 {
		s.gen = 1
	}
	ctx, cancel := context.WithCancel(parent)
	s.ctx = ctx
	s.cancel = cancel
	gen := s.gen
	s.mu.Unlock()
	if prev != nil {
		prev()
	}
	return ctx, gen
}

// Cancel terminates the current context and invalidates its generation token.
func (s *taskSlot) Cancel() uint64 {
	s.mu.Lock()
	prev := s.cancel
	s.cancel = nil
	s.ctx = nil
	s.gen++
	gen := s.gen
	s.mu.Unlock()
	if prev != nil {
		prev()
	}
	return gen
}

// Current returns the latest generation token issued by this slot.
func (s *taskSlot) Current() uint64 {
	s.mu.Lock()
	gen := s.gen
	s.mu.Unlock()
	return gen
}

// IsCurrent reports whether gen still matches the slot's active generation.
func (s *taskSlot) IsCurrent(gen uint64) bool {
	s.mu.Lock()
	current := s.gen
	s.mu.Unlock()
	return gen == current
}

// Run cancels any earlier task on this slot and runs work off the main thread
// with panic recovery, applying its main-thread commit only if gen is still current.
func (s *taskSlot) Run(r *Root, label string, work func(context.Context) func(), onPanic func(any)) uint64 {
	ctx, gen := s.Begin(r.ctx)
	go func() {
		var apply func()
		var panicked any
		var stack []byte
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					panicked = rec
					stack = debug.Stack()
				}
			}()
			apply = work(ctx)
		}()
		if panicked != nil {
			core.LogPanic(label, panicked, stack)
		}
		r.publish(func() {
			if !s.IsCurrent(gen) {
				return
			}
			if panicked != nil {
				if onPanic != nil {
					onPanic(panicked)
				}
				return
			}
			if apply != nil {
				apply()
			}
		})
	}()
	return gen
}
