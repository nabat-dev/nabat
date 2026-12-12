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

	parent := context.Background()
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
	writeErr := errors.New("render failed")
	err := c.settleTea(parent, op, cancel, result, idleModel{}, &liveSink{w: failWriter{err: writeErr}, cancel: cancel}, writeErr)

	select {
	case <-cleaned:
	case <-time.After(2 * time.Second):
		t.Fatal("worker was not canceled")
	}
	require.EqualError(t, err, "kept")
	select {
	case got := <-second:
		require.EqualError(t, got, "kept")
	case <-time.After(2 * time.Second):
		t.Fatal("model waiter blocked")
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

func TestRepeatedRunsKeepCallerHealthy(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	app := MustNew("test", WithIO(io))
	var ids []string
	step := 0
	app.MustCommand("run", WithRun(func(c *Context) error {
		ids = append(ids, fmt.Sprintf("%p", c.Context()))
		step++
		switch step {
		case 2:
			return c.Spinner(func(context.Context, *Spinner) error {
				return errors.New("disk")
			}, WithTitle("Bad"))
		case 3:
			return c.Spinner(func(context.Context, *Spinner) error {
				return context.Canceled
			}, WithTitle("Stop"))
		default:
			return c.Spinner(func(context.Context, *Spinner) error { return nil }, WithTitle("Ok"))
		}
	}))
	require.NoError(t, Run(t, app, []string{"run"}))
	require.Error(t, Run(t, app, []string{"run"}))
	require.ErrorIs(t, Run(t, app, []string{"run"}), context.Canceled)
	require.NoError(t, Run(t, app, []string{"run"}))
	require.Len(t, ids, 4)
	assert.NotEqual(t, ids[0], ids[1])
	assert.NotEqual(t, ids[1], ids[2])
	assert.NotEqual(t, ids[2], ids[3])
	assert.NoError(t, t.Context().Err())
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

func TestFailedRowDoesNotChangeOutcome(t *testing.T) {
	t.Parallel()

	streams, _, stdout, stderr := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	err := c.Status(func(_ context.Context, st *Status) error {
		st.Row("disk").Set("full").Error()
		return nil
	}, WithTitle("Checking configuration"))
	require.NoError(t, err)
	assert.Empty(t, stdout.String())
	out := stderr.String()
	assert.Equal(t, 1, strings.Count(out, "Checking configuration"))
	assert.Contains(t, out, "full")
	assert.NotContains(t, out, "Failed")
}

func TestStatusFastTTYTitleOnce(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		io, _, stdout, stderr := testTTYIO()
		c := MustNew("test", WithIO(io)).NewBareContext()
		err := c.Status(func(context.Context, *Status) error {
			time.Sleep(10 * time.Millisecond)
			return nil
		}, WithTitle("Checking configuration"), WithDelay(time.Second))
		require.NoError(t, err)
		assert.Empty(t, stdout.String())
		out := stderr.String()
		assert.Contains(t, out, "✓")
		assert.Equal(t, 1, strings.Count(out, "Checking configuration"))
		assert.NotContains(t, out, "\r")
	})
}

func TestStatusTitlelessCancel(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		io, _, _, stderr := testTTYIO()
		c := MustNew("test", WithIO(io)).NewBareContext()
		err := c.Status(func(context.Context, *Status) error {
			return context.Canceled
		}, WithDelay(time.Hour))
		require.ErrorIs(t, err, context.Canceled)
		out := stderr.String()
		assert.Contains(t, out, "!")
		assert.Contains(t, out, "Canceled")
	})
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

func TestSpinnerNoColorKeepsRedraw(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	synctest.Test(t, func(t *testing.T) {
		io, _, _, stderr := testTTYIO()
		c := MustNew("test", WithIO(io)).NewBareContext()
		require.NoError(t, c.Spinner(func(_ context.Context, _ *Spinner) error {
			time.Sleep(50 * time.Millisecond)
			return nil
		}, WithTitle("Now"), WithDelay(0)))
		assert.Contains(t, stderr.String(), "\r")
	})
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
