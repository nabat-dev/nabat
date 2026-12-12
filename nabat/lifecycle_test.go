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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tea "charm.land/bubbletea/v2"
)

func TestOperationResultTwoWaiters(t *testing.T) {
	t.Parallel()

	result := newOperationResult()
	want := errors.New("upload failed")
	got := make(chan error, 2)
	go func() { got <- result.wait() }()
	go func() { got <- result.wait() }()

	select {
	case err := <-got:
		t.Fatalf("a waiter returned before completion: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	result.complete(want)

	for range 2 {
		select {
		case err := <-got:
			assert.Same(t, want, err)
		case <-time.After(2 * time.Second):
			t.Fatal("waiter blocked after completion")
		}
	}
	late := make(chan error, 1)
	go func() { late <- result.wait() }()
	select {
	case err := <-late:
		assert.Same(t, want, err)
	case <-time.After(2 * time.Second):
		t.Fatal("later waiter blocked")
	}
}

func TestSettleTeaJoinsEarlyExit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		sink   *liveSink
		runErr error
	}{
		{name: "renderer failure", sink: &liveSink{}, runErr: errors.New("render failed")},
		{name: "clean early return"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			parent := t.Context()
			op, cancel := context.WithCancel(parent)
			defer cancel()
			result := newOperationResult()
			cleaned := make(chan struct{})
			go func() {
				<-op.Done()
				close(cleaned)
				result.complete(errors.New("kept"))
			}()
			second := make(chan error, 1)
			go func() { second <- result.wait() }()

			streams, _, _, _ := testIO()
			c := MustNew("test", WithIO(streams)).NewBareContext()
			var sink *liveSink
			if tc.sink != nil {
				sink = &liveSink{w: failWriter{err: tc.runErr}, cancel: cancel}
				sink.err = tc.runErr
			}
			errc := make(chan error, 1)
			go func() {
				errc <- c.settleTea(parent, op, cancel, result, idleModel{}, sink, tc.runErr)
			}()

			var err error
			select {
			case err = <-errc:
			case <-time.After(2 * time.Second):
				cancel()
				t.Fatal("settleTea blocked before the worker finished")
			}
			select {
			case <-cleaned:
			default:
				t.Fatal("cleanup did not finish before settleTea returned")
			}
			require.EqualError(t, err, "kept")
			require.ErrorIs(t, op.Err(), context.Canceled)
			require.NoError(t, parent.Err())
			select {
			case got := <-second:
				require.EqualError(t, got, "kept")
			case <-time.After(2 * time.Second):
				t.Fatal("model waiter blocked")
			}
		})
	}
}

type idleModel struct{}

func (idleModel) Init() tea.Cmd                       { return nil }
func (idleModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return idleModel{}, nil }
func (idleModel) View() tea.View                      { return tea.NewView("") }

func TestPlainTitleWriteFailureSkipsWork(t *testing.T) {
	t.Parallel()

	writeErr := errors.New("stderr write failed")
	cases := []struct {
		name string
		call func(*Context, *int) error
	}{
		{name: "spinner", call: func(c *Context, calls *int) error {
			return c.Spinner(func(ctx context.Context, _ *Spinner) error {
				*calls++
				<-ctx.Done()
				return ctx.Err()
			}, WithTitle("Title"))
		}},
		{name: "progress", call: func(c *Context, calls *int) error {
			return c.Progress(2, func(ctx context.Context, _ *Progress) error {
				*calls++
				<-ctx.Done()
				return ctx.Err()
			}, WithTitle("Title"))
		}},
		{name: "status", call: func(c *Context, calls *int) error {
			return c.Status(func(ctx context.Context, _ *Status) error {
				*calls++
				<-ctx.Done()
				return ctx.Err()
			}, WithTitle("Title"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			ios := NewIO(&bytes.Buffer{}, &bytes.Buffer{}, failWriter{err: writeErr})
			c := MustNew("test", WithIO(ios)).NewBareContext()
			errc := make(chan error, 1)
			go func() { errc <- tc.call(c, &calls) }()
			select {
			case err := <-errc:
				require.ErrorIs(t, err, writeErr)
			case <-time.After(2 * time.Second):
				t.Fatal("display hung after a failed title write")
			}
			assert.Equal(t, 0, calls)
			assert.NoError(t, c.Context().Err())
		})
	}
}

func TestPlainTitlePrecedesWork(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		call func(*Context, *bytes.Buffer) error
	}{
		{name: "spinner", call: func(c *Context, stderr *bytes.Buffer) error {
			return c.Spinner(func(context.Context, *Spinner) error {
				assert.Contains(t, stderr.String(), "Building")
				return nil
			}, WithTitle("Building"))
		}},
		{name: "progress", call: func(c *Context, stderr *bytes.Buffer) error {
			return c.Progress(2, func(context.Context, *Progress) error {
				assert.Contains(t, stderr.String(), "Building")
				return nil
			}, WithTitle("Building"))
		}},
		{name: "status", call: func(c *Context, stderr *bytes.Buffer) error {
			return c.Status(func(context.Context, *Status) error {
				assert.Contains(t, stderr.String(), "Building")
				return nil
			}, WithTitle("Building"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			streams, _, stdout, stderr := testIO()
			c := MustNew("test", WithIO(streams)).NewBareContext()
			require.NoError(t, tc.call(c, stderr))
			assert.Empty(t, stdout.String())
			assert.Equal(t, "Building\n", stderr.String())
		})
	}
}

func TestNextDisplayDoesNotHideWrappedCancel(t *testing.T) {
	t.Parallel()

	io, _, _, stderr := testIO()
	app := MustNew("test", WithIO(io))
	app.MustCommand("run", WithRun(func(c *Context) error {
		if err := c.Spinner(func(context.Context, *Spinner) error {
			return context.Canceled
		}, WithTitle("First")); err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		return c.Progress(2, func(context.Context, *Progress) error {
			return fmt.Errorf("upload failed: %w", context.Canceled)
		}, WithTitle("Second"))
	}))
	err := Run(t, app, []string{"run"})
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "upload failed")
	assert.Contains(t, stderr.String(), "error:")
	assert.Contains(t, stderr.String(), "upload failed")
}

func TestDisplayedCancelSuppression(t *testing.T) {
	t.Parallel()

	saveErr := errors.New("failed to save checkpoint")
	cases := []struct {
		name    string
		wrap    func(error) error
		printed bool
	}{
		{name: "single wrap", wrap: func(err error) error { return fmt.Errorf("upload: %w", err) }, printed: false},
		{name: "wrapped join of cancels", wrap: func(err error) error {
			return fmt.Errorf("release: %w", errors.Join(err, context.Canceled))
		}, printed: true},
		{name: "cleanup failure after cancel", wrap: func(err error) error {
			return errors.Join(err, saveErr)
		}, printed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			io, _, _, stderr := testIO()
			app := MustNew("test", WithIO(io))
			app.MustCommand("run", WithRun(func(c *Context) error {
				err := c.Spinner(func(context.Context, *Spinner) error {
					return context.Canceled
				}, WithTitle("Copy"))
				if err == nil {
					return nil
				}
				return tc.wrap(err)
			}))
			err := Run(t, app, []string{"run"})
			require.Error(t, err)
			if tc.printed {
				assert.Contains(t, stderr.String(), "error:")
				return
			}
			assert.NotContains(t, stderr.String(), "error:")
		})
	}
}

type callerKey struct{}

func TestRepeatedRunsKeepCallerHealthy(t *testing.T) {
	t.Parallel()

	disk := errors.New("disk")
	streams, _, _, _ := testIO()
	app := MustNew("test", WithIO(streams))
	var want int
	var saw []int
	app.MustCommand("run", WithRun(func(c *Context) error {
		id, handlerOK := c.Context().Value(callerKey{}).(int)
		if !handlerOK || id != want {
			return fmt.Errorf("handler saw %v", c.Context().Value(callerKey{}))
		}
		return c.Spinner(func(ctx context.Context, _ *Spinner) error {
			got, callbackOK := ctx.Value(callerKey{}).(int)
			if !callbackOK || got != want {
				return fmt.Errorf("callback saw %v", ctx.Value(callerKey{}))
			}
			saw = append(saw, got)
			switch want {
			case 2:
				return disk
			case 3:
				return context.Canceled
			default:
				return nil
			}
		}, WithTitle("Ok"))
	}))

	steps := []struct {
		id   int
		want error
	}{
		{id: 1},
		{id: 2, want: disk},
		{id: 3, want: context.Canceled},
		{id: 4},
	}
	for _, step := range steps {
		want = step.id
		parent := context.WithValue(context.Background(), callerKey{}, step.id)
		err := app.RunArgs(parent, "run")
		if step.want == nil {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, step.want)
		}
		require.NoError(t, parent.Err())
	}
	assert.Equal(t, []int{1, 2, 3, 4}, saw)
}

func TestErrorHandlerSeesFinalErrorOnce(t *testing.T) {
	t.Parallel()

	io, _, _, stderr := testIO()
	var got []error
	app := MustNew("test", WithIO(io), WithErrorHandler(func(err error) {
		got = append(got, err)
	}))
	app.MustCommand("run", WithRun(func(c *Context) error {
		if err := c.Progress(1, func(context.Context, *Progress) error {
			return errors.New("disk")
		}); err != nil {
			return c.Spinner(func(context.Context, *Spinner) error { return err }, WithTitle("Again"))
		}
		return nil
	}))
	err := Run(t, app, []string{"run"})
	require.EqualError(t, err, "disk")
	require.Len(t, got, 1)
	assert.EqualError(t, got[0], "disk")
	assert.NotContains(t, stderr.String(), "error:")
}

func TestStatusHeaderPrecedence(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	app := MustNew("test", WithIO(io))
	c := app.NewBareContext()
	handle := &Status{headerTitle: "Checking configuration", icons: Icons{}}
	cfg := &statusConfig{title: "Checking configuration", success: "Ready"}
	model := c.newStatusProgram(handle, cfg, context.Background(), context.Background(), func() {}, newOperationResult())

	cases := []struct {
		name    string
		kind    resultKind
		prepare func()
		state   RowState
		text    string
	}{
		{name: "failure", kind: kindFailure, state: RowError, text: "Checking configuration"},
		{name: "failure without title", kind: kindFailure, prepare: func() { handle.headerTitle = "" }, state: RowError, text: "Failed"},
		{name: "cancel", kind: kindCancel, prepare: func() { handle.headerTitle = "Copy" }, state: RowWarning, text: "Canceled · Copy"},
		{name: "cancel without title", kind: kindCancel, prepare: func() { handle.headerTitle = "" }, state: RowWarning, text: "Canceled"},
		{name: "success message", kind: kindSuccess, prepare: func() { handle.headerTitle = "Checking configuration"; handle.completion = nil }, state: RowSuccess, text: "Ready"},
		{name: "explicit error hides success message", kind: kindSuccess, prepare: func() {
			handle.SetCompletion(RowError)
		}, state: RowError, text: "Checking configuration"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.prepare != nil {
				tc.prepare()
			}
			model.out = teaOutcome{kind: tc.kind, finished: true}
			view := model.View().Content
			state, msg := handle.headerDecision(tc.kind, cfg.success)
			assert.Equal(t, tc.state, state)
			assert.Equal(t, tc.text, msg)
			assert.Contains(t, view, tc.text)
			if tc.state == RowError {
				assert.NotContains(t, view, "Ready")
			}
		})
	}
}

func TestStatusPlainHonorsCompletion(t *testing.T) {
	t.Parallel()

	disk := errors.New("disk")
	ok := RowSuccess
	bad := RowError
	warn := RowWarning
	cases := []struct {
		name       string
		success    string
		fnErr      error
		completion *RowState
		failRow    bool
		ready      bool
		canceled   bool
	}{
		{name: "default success", success: "Ready", ready: true},
		{name: "explicit success", success: "Ready", completion: &ok, ready: true},
		{name: "explicit error", success: "Ready", completion: &bad},
		{name: "explicit warning", success: "Ready", completion: &warn},
		{name: "failed row", success: "Ready", failRow: true, ready: true},
		{name: "callback failure", success: "Ready", fnErr: disk, completion: &ok},
		{name: "cancellation", success: "Ready", fnErr: context.Canceled, completion: &ok, canceled: true},
		{name: "success matches title", success: "Checking"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			streams, _, stdout, stderr := testIO()
			c := MustNew("test", WithIO(streams)).NewBareContext()
			err := c.Status(func(_ context.Context, st *Status) error {
				row := st.Row("disk").Set("full")
				if tc.failRow {
					row.Error()
				}
				if tc.completion != nil {
					st.SetCompletion(*tc.completion)
				}
				return tc.fnErr
			}, WithTitle("Checking"), WithSuccessMessage(tc.success))
			if tc.fnErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.fnErr)
			}
			assert.Empty(t, stdout.String())
			out := stderr.String()
			assert.Equal(t, 1, strings.Count(out, "Checking"))
			assert.Contains(t, out, "full")
			assert.NotContains(t, out, "Failed")
			if tc.ready {
				assert.Equal(t, 1, strings.Count(out, "Ready"))
			} else {
				assert.NotContains(t, out, "Ready")
			}
			if tc.canceled {
				assert.Equal(t, 1, strings.Count(out, "Canceled"))
				require.ErrorIs(t, c.displayedCancel, context.Canceled)
			} else {
				assert.NotContains(t, out, "Canceled")
				assert.Nil(t, c.displayedCancel)
			}
		})
	}
}

func TestStatusFastTTY(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		title    string
		delay    time.Duration
		sleep    time.Duration
		err      error
		contains []string
		once     string
		noCR     bool
	}{
		{
			name:     "title once",
			title:    "Checking configuration",
			delay:    time.Second,
			sleep:    10 * time.Millisecond,
			contains: []string{"✓"},
			once:     "Checking configuration",
			noCR:     true,
		},
		{
			name:     "titleless cancel",
			delay:    time.Hour,
			err:      context.Canceled,
			contains: []string{"!", "Canceled"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				streams, _, stdout, stderr := testTTYIO()
				c := MustNew("test", WithIO(streams)).NewBareContext()
				opts := []StatusOption{WithDelay(tc.delay)}
				if tc.title != "" {
					opts = append(opts, WithTitle(tc.title))
				}
				err := c.Status(func(context.Context, *Status) error {
					if tc.sleep > 0 {
						time.Sleep(tc.sleep)
					}
					return tc.err
				}, opts...)
				if tc.err == nil {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, tc.err)
				}
				assert.Empty(t, stdout.String())
				out := stderr.String()
				for _, text := range tc.contains {
					assert.Contains(t, out, text)
				}
				if tc.once != "" {
					assert.Equal(t, 1, strings.Count(out, tc.once))
				}
				if tc.noCR {
					assert.NotContains(t, out, "\r")
				}
			})
		})
	}
}

func TestProgressSuccessLineFitsWidth(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	c := MustNew("test", WithIO(io)).NewBareContext()
	handle := &Progress{total: 4, current: 4, title: "Generating a very long release note title", frames: make(chan struct{}, 1)}
	model := newProgressModel(c, handle, &progressConfig{}, context.Background(), context.Background(), func() {}, newOperationResult())
	model.width = 32
	model.out = teaOutcome{kind: kindSuccess, finished: true}
	line := strings.TrimRight(model.renderFinal(), "\n")
	assert.LessOrEqual(t, ansi.StringWidth(line), 32)
	assert.Contains(t, line, "✓")
}

func TestProgressLiveHidesCounterButCancelKeepsCount(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	c := MustNew("test", WithIO(io)).NewBareContext()
	handle := &Progress{total: 4, current: 1, title: "Copy", frames: make(chan struct{}, 1)}
	cfg := &progressConfig{hideCounter: true}
	model := newProgressModel(c, handle, cfg, context.Background(), context.Background(), func() {}, newOperationResult())
	model.width = 40
	assert.NotContains(t, model.renderLive(), "1 / 4")
	model.out = teaOutcome{kind: kindCancel, finished: true}
	assert.Contains(t, model.renderFinal(), "1 / 4")
}

func TestLateStatusRowUpdateIsIgnored(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	c := MustNew("test", WithIO(io)).NewBareContext()
	var row *StatusRow
	err := c.Status(func(_ context.Context, st *Status) error {
		row = st.Row("a").Set("old")
		return nil
	}, WithTitle("Rows"))
	require.NoError(t, err)
	row.Set("new")
	assert.Equal(t, []string{"old"}, row.snapshot().cells)
}

func TestTTYHonorsColorPolicy(t *testing.T) {
	progress := func(c *Context) error {
		return c.Progress(4, func(_ context.Context, p *Progress) error {
			p.Set(4)
			return nil
		}, WithTitle("Copy"), WithDelay(time.Hour))
	}
	cases := []struct {
		name    string
		noColor bool
		bubble  bool
		texts   []string
		sgr     bool
		redraw  bool
		call    func(*Context) error
	}{
		{
			name:    "spinner without color",
			noColor: true,
			bubble:  true,
			texts:   []string{"Now"},
			redraw:  true,
			call: func(c *Context) error {
				return c.Spinner(func(_ context.Context, _ *Spinner) error {
					time.Sleep(50 * time.Millisecond)
					return nil
				}, WithTitle("Now"), WithDelay(0))
			},
		},
		{
			name:    "progress without color",
			noColor: true,
			texts:   []string{"Copy"},
			call:    progress,
		},
		{
			name:    "status without color",
			noColor: true,
			texts:   []string{"Checking", "ok"},
			call: func(c *Context) error {
				return c.Status(func(_ context.Context, st *Status) error {
					st.Row("disk").Set("ok").Success()
					return nil
				}, WithTitle("Checking"), WithDelay(time.Hour))
			},
		},
		{
			name:  "progress with color",
			texts: []string{"Copy"},
			sgr:   true,
			call:  progress,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.noColor {
				t.Setenv("NO_COLOR", "1")
			} else {
				t.Setenv("NO_COLOR", "")
				t.Setenv("CLICOLOR_FORCE", "1")
			}
			exercise := func(t *testing.T) {
				t.Helper()
				streams, _, stdout, stderr := testTTYIO()
				c := MustNew("test", WithIO(streams)).NewBareContext()
				require.NoError(t, tc.call(c))
				out := stderr.String()
				for _, text := range tc.texts {
					assert.Contains(t, out, text)
				}
				if tc.redraw {
					assert.Contains(t, out, "\r")
					assert.Contains(t, out, "\x1b[K")
				}
				assert.Equal(t, tc.sgr, hasSGR(out))
				assert.Empty(t, stdout.String())
			}
			if tc.bubble {
				synctest.Test(t, exercise)
				return
			}
			exercise(t)
		})
	}
}

func hasSGR(s string) bool {
	rest := s
	for {
		i := strings.Index(rest, "\x1b[")
		if i < 0 {
			return false
		}
		rest = rest[i+2:]
		for len(rest) > 0 && (rest[0] == ';' || (rest[0] >= '0' && rest[0] <= '9')) {
			rest = rest[1:]
		}
		if strings.HasPrefix(rest, "m") {
			return true
		}
	}
}

func TestLiveWriteFailureCancelsWork(t *testing.T) {
	t.Parallel()

	writeErr := errors.New("stderr write failed")
	type display func(*Context) error
	progress := func(c *Context) error {
		return c.Progress(4, func(ctx context.Context, _ *Progress) error {
			<-ctx.Done()
			return ctx.Err()
		}, WithTitle("Copy"), WithDelay(0))
	}
	status := func(c *Context) error {
		return c.Status(func(ctx context.Context, _ *Status) error {
			<-ctx.Done()
			return ctx.Err()
		}, WithTitle("Copy"), WithDelay(0))
	}
	spin := func(c *Context) error {
		return c.Spinner(func(ctx context.Context, _ *Spinner) error {
			<-ctx.Done()
			return ctx.Err()
		}, WithTitle("Copy"), WithDelay(0))
	}
	cases := []struct {
		name   string
		call   display
		writer io.Writer
		want   error
		once   *failOnceWriter
	}{
		{name: "progress write", call: progress, want: writeErr, once: &failOnceWriter{err: writeErr}},
		{name: "status write", call: status, want: writeErr, once: &failOnceWriter{err: writeErr}},
		{name: "spinner write", call: spin, want: writeErr, once: &failOnceWriter{err: writeErr}},
		{name: "progress short write", call: progress, want: io.ErrShortWrite, writer: shortWriter{}},
		{name: "status short write", call: status, want: io.ErrShortWrite, writer: shortWriter{}},
		{name: "spinner short write", call: spin, want: io.ErrShortWrite, writer: shortWriter{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			errOut := tc.writer
			if tc.once != nil {
				errOut = tc.once
			}
			ios := NewIO(&bytes.Buffer{}, &bytes.Buffer{}, errOut)
			ios.SetStderrTTY(true)
			c := MustNew("test", WithIO(ios)).NewBareContext()
			errc := make(chan error, 1)
			go func() { errc <- tc.call(c) }()
			select {
			case err := <-errc:
				require.ErrorIs(t, err, tc.want)
				if tc.once != nil {
					assert.Equal(t, 1, tc.once.calls)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("display hung after a failed live write")
			}
			assert.NoError(t, c.Context().Err())
		})
	}
}
