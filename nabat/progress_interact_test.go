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
	"strings"
	"testing"
	"time"

	"charm.land/huh/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type choiceModule struct {
	Name     string
	Proposed string
}

func TestProgressInteractAs(t *testing.T) {
	t.Parallel()

	streams, _, _, _ := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	err := c.Progress(1, func(ctx context.Context, p *Progress, counter *ProgressCounter) error {
		_, nilErr := p.InteractAs[string](ctx, nil)
		require.ErrorIs(t, nilErr, ErrInvalidOption)
		require.ErrorIs(t, p.Interact(ctx, nil), ErrInvalidOption)

		got, askErr := p.InteractAs(ctx, func(*Context) (string, error) {
			return "Skip", nil
		})
		require.NoError(t, askErr)
		assert.Equal(t, "Skip", got)
		assert.Equal(t, 0, p.snapshot().skipped)

		got, askErr = p.InteractAs(ctx, func(*Context) (string, error) {
			return "Skip", errors.New("prompt failed")
		})
		require.EqualError(t, askErr, "prompt failed")
		assert.Empty(t, got)
		assert.Equal(t, 0, p.snapshot().skipped)

		mod, modErr := p.InteractAs(ctx, func(*Context) (choiceModule, error) {
			return choiceModule{}, errors.New("nope")
		})
		require.EqualError(t, modErr, "nope")
		assert.Equal(t, choiceModule{}, mod)

		counter.Increment()
		return nil
	})
	require.NoError(t, err)
}

func TestProgressInteractionContext(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ctx  func(op context.Context) context.Context
		want error
	}{
		{name: "nil", ctx: func(context.Context) context.Context { return nil }, want: ErrInvalidOption},
		{name: "background", ctx: func(context.Context) context.Context { return context.Background() }, want: ErrInvalidOption},
		{name: "canceled detached", ctx: func(context.Context) context.Context {
			detached, cancel := context.WithCancel(context.Background())
			cancel()
			return detached
		}, want: context.Canceled},
		{name: "canceled child", ctx: func(op context.Context) context.Context {
			child, cancel := context.WithCancel(op)
			cancel()
			return child
		}, want: context.Canceled},
	}
	streams, _, _, _ := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	err := c.Progress(1, func(ctx context.Context, p *Progress, _ *ProgressCounter) error {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				called := false
				// The row builds a rejected context. nil and detached values are the cases.
				got := p.Interact(tc.ctx(ctx), func(*Context) error { called = true; return nil })
				require.ErrorIs(t, got, tc.want)
				assert.False(t, called)
			})
		}
		return nil
	})
	require.NoError(t, err)
}

func TestProgressInteractionUsesScope(t *testing.T) {
	t.Parallel()

	streams, _, _, _ := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	err := c.Progress(1, func(ctx context.Context, p *Progress, _ *ProgressCounter) error {
		return p.Interact(ctx, func(ui *Context) error {
			assert.Equal(t, c.Dir(), ui.Dir())
			assert.NotNil(t, ui.IO())
			return nil
		})
	})
	require.NoError(t, err)
}

func TestProgressInteractionDeadline(t *testing.T) {
	t.Parallel()

	streams, _, _, _ := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	err := c.Progress(1, func(ctx context.Context, p *Progress, _ *ProgressCounter) error {
		before := p.snapshot()
		questionCtx, cancel := context.WithTimeout(ctx, time.Millisecond)
		defer cancel()
		got, askErr := p.InteractAs(questionCtx, func(ui *Context) (string, error) {
			<-ui.Done()
			return "minor", ui.Err()
		})
		require.ErrorIs(t, askErr, context.DeadlineExceeded)
		assert.Empty(t, got)
		assert.Equal(t, before.current, p.snapshot().current)
		assert.Equal(t, before.detail, p.snapshot().detail)

		got, askErr = p.InteractAs(ctx, func(*Context) (string, error) {
			return "patch", nil
		})
		require.NoError(t, askErr)
		assert.Equal(t, "patch", got)
		return nil
	})
	require.NoError(t, err)
}

func TestProgressInteractionExclusive(t *testing.T) {
	t.Parallel()

	streams, _, _, _ := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	err := c.Progress(1, func(ctx context.Context, p *Progress, _ *ProgressCounter) error {
		nested := p.Interact(ctx, func(*Context) error {
			return p.Interact(ctx, func(*Context) error { return nil })
		})
		require.ErrorIs(t, nested, ErrInvalidOption)

		entered := make(chan struct{})
		release := make(chan struct{})
		other := make(chan error, 1)
		go func() {
			<-entered
			other <- p.Interact(ctx, func(*Context) error { return nil })
			close(release)
		}()
		require.NoError(t, p.Interact(ctx, func(*Context) error {
			close(entered)
			<-release
			return nil
		}))
		require.ErrorIs(t, <-other, ErrInvalidOption)
		return nil
	})
	require.NoError(t, err)
}

func TestProgressExecFailures(t *testing.T) {
	t.Parallel()

	releaseErr := errors.New("release")
	restoreErr := errors.New("restore")
	callbackErr := errors.New("callback")
	cases := []struct {
		name     string
		ran      bool
		callback error
		terminal error
		want     []error
		exclude  []error
		text     string
	}{
		{name: "release before run", terminal: releaseErr, want: []error{releaseErr}, text: "releasing terminal"},
		{name: "restore after run", ran: true, terminal: restoreErr, want: []error{restoreErr}, text: "restoring terminal"},
		{name: "callback only", ran: true, callback: callbackErr, want: []error{callbackErr}, exclude: []error{restoreErr}, text: "callback"},
		{name: "callback and restore", ran: true, callback: callbackErr, terminal: restoreErr, want: []error{callbackErr, restoreErr}, text: "restoring terminal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			q := &progressInteraction{ctx: context.Background(), ran: tc.ran, callbackErr: tc.callback}
			got := interactionResult(q, tc.terminal)
			for _, want := range tc.want {
				assert.ErrorIs(t, got, want)
			}
			for _, excluded := range tc.exclude {
				assert.NotErrorIs(t, got, excluded)
			}
			assert.ErrorContains(t, got, tc.text)
			assert.Equal(t, tc.ran, q.ran)
		})
	}
}

func TestProgressExecRun(t *testing.T) {
	t.Parallel()

	streams, _, _, _ := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	_, model := newTestProgress(c, 1, 0, "Build", nil)
	state := model.state
	callbackErr := errors.New("callback")
	q := &progressInteraction{
		ctx: state.op,
		fn:  func(*Context) error { return callbackErr },
	}
	event := &progressEvent{question: q, done: make(chan struct{})}
	state.interaction = q
	exec := &progressExec{state: state, event: event}
	require.NoError(t, exec.Run())
	assert.True(t, q.ran)
	assert.ErrorIs(t, q.callbackErr, callbackErr)
}

func TestProgressAccessiblePrompt(t *testing.T) {
	streams := NewIO(strings.NewReader("2\n"), &bytes.Buffer{}, &bytes.Buffer{})
	streams.SetStdinTTY(true)
	streams.SetStdoutTTY(true)
	c := MustNew("test", WithIO(streams)).NewBareContext()
	var got string
	err := c.Progress(1, func(ctx context.Context, p *Progress, _ *ProgressCounter) error {
		choice, askErr := p.InteractAs(ctx, func(ui *Context) (string, error) {
			return ui.Select("binding", []string{"patch", "minor", "major"}, "patch")
		})
		got = choice
		return askErr
	}, WithTitle("Select versions"))
	require.NoError(t, err)
	assert.Equal(t, "minor", got)

	timeoutStreams := NewIO(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	timeoutStreams.SetStdinTTY(true)
	timeoutStreams.SetStdoutTTY(true)
	c = MustNew("test", WithIO(timeoutStreams)).NewBareContext()
	err = c.Progress(1, func(ctx context.Context, p *Progress, _ *ProgressCounter) error {
		return p.Interact(ctx, func(ui *Context) error {
			var choice string
			return ui.Form(
				WithSelectField(&choice, "binding", "", []string{"patch", "minor"}, "patch"),
				WithFormAccessible(),
				WithFormTimeout(time.Second),
			)
		})
	})
	require.ErrorIs(t, err, huh.ErrTimeoutUnsupported)
}

func TestPromptRunContext(t *testing.T) {
	t.Parallel()

	streams, _, _, _ := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	parent, cancel := context.WithCancel(c.Context())
	cancel()
	c.SetContext(parent)
	var text string
	form := huh.NewForm(huh.NewGroup(huh.NewInput().Value(&text)))
	err := c.runPromptForm(form, nil, false, 0)
	require.ErrorIs(t, err, context.Canceled)
}

func TestProgressShutdownPending(t *testing.T) {
	t.Parallel()

	streams, _, _, _ := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	_, model := newTestProgress(c, 2, 0, "Build", nil)
	state := model.state
	q := &progressInteraction{
		ctx: context.Background(),
		fn:  func(*Context) error { t.Fatal("unstarted question must not run"); return nil },
	}
	event := &progressEvent{question: q, done: make(chan struct{})}
	state.interaction = q
	state.pending = []*progressEvent{event}
	state.abandonLive(model, nil, errProgressRenderer)
	<-event.done
	assert.False(t, q.ran)
	assert.ErrorIs(t, event.err, errProgressRenderer)
}
