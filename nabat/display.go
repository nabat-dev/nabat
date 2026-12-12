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
	"io"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	tea "charm.land/bubbletea/v2"
)

// resultKind is how a display presents the callback outcome.
type resultKind int

const (
	kindSuccess resultKind = iota
	kindFailure
	kindCancel
)

type leafKind int

const (
	leafNone leafKind = iota
	leafCancel
	leafDeadline
	leafOther
)

// walkCause visits each leaf once. A real failure mixed into a join stays
// visible. [errors.Is] runs on leaves only, not on every wrap along the way.
func walkCause(err error) leafKind {
	if err == nil {
		return leafNone
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		parts := multi.Unwrap()
		if len(parts) == 0 {
			return leafOther
		}
		kind := walkCause(parts[0])
		for _, part := range parts[1:] {
			kind = mergeLeaf(kind, walkCause(part))
		}
		return kind
	}
	if single, ok := err.(interface{ Unwrap() error }); ok {
		next := single.Unwrap()
		if next == nil {
			return leafOther
		}
		return walkCause(next)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return leafDeadline
	case errors.Is(err, context.Canceled):
		return leafCancel
	default:
		return leafOther
	}
}

func mergeLeaf(a, b leafKind) leafKind {
	if a == leafNone {
		return b
	}
	if b == leafNone || a == b {
		return a
	}
	return leafOther
}

// inspectCancel reports a cancellation-only error, and whether it is the
// cancel line already shown, or one wrap of that line. A join is printed.
func inspectCancel(err, displayed error) (only, same bool) {
	only = walkCause(err) == leafCancel
	if !only || displayed == nil || !singleCause(err) {
		return only, false
	}
	return only, errors.Is(err, displayed)
}

// singleCause is false when a join has more than one error. One error inside
// a join can still match the cancel line we showed.
func singleCause(err error) bool {
	for err != nil {
		multi, ok := err.(interface{ Unwrap() []error })
		if !ok {
			return true
		}
		parts := multi.Unwrap()
		if len(parts) != 1 || parts[0] == nil {
			return false
		}
		err = parts[0]
	}
	return false
}

// classifyDisplay picks the error to return. parentErr and operationErr must
// be read before the deferred cancel. Compare them with == only because
// context.Err returns those two sentinels.
func classifyDisplay(fnErr, writeErr, parentErr, operationErr error) (error, resultKind) { //nolint:staticcheck // callers need the kind beside the error
	cause := walkCause(fnErr)
	// context.Err returns the sentinel itself. A wrap is a callback failure.
	parentDeadline := parentErr == context.DeadlineExceeded || operationErr == context.DeadlineExceeded //nolint:errorlint // sentinel from context.Err
	opCanceled := parentErr == context.Canceled || operationErr == context.Canceled                     //nolint:errorlint // sentinel from context.Err

	if fnErr != nil && cause == leafOther {
		return fnErr, kindFailure
	}
	if fnErr != nil && cause == leafDeadline && !parentDeadline {
		return fnErr, kindFailure
	}
	if writeErr != nil {
		return writeErr, kindFailure
	}
	if parentDeadline {
		if cause == leafDeadline {
			return fnErr, kindFailure
		}
		return context.DeadlineExceeded, kindFailure
	}
	if opCanceled {
		if cause == leafCancel {
			return fnErr, kindCancel
		}
		return context.Canceled, kindCancel
	}
	if fnErr == context.Canceled { //nolint:errorlint // a wrap is a normal failure when both contexts are healthy
		return context.Canceled, kindCancel
	}
	if fnErr != nil {
		return fnErr, kindFailure
	}
	return nil, kindSuccess
}

func (c *Context) startOperation() (parent, ctx context.Context, cancel context.CancelFunc, err error) {
	parent = c.Context()
	if parentErr := parent.Err(); parentErr != nil {
		return parent, nil, nil, parentErr
	}
	ctx, cancel = context.WithCancel(parent)
	return parent, ctx, cancel, nil
}

func (c *Context) noteDisplayedCancel(err error) {
	if c == nil || err == nil {
		return
	}
	c.displayedCancel = err
}

func (c *Context) requestInterrupt(cancelOperation context.CancelFunc) {
	if c != nil && c.cancelCommand != nil {
		c.cancelCommand()
		return
	}
	if cancelOperation != nil {
		cancelOperation()
	}
}

func displayedCancel(cmd *cobra.Command) error {
	if cmd == nil || cmd.Context() == nil {
		return nil
	}
	state, ok := cmd.Context().Value(runStateKey{}).(*runState)
	if !ok || state == nil || state.ctx == nil {
		return nil
	}
	return state.ctx.displayedCancel
}

// errBox is a one-value mailbox so the display and its model share one join.
type errBox struct {
	ch  chan error
	mu  sync.Mutex
	got bool
	err error
}

func newErrBox() *errBox {
	return &errBox{ch: make(chan error, 1)}
}

func (b *errBox) deliver(err error) {
	b.mu.Lock()
	b.got = true
	b.err = err
	b.mu.Unlock()
	b.ch <- err
}

func (b *errBox) wait() error {
	b.mu.Lock()
	if b.got {
		err := b.err
		b.mu.Unlock()
		return err
	}
	b.mu.Unlock()
	return <-b.ch
}

func (b *errBox) tryReady() (error, bool) {
	select {
	case err := <-b.ch:
		return err, true
	default:
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.got {
			return b.err, true
		}
		return nil, false
	}
}

// liveSink records the first failed or short write and cancels the operation.
// Write does not wait for the callback.
type liveSink struct {
	w      io.Writer
	cancel context.CancelFunc

	mu   sync.Mutex
	err  error
	once sync.Once
}

func (s *liveSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	latched := s.err
	s.mu.Unlock()
	if latched != nil {
		return 0, latched
	}

	n, err := s.w.Write(p)
	if err != nil || (len(p) > 0 && n < len(p)) {
		rec := err
		if rec == nil {
			rec = io.ErrShortWrite
		}
		s.once.Do(func() {
			s.mu.Lock()
			if s.err == nil {
				s.err = rec
			}
			s.mu.Unlock()
			if s.cancel != nil {
				s.cancel()
			}
		})
	}
	return n, err
}

func (s *liveSink) Err() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// liveFile keeps the terminal interface Bubble Tea and color detection use.
// A plain writer stays a plain writer: it does not gain Fd.
type liveFile struct {
	*liveSink
	file term.File
}

func (f *liveFile) Read(p []byte) (int, error) { return f.file.Read(p) }
func (f *liveFile) Close() error               { return f.file.Close() }
func (f *liveFile) Fd() uintptr                { return f.file.Fd() }

func wrapLiveOutput(w io.Writer, cancel context.CancelFunc) (io.Writer, *liveSink) {
	sink := &liveSink{w: w, cancel: cancel}
	if f, ok := w.(term.File); ok {
		return &liveFile{liveSink: sink, file: f}, sink
	}
	return sink, sink
}

// teaOutcome is the classified result captured before tea.Quit.
type teaOutcome struct {
	result    error
	kind      resultKind
	fnErr     error
	parentErr error
	opErr     error
	finished  bool
}

// runTea starts one live session. Do not pass tea.WithContext: canceling it
// skips the final frame. Classify first, then tea.Quit, so that frame flushes.
func (c *Context) runTea(cancel context.CancelFunc, model tea.Model) (tea.Model, *liveSink, error) {
	out, sink := wrapLiveOutput(c.io.RawErrOut(), cancel)
	stop := listenTerm(func() { c.requestInterrupt(cancel) })
	defer stop()
	final, err := tea.NewProgram(model,
		tea.WithInput(c.io.RawIn()),
		tea.WithOutput(out),
		tea.WithoutSignalHandler(),
	).Run()
	return final, sink, err
}

func (c *Context) settleTea(parent, op context.Context, cancel context.CancelFunc, box *errBox, final tea.Model, sink *liveSink, runErr error) error {
	var got teaOutcome
	if oc, ok := final.(interface{ outcome() teaOutcome }); ok {
		got = oc.outcome()
	}
	if !got.finished {
		if runErr != nil || sink.Err() != nil {
			cancel()
		}
		fnErr := box.wait()
		writeErr := sink.Err()
		if writeErr == nil {
			writeErr = runErr
		}
		result, kind := classifyDisplay(fnErr, writeErr, parent.Err(), op.Err())
		if kind == kindCancel && writeErr == nil {
			c.noteDisplayedCancel(result)
		}
		return result
	}
	writeErr := sink.Err()
	if writeErr == nil && runErr != nil {
		writeErr = runErr
	}
	if writeErr != nil {
		result, _ := classifyDisplay(got.fnErr, writeErr, got.parentErr, got.opErr)
		return result
	}
	if got.kind == kindCancel {
		c.noteDisplayedCancel(got.result)
	}
	return got.result
}

func fitHeader(title, indicator string, width int) string {
	if indicator == "" {
		return truncateCells(title, width)
	}
	if width <= 0 {
		return title + " " + indicator
	}
	indW := ansi.StringWidth(indicator)
	if indW >= width {
		return truncateCells(indicator, width)
	}
	titleW := width - indW - 1
	if titleW < 1 {
		return truncateCells(indicator, width)
	}
	shown := truncateCells(title, titleW)
	pad := width - ansi.StringWidth(shown) - indW
	return shown + repeatSpace(max(pad, 1)) + indicator
}

func truncateCells(s string, width int) string {
	if width <= 0 || s == "" || ansi.StringWidth(s) <= width {
		return s
	}
	if width == 1 {
		return "…"
	}
	return ansi.Truncate(s, width, "…")
}

func repeatSpace(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat(" ", n)
}

func cancelLabel(title string) string {
	title = sanitizeTTYText(title)
	if title == "" {
		return "Canceled"
	}
	return "Canceled · " + title
}
