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
	"sync"
	"time"

	"charm.land/bubbles/v2/spinner"

	"nabat.dev/theme"
)

// defaultSpinnerDelay is how long work runs before the spinner appears.
// Faster work prints one static line.
const defaultSpinnerDelay = 200 * time.Millisecond

// SpinnerType selects frames for [WithSpinnerType]. Use [SpinnerDots],
// [SpinnerLine], and the other Spinner* helpers. Callers do not import
// the spinner package.
type SpinnerType spinner.Spinner

// SpinnerLine returns the line preset (| / - \).
func SpinnerLine() SpinnerType { return SpinnerType(spinner.Line) }

// SpinnerDots returns the dot preset. It is the default for [Context.Spinner]
// and [Context.Status].
func SpinnerDots() SpinnerType { return SpinnerType(spinner.Dot) }

// SpinnerMiniDot returns the single-dot preset.
func SpinnerMiniDot() SpinnerType { return SpinnerType(spinner.MiniDot) }

// SpinnerJump returns the jumping-dot preset.
func SpinnerJump() SpinnerType { return SpinnerType(spinner.Jump) }

// SpinnerPoints returns the three-dot preset.
func SpinnerPoints() SpinnerType { return SpinnerType(spinner.Points) }

// SpinnerPulse returns the pulsing-block preset.
func SpinnerPulse() SpinnerType { return SpinnerType(spinner.Pulse) }

// SpinnerGlobe returns the globe preset.
func SpinnerGlobe() SpinnerType { return SpinnerType(spinner.Globe) }

// SpinnerMoon returns the moon preset.
func SpinnerMoon() SpinnerType { return SpinnerType(spinner.Moon) }

// SpinnerMonkey returns the monkey preset.
func SpinnerMonkey() SpinnerType { return SpinnerType(spinner.Monkey) }

// SpinnerMeter returns the meter preset.
func SpinnerMeter() SpinnerType { return SpinnerType(spinner.Meter) }

// SpinnerHamburger returns the hamburger preset.
func SpinnerHamburger() SpinnerType { return SpinnerType(spinner.Hamburger) }

// SpinnerEllipsis returns the ellipsis preset (., .., ...).
func SpinnerEllipsis() SpinnerType { return SpinnerType(spinner.Ellipsis) }

// SpinnerOption configures [Context.Spinner].
type SpinnerOption interface {
	applySpinner(*spinnerConfig) error
}

// StatusOption configures [Context.Status].
type StatusOption interface {
	applyStatus(*statusConfig) error
}

// ProgressOption configures [Context.Progress].
type ProgressOption interface {
	applyProgress(*progressConfig) error
}

// LiveOption configures [Context.Spinner], [Context.Status], and
// [Context.Progress]. [WithTitle], [WithSuccessMessage], and [WithDelay]
// return it.
type LiveOption interface {
	SpinnerOption
	StatusOption
	ProgressOption
}

// SpinnerStatusOption configures [Context.Spinner] and [Context.Status].
// [WithSpinnerType] and [WithSpinnerIcons] return it. Progress does not accept it.
type SpinnerStatusOption interface {
	SpinnerOption
	StatusOption
}

// sharedOption is the value behind [LiveOption] and [SpinnerStatusOption].
type sharedOption struct {
	spinnerFn  func(*spinnerConfig) error
	statusFn   func(*statusConfig) error
	progressFn func(*progressConfig) error
}

func (o sharedOption) applySpinner(c *spinnerConfig) error {
	if o.spinnerFn == nil {
		return nil
	}
	return o.spinnerFn(c)
}

func (o sharedOption) applyStatus(c *statusConfig) error {
	if o.statusFn == nil {
		return nil
	}
	return o.statusFn(c)
}

func (o sharedOption) applyProgress(c *progressConfig) error {
	if o.progressFn == nil {
		return nil
	}
	return o.progressFn(c)
}

// statusOnlyOption is a [StatusOption] that does not apply to a spinner.
type statusOnlyOption func(*statusConfig) error

func (f statusOnlyOption) applyStatus(c *statusConfig) error { return f(c) }

type spinnerConfig struct {
	title       string
	success     string
	spinnerType SpinnerType
	icons       Icons
	delay       time.Duration
	delaySet    bool
}

// WithDelay sets how long work runs before a live TTY display appears.
// The default is 200ms. Zero starts immediately. A negative delay is invalid.
// Work that finishes first prints one line and skips the live view.
//
// Example:
//
//	c.Spinner(fn, WithDelay(0))
func WithDelay(d time.Duration) LiveOption {
	apply := func() error {
		if d < 0 {
			return fmt.Errorf("nabat: WithDelay: delay must be >= 0")
		}
		return nil
	}
	return sharedOption{
		spinnerFn: func(c *spinnerConfig) error {
			if err := apply(); err != nil {
				return err
			}
			c.delay = d
			c.delaySet = true
			return nil
		},
		statusFn: func(c *statusConfig) error {
			if err := apply(); err != nil {
				return err
			}
			c.delay = d
			c.delaySet = true
			return nil
		},
		progressFn: func(c *progressConfig) error {
			if err := apply(); err != nil {
				return err
			}
			c.delay = d
			c.delaySet = true
			return nil
		},
	}
}

// WithSuccessMessage sets the line shown after success. Failure and
// cancellation keep the latest title.
func WithSuccessMessage(msg string) LiveOption {
	return sharedOption{
		spinnerFn:  func(c *spinnerConfig) error { c.success = msg; return nil },
		statusFn:   func(c *statusConfig) error { c.success = msg; return nil },
		progressFn: func(c *progressConfig) error { c.success = msg; return nil },
	}
}

// WithSpinnerType sets the animation. It works for [Context.Spinner] and
// [Context.Status].
//
// Example:
//
//	c.Spinner(fn, WithTitle("Deploying"), WithSpinnerType(SpinnerDots()))
//	c.Status(fn, WithTitle("Deploying"), WithSpinnerType(SpinnerDots()))
func WithSpinnerType(t SpinnerType) SpinnerStatusOption {
	return sharedOption{
		spinnerFn: func(c *spinnerConfig) error { c.spinnerType = t; return nil },
		statusFn:  func(c *statusConfig) error { c.spinnerType = t; return nil },
	}
}

// WithSpinnerIcons replaces the row icons. Empty fields keep the defaults
// ("✓", "✗", "!", "•"). It works for [Context.Spinner] and [Context.Status].
//
// Example:
//
//	c.Spinner(fn, WithSpinnerIcons(Icons{Success: "+", Error: "x"}))
func WithSpinnerIcons(icons Icons) SpinnerStatusOption {
	return sharedOption{
		spinnerFn: func(c *spinnerConfig) error { c.icons = icons; return nil },
		statusFn:  func(c *statusConfig) error { c.icons = icons; return nil },
	}
}

// Spinner is the handle passed into the [Context.Spinner] callback. Change the
// line with [Spinner.SetTitle]. For several rows, use [Context.Status].
type Spinner struct {
	mu     sync.Mutex
	text   string
	closed bool
	icons  Icons
	th     theme.ResolvedTheme
	start  time.Time
}

// SetTitle replaces the header. It is safe to call from other goroutines.
// The last write wins. A call after the callback returns does nothing.
func (s *Spinner) SetTitle(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.text = text
}

func (s *Spinner) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

func (s *Spinner) title() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text
}

func (s *Spinner) iconFor(kind resultKind) string {
	state := RowSuccess
	switch kind {
	case kindFailure:
		state = RowError
	case kindCancel:
		state = RowWarning
	}
	glyph := staticIcon(state, s.icons)
	switch state {
	case RowSuccess:
		return s.th.Style(theme.StatusSuccess).Render(glyph)
	case RowError:
		return s.th.Style(theme.StatusError).Render(glyph)
	case RowWarning:
		return s.th.Style(theme.StatusWarning).Render(glyph)
	default:
		return s.th.Style(theme.TextMuted).Render(glyph)
	}
}

// Spinner shows one animated line on stderr while fn runs. fn receives a child
// of [Context.Context] and starts right away. The animation waits [WithDelay]
// (default 200ms). Faster work prints one static line. Spinner returns only
// after fn returns. Without a TTY, the title prints once and fn runs with no
// animation. For several rows, use [Context.Status].
//
// Example:
//
//	return c.Spinner(func(ctx context.Context, sp *Spinner) error {
//	    sp.SetTitle("Uploading")
//	    return upload(ctx)
//	}, WithTitle("Deploy"))
func (c *Context) Spinner(fn func(context.Context, *Spinner) error, opts ...SpinnerOption) error {
	// Callback-first avoids a go1.27 printf-vet false positive when Context
	// also has generic methods (title string was treated as a format).

	cfg := &spinnerConfig{spinnerType: SpinnerDots()}
	var errs ConfigErrors
	for i, opt := range opts {
		if opt == nil {
			errs.AddErr(fmtErrInvalidOption("spinner option", i))
			continue
		}
		if err := opt.applySpinner(cfg); err != nil {
			errs.AddErr(err)
		}
	}
	if fn == nil {
		errs.AddErr(fmt.Errorf("%w: spinner callback is nil", ErrInvalidOption))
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

	delay := defaultSpinnerDelay
	if cfg.delaySet {
		delay = cfg.delay
	}

	handle := &Spinner{
		text:  cfg.title,
		icons: cfg.icons,
		th:    c.app.Theme(),
		start: time.Now(),
	}

	if !c.io.IsStderrTTY() {
		if cfg.title != "" {
			if _, titleErr := fmt.Fprintln(c.io.ErrOut, cfg.title); titleErr != nil {
				return titleErr
			}
		}
		fnErr := fn(ctx, handle)
		handle.close()
		return c.finishPlainSpinner(handle, cfg, parent, ctx, fnErr)
	}

	result := newOperationResult()
	go func() {
		fnErr := fn(ctx, handle)
		handle.close()
		result.complete(fnErr)
	}()
	return c.runTTYSpinner(handle, cfg, delay, parent, ctx, cancel, result)
}

func (c *Context) finishPlainSpinner(handle *Spinner, cfg *spinnerConfig, parent, op context.Context, fnErr error) error {
	parentErr, opErr := parent.Err(), op.Err()
	result, kind := classifyDisplay(fnErr, nil, parentErr, opErr)
	if kind == kindSuccess {
		if cfg.success != "" && cfg.success != cfg.title {
			if _, wErr := fmt.Fprintln(c.io.ErrOut, cfg.success); wErr != nil {
				result, _ = classifyDisplay(fnErr, wErr, parentErr, opErr)
			}
		}
		return result
	}
	if kind == kindCancel {
		line := cancelLabel(handle.title())
		if _, wErr := fmt.Fprintln(c.io.ErrOut, line); wErr != nil {
			result, _ = classifyDisplay(fnErr, wErr, parentErr, opErr)
			return result
		}
		c.noteDisplayedCancel(result)
	}
	return result
}

// runTTYSpinner rewrites one stderr line. It does not start a live program.
// Animation begins after the delay.
func (c *Context) runTTYSpinner(
	handle *Spinner,
	cfg *spinnerConfig,
	delay time.Duration,
	parent, op context.Context,
	cancel context.CancelFunc,
	result *operationResult,
) error {
	sink := &liveSink{w: c.io.RawErrOut(), cancel: cancel}
	sp := spinner.Spinner(cfg.spinnerType)
	frames := sp.Frames
	if len(frames) == 0 {
		frames = spinner.Dot.Frames
	}
	fps := sp.FPS
	if fps <= 0 {
		fps = 100 * time.Millisecond
	}

	titleStyle := handle.th.Style(theme.StatusInfo)
	activeStyle := handle.th.Style(theme.SpinnerActive)

	var (
		shown    bool
		frameIdx int
	)

	writeLive := func() error {
		prefix := activeStyle.Render(frames[frameIdx%len(frames)])
		title := sanitizeTTYText(handle.title())
		var err error
		if title != "" {
			_, err = fmt.Fprintf(sink, "\r\033[K%s %s", prefix, titleStyle.Render(title))
		} else {
			_, err = fmt.Fprintf(sink, "\r\033[K%s", prefix)
		}
		if err == nil {
			err = sink.Err()
		}
		return err
	}

	writeDone := func(kind resultKind, animated bool) error {
		icon := handle.iconFor(kind)
		title := sanitizeTTYText(handle.title())
		if kind == kindSuccess && cfg.success != "" {
			title = sanitizeTTYText(cfg.success)
		}
		if kind == kindCancel {
			title = cancelLabel(title)
		}
		var err error
		switch {
		case animated && title != "":
			_, err = fmt.Fprintf(sink, "\r\033[K%s %s\n", icon, titleStyle.Render(title))
		case animated:
			_, err = fmt.Fprintf(sink, "\r\033[K%s\n", icon)
		case title != "":
			// Fast path: static acknowledgment line, never animated.
			_, err = fmt.Fprintf(sink, "%s %s\n", icon, titleStyle.Render(title))
		default:
			_, err = fmt.Fprintf(sink, "%s\n", icon)
		}
		if err == nil {
			err = sink.Err()
		}
		return err
	}

	// finish reads both context errors before the deferred operation cancel.
	// A failed live write cancels the operation and skips any later line.
	finish := func(fnErr error, animated bool, liveErr error) error {
		parentErr, opErr := parent.Err(), op.Err()
		if liveErr != nil {
			classified, _ := classifyDisplay(fnErr, liveErr, parentErr, opErr)
			return classified
		}
		classified, kind := classifyDisplay(fnErr, nil, parentErr, opErr)
		wErr := writeDone(kind, animated)
		if wErr != nil {
			classified, _ = classifyDisplay(fnErr, wErr, parentErr, opErr)
			return classified
		}
		if kind == kindCancel {
			c.noteDisplayedCancel(classified)
		}
		return classified
	}

	join := func(animated bool, liveErr error) error {
		if liveErr != nil {
			cancel()
		}
		return finish(result.wait(), animated, liveErr)
	}

	var delayC <-chan time.Time
	var delayTimer *time.Timer
	if delay <= 0 {
		// Start animation on the first loop iteration.
		shown = true
		if err := writeLive(); err != nil {
			return join(false, err)
		}
	} else {
		delayTimer = time.NewTimer(delay)
		delayC = delayTimer.C
	}
	if delayTimer != nil {
		defer delayTimer.Stop()
	}

	ticker := time.NewTicker(fps)
	defer ticker.Stop()

	for {
		select {
		case <-result.done:
			return finish(result.err, shown, nil)
		case <-op.Done():
			return join(shown, nil)
		case <-delayC:
			delayC = nil
			if err, ok := result.tryReady(); ok {
				return finish(err, shown, nil)
			}
			if !shown {
				shown = true
				if err := writeLive(); err != nil {
					return join(false, err)
				}
			}
		case <-ticker.C:
			if !shown {
				continue
			}
			frameIdx++
			if err := writeLive(); err != nil {
				return join(shown, err)
			}
		}
	}
}
