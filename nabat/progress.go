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
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode"

	"charm.land/bubbles/v2/progress"
	"github.com/charmbracelet/x/ansi"

	"nabat.dev/theme"
)

// Fill presets for [WithProgressFillCharacters]. The values match the renderer
// defaults, and the type is rune, so callers do not import that package.
//
//   - [ProgressFillHalfBlock]: left half block (▌)
//   - [ProgressFillFullBlock]: full block (█)
//   - [ProgressEmptyLight]: light shade (░)
const (
	ProgressFillHalfBlock = progress.DefaultFullCharHalfBlock
	ProgressFillFullBlock = progress.DefaultFullCharFullBlock
	ProgressEmptyLight    = progress.DefaultEmptyCharBlock
)

// progressConfig is the resolved configuration for one [Context.Progress] call.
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

// WithProgressWidth caps the live bar at w columns. The bar is never wider
// than the terminal. w must be greater than zero.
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

// WithProgressPercentage shows a rounded whole percent instead of current / total.
// It conflicts with [WithoutProgressCounter].
func WithProgressPercentage() ProgressOption {
	return progressOnlyOption(func(c *progressConfig) error {
		c.percentage = true
		return nil
	})
}

// WithoutProgressCounter hides the live indicator. The cancellation line still
// prints current / total, unless [WithProgressPercentage] is also set, which
// is rejected.
func WithoutProgressCounter() ProgressOption {
	return progressOnlyOption(func(c *progressConfig) error {
		c.hideCounter = true
		return nil
	})
}

// WithProgressFillCharacters sets the fill and track runes. Each must be
// printable and one cell wide. Prefer [ProgressFillHalfBlock],
// [ProgressFillFullBlock], and [ProgressEmptyLight].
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

// Progress is the handle passed into the [Context.Progress] callback. Its
// methods are safe to call from other goroutines. Hitting total does not end
// the callback, and later updates are ignored.
type Progress struct {
	mu      sync.Mutex
	total   int
	current int
	title   string
	detail  string
	closed  bool
	frames  chan struct{}
}

// Increment adds one completed step.
func (p *Progress) Increment() { p.Add(1) }

// Add applies a signed delta and clamps the count to [0, total].
func (p *Progress) Add(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.setLocked(p.current + n)
	p.signalLocked()
}

// Set stores an absolute count, clamped to [0, total].
func (p *Progress) Set(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.setLocked(n)
	p.signalLocked()
}

// SetTitle replaces the header title.
func (p *Progress) SetTitle(title string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.title = title
	p.signalLocked()
}

// SetDetail sets the optional muted line under the bar. An empty string
// removes that row.
func (p *Progress) SetDetail(detail string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.detail = detail
	p.signalLocked()
}

func (p *Progress) setLocked(n int) {
	if n < 0 {
		n = 0
	}
	if n > p.total {
		n = p.total
	}
	p.current = n
}

func (p *Progress) signalLocked() {
	if p.closed || p.frames == nil {
		return
	}
	select {
	case p.frames <- struct{}{}:
	default:
	}
}

func (p *Progress) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	if p.frames != nil {
		close(p.frames)
	}
}

type progressSnap struct {
	current int
	total   int
	title   string
	detail  string
}

func (p *Progress) snapshot() progressSnap {
	p.mu.Lock()
	defer p.mu.Unlock()
	return progressSnap{
		current: p.current,
		total:   p.total,
		title:   p.title,
		detail:  p.detail,
	}
}

func roundedPercent(current, total int) int {
	if total <= 0 {
		return 0
	}
	return int(math.Round(float64(current) / float64(total) * 100))
}

func countLabel(current, total int) string {
	return fmt.Sprintf("%d / %d", current, total)
}

func percentLabel(current, total int) string {
	return fmt.Sprintf("%d%%", roundedPercent(current, total))
}

// Progress shows a bar on stderr while fn runs. total must be greater than
// zero. fn receives a child of [Context.Context] and starts right away. On a
// TTY the bar waits [WithDelay] (default 200ms). Otherwise the title prints
// once, then one last line.
//
// Example:
//
//	return c.Progress(len(names), func(ctx context.Context, p *Progress) error {
//	    for _, name := range names {
//	        if err := ctx.Err(); err != nil {
//	            return err
//	        }
//	        p.SetDetail(name)
//	        if err := process(ctx, name); err != nil {
//	            return err
//	        }
//	        p.Increment()
//	    }
//	    return nil
//	}, WithTitle("Processing files"))
func (c *Context) Progress(total int, fn func(context.Context, *Progress) error, opts ...ProgressOption) error {
	cfg := &progressConfig{}
	var errs ConfigErrors
	if total <= 0 {
		errs.AddErr(fmt.Errorf("nabat: Progress: total must be > 0, got %d", total))
	}
	for i, opt := range opts {
		if opt == nil {
			errs.AddErr(fmtErrInvalidOption("progress option", i))
			continue
		}
		if err := opt.applyProgress(cfg); err != nil {
			errs.AddErr(err)
		}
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

	parent, ctx, cancel, err := c.startOperation()
	if err != nil {
		return err
	}
	defer cancel()
	c.clearDisplayedCancel()

	handle := &Progress{
		total: total,
		title: cfg.title,
	}
	delay := defaultSpinnerDelay
	if cfg.delaySet {
		delay = cfg.delay
	}

	if !c.io.IsStderrTTY() {
		if cfg.title != "" {
			if _, titleErr := fmt.Fprintln(c.io.ErrOut, cfg.title); titleErr != nil {
				return titleErr
			}
		}
		fnErr := fn(ctx, handle)
		handle.close()
		return c.writeProgressResult(handle, cfg, parent, ctx, cancel, nil, fnErr, false)
	}

	handle.frames = make(chan struct{}, 1)
	result := newOperationResult()
	go func() {
		fnErr := fn(ctx, handle)
		handle.close()
		result.complete(fnErr)
	}()

	fnErr, ready := waitLive(ctx, result, delay)
	if ready {
		return c.writeProgressResult(handle, cfg, parent, ctx, cancel, result, fnErr, true)
	}
	model := newProgressModel(c, handle, cfg, parent, ctx, cancel, result)
	final, sink, runErr := c.runTea(cancel, model)
	return c.settleTea(parent, ctx, cancel, result, final, sink, runErr)
}

func waitLive(ctx context.Context, result *operationResult, delay time.Duration) (error, bool) {
	if delay <= 0 {
		return result.tryReady()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-result.done:
		return result.err, true
	case <-ctx.Done():
		return result.wait(), true
	case <-timer.C:
		if err, ok := result.tryReady(); ok {
			return err, true
		}
		return nil, false
	}
}

func (c *Context) writeProgressResult(handle *Progress, cfg *progressConfig, parent, op context.Context, cancel context.CancelFunc, result *operationResult, fnErr error, tty bool) error {
	parentErr, opErr := parent.Err(), op.Err()
	classified, kind := classifyDisplay(fnErr, nil, parentErr, opErr)
	var wErr error
	var wrote bool
	if tty {
		model := newProgressModel(c, handle, cfg, parent, op, cancel, result)
		model.out.kind = kind
		model.out.finished = true
		view := model.renderFinal()
		if strings.TrimSpace(view) != "" {
			sink := &liveSink{w: c.io.RawErrOut(), cancel: cancel}
			wErr = c.writeAdapted(sink, "", view)
			wrote = wErr == nil
		}
	} else {
		line := plainProgressLine(handle, cfg, kind)
		if line != "" {
			_, wErr = fmt.Fprintln(c.io.ErrOut, line)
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

func plainProgressLine(handle *Progress, cfg *progressConfig, kind resultKind) string {
	snap := handle.snapshot()
	switch kind {
	case kindSuccess:
		if cfg.success != "" && cfg.success != cfg.title {
			return cfg.success
		}
		if snap.title != "" && snap.title != cfg.title {
			return snap.title
		}
		if cfg.title == "" && cfg.success == "" {
			return countLabel(snap.current, snap.total)
		}
		return ""
	case kindCancel:
		return "Canceled · " + countLabel(snap.current, snap.total)
	default:
		return countLabel(snap.current, snap.total)
	}
}

func buildProgressModel(c *Context, cfg *progressConfig, width int) progress.Model {
	if width < 1 {
		width = 1
	}
	rt := c.app.Theme()
	opts := []progress.Option{
		progress.WithWidth(width),
		progress.WithoutPercentage(),
		progress.WithColors(rt.Style(theme.AccentPrimary).GetForeground()),
	}
	if cfg.fillSet {
		opts = append(opts, progress.WithFillCharacters(cfg.fillFull, cfg.fillEmpty))
	}
	model := progress.New(opts...)
	model.EmptyColor = rt.Style(theme.TextMuted).GetForeground()
	return model
}
