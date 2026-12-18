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
	"strings"
	"time"
	"unicode"

	"charm.land/bubbles/v2/progress"
	"github.com/charmbracelet/x/ansi"

	tea "charm.land/bubbletea/v2"
)

// Fill characters for [WithProgressFillCharacters].
// They match the renderer defaults, so callers can use the runes directly.
//
//   - [ProgressFillHalfBlock] is the left half block (▌).
//   - [ProgressFillFullBlock] is the full block (█).
//   - [ProgressEmptyLight] is the light shade (░).
const (
	ProgressFillHalfBlock = progress.DefaultFullCharHalfBlock
	ProgressFillFullBlock = progress.DefaultFullCharFullBlock
	ProgressEmptyLight    = progress.DefaultEmptyCharBlock
)

// Progress is the handle passed to a progress callback.
// [Progress.SetTitle], [Progress.SetDetail], [Progress.Skip],
// [Progress.Interact], and [Progress.InteractAs] are safe to call
// from other goroutines.
// Manual counting uses the [ProgressCounter] from [Context.Progress].
// Updates after the callback returns are ignored.
type Progress struct {
	state *progressState
	step  *progressStepState // nil for manual work
}

// ProgressCounter moves the count for one [Context.Progress] call.
// Its methods are safe to call from other goroutines.
// Reaching total does not stop the callback.
// Calls after the callback returns do nothing.
type ProgressCounter struct {
	state *progressState
}

// Increment moves the position forward by one, up to total.
//
// Example:
//
//	counter.Increment()
func (counter *ProgressCounter) Increment() { counter.Add(1) }

// Add moves the position by n.
// A negative n moves backward. The result stays between 0 and total.
//
// Example:
//
//	counter.Add(len(batch))
func (counter *ProgressCounter) Add(n int) {
	if counter == nil || counter.state == nil {
		return
	}
	counter.state.add(n)
}

// Set moves the position to n.
// Values below 0 become 0, and values above total become total.
//
// Example:
//
//	counter.Set(done)
func (counter *ProgressCounter) Set(n int) {
	if counter == nil || counter.state == nil {
		return
	}
	counter.state.set(n)
}

// SetTitle replaces the title shown with the bar.
// A call after the callback returns does nothing.
// On an automatic step, a call after that step finishes does nothing.
//
// Example:
//
//	p.SetTitle("Copying files")
func (p *Progress) SetTitle(title string) {
	p.mutate(func(state *progressState) { state.title = title })
}

// SetDetail sets the muted line under the bar.
// An empty detail removes that line.
//
// Example:
//
//	p.SetDetail(path)
func (p *Progress) SetDetail(detail string) {
	p.mutate(func(state *progressState) { state.detail = detail })
}

// Skip counts one unit as skipped and prints reason.
// The position advances by one, up to total.
// Skip does not end the callback. Return nil after a skip when that
// step should count as finished.
// An empty reason is printed as "skipped".
// A second call on the same automatic step does nothing.
// Calls after the operation finishes do nothing.
// While a question is on screen, the line waits and Skip returns.
//
// Example:
//
//	p.Skip("cached")
//	return nil
func (p *Progress) Skip(reason string) {
	if p == nil || p.state == nil {
		return
	}
	state := p.state
	state.mu.Lock()
	// Ignore a late call. An automatic step counts once, so a second
	// skip would add another unit.
	if state.closed || state.stopped || state.op.Err() != nil ||
		(p.step != nil && (p.step.finished || p.step.skipped)) {
		state.mu.Unlock()
		return
	}
	if p.step != nil {
		p.step.skipped = true
	}
	// Skip does not go through setLocked. It is not completed work, and it
	// must not look like a rewind when the counter is already full.
	state.skipped++
	if state.current < state.total {
		state.current++
	}
	event := &progressEvent{reason: reason, done: make(chan struct{})}
	// The question callback is the goroutine that would wait. Queue the
	// skip behind that question and return, or the reader deadlocks itself.
	behindQuestion := state.interaction != nil
	lead := state.enqueueLocked(event)
	state.mu.Unlock()
	if lead {
		state.drainPlain()
	}
	if !behindQuestion {
		<-event.done
	}
}

// Progress shows one bar on stderr while fn runs.
// total must be greater than zero.
// fn receives a child of [Context.Context], the handle, and the counter.
// Work starts immediately. On a terminal the bar waits for [WithDelay]
// (200ms unless set otherwise). Without a terminal, the title prints once,
// then each skip line, then one summary line.
// Reaching total does not stop fn.
// Returning nil does not fill the counter.
//
// Example:
//
//	return c.Progress(len(names), func(
//		ctx context.Context,
//		p *Progress,
//		counter *ProgressCounter,
//	) error {
//		for _, name := range names {
//			if err := ctx.Err(); err != nil {
//				return err
//			}
//			p.SetDetail(name)
//			if err := process(ctx, name); err != nil {
//				return err
//			}
//			counter.Increment()
//		}
//		return nil
//	}, WithTitle("Processing files"))
func (c *Context) Progress(total int, fn func(ctx context.Context, p *Progress, counter *ProgressCounter) error, opts ...ProgressOption) error {
	var run func(ctx context.Context, state *progressState) error
	if fn != nil {
		run = func(ctx context.Context, state *progressState) error {
			p := &Progress{state: state}
			counter := &ProgressCounter{state: state}
			return fn(ctx, p, counter)
		}
	}
	return c.runProgress(total, run, false, opts...)
}

// ProgressEach shows one bar and calls fn once per step, in order.
// A nil or empty slice draws nothing.
// Bad options still return an error, and a canceled parent is still returned.
// The step value is the slice element itself.
// A nil error from fn counts one unit.
// [Progress.Skip] counts that unit instead, so return nil after a skip.
//
// Example:
//
//	return c.ProgressEach(files, func(
//		ctx context.Context,
//		p *Progress,
//		file string,
//	) error {
//		p.SetDetail(file)
//		return process(ctx, file)
//	}, WithTitle("Processing files"))
func (c *Context) ProgressEach[T any](steps []T, fn func(ctx context.Context, p *Progress, step T) error, opts ...ProgressOption) error {
	total := len(steps)
	var run func(ctx context.Context, state *progressState) error
	if fn != nil {
		run = func(ctx context.Context, state *progressState) error {
			for _, step := range steps {
				if err := ctx.Err(); err != nil {
					return err
				}
				active := &progressStepState{}
				p := &Progress{state: state, step: active}
				err := fn(ctx, p, step)
				if stepErr := state.finishStep(ctx, active, err); stepErr != nil {
					return stepErr
				}
			}
			return nil
		}
	}
	// Options are still checked when the slice is empty. A bad option or a
	// canceled parent has to be reported before the call returns nothing.
	return c.runProgress(total, run, total == 0, opts...)
}

// progressConfig is the resolved configuration for one progress operation.
type progressConfig struct {
	title       string
	success     string
	delay       time.Duration
	delaySet    bool
	width       int
	widthSet    bool
	percentage  bool
	hideCounter bool
	fillSet     bool
	fillFull    rune
	fillEmpty   rune
}

// WithProgressWidth limits the live bar to w columns.
// The bar stays within the terminal width. w must be greater than zero.
//
// Example:
//
//	c.Progress(len(files), fn, WithProgressWidth(40))
func WithProgressWidth(w int) ProgressOption {
	return progressOnlyOption(func(c *progressConfig) error {
		if w <= 0 {
			return fmt.Errorf("nabat: WithProgressWidth: w must be > 0, got %d", w)
		}
		c.width = w
		c.widthSet = true
		return nil
	})
}

// WithProgressPercentage shows a rounded whole percent
// instead of current / total.
// It cannot be combined with [WithoutProgressCounter].
//
// Example:
//
//	c.Progress(10, fn, WithProgressPercentage())
func WithProgressPercentage() ProgressOption {
	return progressOnlyOption(func(c *progressConfig) error {
		c.percentage = true
		return nil
	})
}

// WithoutProgressCounter hides the live count.
// Cancellation still prints current / total.
// Combining this option with [WithProgressPercentage] is an error.
//
// Example:
//
//	c.Progress(10, fn, WithoutProgressCounter())
func WithoutProgressCounter() ProgressOption {
	return progressOnlyOption(func(c *progressConfig) error {
		c.hideCounter = true
		return nil
	})
}

// WithProgressFillCharacters sets the filled and empty bar runes.
// Each rune must be printable and one cell wide.
// [ProgressFillHalfBlock], [ProgressFillFullBlock], and
// [ProgressEmptyLight] are the usual choices.
//
// Example:
//
//	WithProgressFillCharacters(ProgressFillFullBlock, ProgressEmptyLight)
func WithProgressFillCharacters(full, empty rune) ProgressOption {
	return progressOnlyOption(func(c *progressConfig) error {
		if err := validateFillRune("full", full); err != nil {
			return err
		}
		if err := validateFillRune("empty", empty); err != nil {
			return err
		}
		c.fillSet = true
		c.fillFull = full
		c.fillEmpty = empty
		return nil
	})
}

func validateFillRune(name string, r rune) error {
	if !unicode.IsPrint(r) || ansi.StringWidth(string(r)) != 1 {
		return fmt.Errorf("nabat: WithProgressFillCharacters: %s rune must be a printable single-cell character", name)
	}
	return nil
}

type progressOnlyOption func(*progressConfig) error

func (f progressOnlyOption) applyProgress(c *progressConfig) error { return f(c) }

// errProgressRenderer is returned when the live renderer stops before it has
// classified the operation. Bubble Tea does not always report a cause.
var errProgressRenderer = errors.New("nabat: progress renderer exited before completion")

func (c *Context) runProgress(total int, fn func(ctx context.Context, state *progressState) error, allowEmpty bool, opts ...ProgressOption) error {
	cfg := &progressConfig{}
	var errs ConfigErrors
	for i, opt := range opts {
		if opt == nil {
			// A nil option keeps its index, so the error names that argument.
			errs.AddErr(fmtErrInvalidOption("progress option", i))
			continue
		}
		errs.AddErr(opt.applyProgress(cfg))
	}
	if total < 0 || (total == 0 && !allowEmpty) {
		errs.AddErr(fmt.Errorf("nabat: Progress: total must be > 0, got %d", total))
	}
	if fn == nil {
		errs.AddErr(fmt.Errorf("%w: progress callback is nil", ErrInvalidOption))
	}
	if cfg.percentage && cfg.hideCounter {
		errs.AddErr(fmt.Errorf("nabat: Progress: WithProgressPercentage conflicts with WithoutProgressCounter"))
	}
	if errs.HasIssues() {
		return &errs
	}
	// A valid empty slice still reports a canceled parent, and draws nothing.
	if total == 0 {
		return c.Context().Err()
	}
	parent, child, cancel, err := c.startOperation()
	if err != nil {
		return err
	}
	defer cancel()
	c.clearDisplayedCancel()

	state := &progressState{
		total:      total,
		title:      cfg.title,
		frames:     make(chan struct{}, 1),
		owner:      c,
		cfg:        cfg,
		parent:     parent,
		cancel:     cancel,
		result:     newOperationResult(),
		tty:        c.io.IsStderrTTY(),
		directSink: &liveSink{cancel: cancel},
	}
	if state.tty {
		// Raw stderr keeps cursor controls. The color profile is applied
		// per write so those controls are not stripped with the color.
		state.directSink.w = c.io.RawErrOut()
	} else {
		state.directSink.w = c.io.ErrOut
	}
	state.op = context.WithValue(child, progressContextKey{}, state)
	work := func() {
		fnErr := fn(state.op, state)
		// Close before publishing the result. A waiter that sees the result
		// can still drain events that were accepted before the close.
		state.close()
		state.result.complete(fnErr)
	}
	if !state.tty {
		if cfg.title != "" {
			if writeErr := state.writePlain(cfg.title); writeErr != nil {
				return writeErr
			}
		}
		work()
		state.waitDrained()
		return c.writeProgressResult(state, state.result.wait())
	}
	delay := defaultSpinnerDelay
	if cfg.delaySet {
		delay = cfg.delay
	}
	go work()
	return c.driveProgress(state, delay)
}

func (c *Context) driveProgress(state *progressState, delay time.Duration) error {
	var timer *time.Timer
	var timerC <-chan time.Time
	eligible := delay <= 0
	if delay > 0 {
		timer = time.NewTimer(delay)
		timerC = timer.C
		defer timer.Stop()
	}
	opC := state.op.Done()
	canceling := false
	for {
		head := state.queueHead()
		if head.event != nil {
			// Before the bar exists, a question or skip runs here. Starting
			// the renderer first would flash an empty bar over the prompt.
			state.dispatchDirect(head.event)
			continue
		}
		if head.closed {
			return c.writeProgressResult(state, state.result.wait())
		}
		if eligible && !canceling {
			started, err := c.startLive(state)
			if started {
				return err
			}
			// Something arrived between the check and Run. Deliver it
			// instead of painting.
			continue
		}
		select {
		case <-state.frames:
		case <-state.result.done:
		case <-opC:
			// Nil the fired arms. Leaving them ready spins this loop.
			canceling = true
			opC = nil
			timerC = nil
		case <-timerC:
			eligible = true
			timerC = nil
		}
	}
}

func (c *Context) startLive(state *progressState) (bool, error) {
	head := state.queueHead()
	if head.event != nil || head.closed {
		return false, nil
	}
	model := newProgressModel(state)
	final, sink, runErr := c.runTea(state.cancel, model, model.configure)
	return true, c.finishLive(state, model, final, sink, runErr)
}

func (c *Context) finishLive(state *progressState, model *progressModel, final tea.Model, sink *liveSink, runErr error) error {
	var got teaOutcome
	if oc, ok := final.(interface{ outcome() teaOutcome }); ok {
		got = oc.outcome()
	}
	if !got.finished {
		// Tea can return without a final frame and without an error.
		// Name that case so it is not reported as success.
		if runErr == nil && (sink == nil || sink.Err() == nil) {
			runErr = errProgressRenderer
		}
		state.abandonLive(model, sink, runErr)
	}
	return c.settleTea(state.parent, state.op, state.cancel, state.result, final, sink, runErr)
}

func (state *progressState) writePlain(line string) error {
	if _, err := fmt.Fprintln(state.directSink, line); err != nil {
		return err
	}
	return state.directSink.Err()
}

func (state *progressState) writeSkip(reason string) error {
	plain, styled := state.skipText(reason, state.displayWidth())
	if !state.tty {
		return state.writePlain(plain)
	}
	return state.owner.writeAdapted(state.directSink, "", styled+"\n")
}

func (c *Context) writeProgressResult(state *progressState, fnErr error) error {
	parentErr, opErr := state.parent.Err(), state.op.Err()
	state.mu.Lock()
	termErr := state.terminalErr
	state.mu.Unlock()
	classified, kind := classifyDisplay(fnErr, termErr, parentErr, opErr)
	// A broken writer already failed the operation. Do not send it a
	// success line as well.
	if termErr != nil {
		return classified
	}
	var wErr error
	var wrote bool
	if state.tty {
		model := newProgressModel(state)
		model.out.kind = kind
		model.out.finished = true
		view := model.renderFinal()
		if strings.TrimSpace(view) != "" {
			wErr = c.writeAdapted(state.directSink, "", view)
			wrote = wErr == nil
		}
	} else {
		line := plainProgressLine(state, kind)
		if line != "" {
			wErr = state.writePlain(line)
			wrote = wErr == nil
		}
	}
	if wErr != nil {
		classified, _ = classifyDisplay(fnErr, wErr, parentErr, opErr)
		return classified
	}
	if kind == kindCancel && wrote {
		c.noteDisplayedCancel(classified)
	}
	return classified
}
