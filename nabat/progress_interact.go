// Copyright 2026 The Nabat Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package nabat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	tea "charm.land/bubbletea/v2"
)

// Interact suspends the progress bar, runs fn with a scoped context, and
// restores the same bar. ctx must be the progress operation context or a
// descendant. The returned error is the callback error, a terminal handoff
// error, or a cancellation. It is never a skip signal.
func (p *Progress) Interact(ctx context.Context, fn func(ui *Context) error) error {
	if fn == nil {
		return fmt.Errorf("%w: interaction callback is nil", ErrInvalidOption)
	}
	if p == nil || p.state == nil || ctx == nil {
		return fmt.Errorf("%w: invalid progress handle or interaction context", ErrInvalidOption)
	}
	state := p.state
	if err := ctx.Err(); err != nil {
		return err
	}
	if ctx.Done() == nil || ctx.Value(progressContextKey{}) != state {
		return fmt.Errorf("%w: interaction requires the progress context", ErrInvalidOption)
	}
	if err := state.op.Err(); err != nil {
		return err
	}
	q := &progressInteraction{ctx: ctx, step: p.step, fn: fn}
	event := &progressEvent{question: q, done: make(chan struct{})}
	state.mu.Lock()
	if state.closed || state.stopped || state.interaction != nil ||
		(p.step != nil && (p.step.finished || p.step.skipped)) {
		state.mu.Unlock()
		return fmt.Errorf("%w: progress interaction is unavailable", ErrInvalidOption)
	}
	state.interaction = q
	lead := state.enqueueLocked(event)
	state.mu.Unlock()
	if lead {
		state.drainPlain()
	}
	<-event.done
	return event.err
}

// InteractAs runs fn and returns its typed result. On any error, including a
// callback error after a value was produced, the result is the zero value of T.
func (p *Progress) InteractAs[T any](ctx context.Context, fn func(ui *Context) (T, error)) (T, error) {
	var zero T
	if fn == nil {
		return zero, fmt.Errorf("%w: interaction callback is nil", ErrInvalidOption)
	}
	var value T
	err := p.Interact(ctx, func(ui *Context) error {
		var err error
		value, err = fn(ui)
		return err
	})
	if err != nil {
		return zero, err
	}
	return value, nil
}

func (q *progressInteraction) invoke(state *progressState) error {
	if err := state.questionStartErr(q); err != nil {
		return err
	}
	questionCtx, cancel := context.WithCancel(q.ctx)
	defer cancel()
	stop := context.AfterFunc(state.op, cancel)
	defer stop()
	c := state.owner
	ui := &Context{
		ctx:             questionCtx,
		app:             c.app,
		cmd:             c.cmd,
		io:              c.io,
		cancelCommand:   func() { c.requestInterrupt(state.cancel) },
		logger:          c.logger,
		dir:             c.dir,
		interactive:     c.interactive,
		args:            slices.Clone(c.args),
		passthroughArgs: slices.Clone(c.passthroughArgs),
		hasPassthrough:  c.hasPassthrough,
		values:          maps.Clone(c.values),
		set:             maps.Clone(c.set),
	}
	if err := state.op.Err(); err != nil {
		return err
	}
	if err := questionCtx.Err(); err != nil {
		return err
	}
	if err := q.fn(ui); err != nil {
		return err
	}
	return questionCtx.Err()
}

// progressExec runs one question while Bubble Tea has released the terminal.
// Run returns nil so a callback error does not hide a later restore error.
type progressExec struct {
	state *progressState
	event *progressEvent
}

var _ tea.ExecCommand = (*progressExec)(nil)

func (*progressExec) SetStdin(io.Reader)  {}
func (*progressExec) SetStdout(io.Writer) {}
func (*progressExec) SetStderr(io.Writer) {}

func (e *progressExec) Run() error {
	q := e.event.question
	q.ran = true
	q.callbackErr = q.invoke(e.state)
	return nil
}

// progressContextKey identifies the operation context passed to a callback.
// Questions accept that context or one derived from it.
type progressContextKey struct{}

// progressInteraction is one suspended question. The typed result stays in
// [Progress.InteractAs]; this record only carries the untyped callback.
type progressInteraction struct {
	ctx         context.Context
	step        *progressStepState
	fn          func(ui *Context) error
	ran         bool
	callbackErr error
	terminalErr error
}

func (state *progressState) questionStartErr(q *progressInteraction) error {
	if q == nil {
		return fmt.Errorf("%w: invalid progress handle or interaction context", ErrInvalidOption)
	}
	// Prefer the caller's cancellation. The expired-handle error is only
	// for a question whose step or operation is already gone.
	if err := state.op.Err(); err != nil {
		return err
	}
	if err := q.ctx.Err(); err != nil {
		return err
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closed || state.stopped || state.interaction != q ||
		(q.step != nil && (q.step.finished || q.step.skipped)) {
		return fmt.Errorf("%w: expired progress interaction", ErrInvalidOption)
	}
	return nil
}

func (state *progressState) questionPending() bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.interaction != nil {
		return true
	}
	return len(state.pending) > 0 && state.pending[0].question != nil
}

func abandonedQuestionErr(q *progressInteraction, runErr error) error {
	if q == nil {
		return runErr
	}
	if !q.ran {
		// Run never started, so this is a release or an early exit, not a
		// callback failure. Prefer the request's own cancellation.
		if q.ctx != nil && q.ctx.Err() != nil {
			return q.ctx.Err()
		}
		if runErr != nil {
			return runErr
		}
		return fmt.Errorf("%w: progress interaction is unavailable", ErrInvalidOption)
	}
	var terminal error
	if q.terminalErr != nil {
		terminal = fmt.Errorf("restoring terminal: %w", q.terminalErr)
	}
	// The callback ran. Report its error with any restore or renderer error.
	err := errors.Join(q.callbackErr, terminal, runErr)
	if err != nil {
		return err
	}
	if q.ctx != nil {
		return q.ctx.Err()
	}
	return nil
}

func interactionResult(q *progressInteraction, terminalErr error) error {
	if !q.ran && terminalErr != nil {
		return fmt.Errorf("releasing terminal: %w", terminalErr)
	}
	if q.ran && terminalErr != nil && q.callbackErr != nil {
		return errors.Join(q.callbackErr, fmt.Errorf("restoring terminal: %w", terminalErr))
	}
	if q.ran && terminalErr != nil {
		return fmt.Errorf("restoring terminal: %w", terminalErr)
	}
	if q.callbackErr != nil {
		return q.callbackErr
	}
	if err := q.ctx.Err(); err != nil {
		return err
	}
	return nil
}
