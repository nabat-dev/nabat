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
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"nabat.dev/theme"

	tea "charm.land/bubbletea/v2"
)

func awaitProgressMsg(t *testing.T, state *progressState, cmd tea.Cmd) tea.Msg {
	t.Helper()
	got := make(chan tea.Msg, 1)
	go func() { got <- cmd() }()
	return awaitQueued(t, state, got)
}

func TestProgressWatchFrameRepaints(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		streams, _, _, _ := testIO()
		c := MustNew("test", WithIO(streams)).NewBareContext()
		handle, model := newTestProgress(c, 4, 1, "Copy", nil)
		counter := &ProgressCounter{state: handle.state}

		counter.Set(2)
		handle.SetTitle("Notes")
		handle.SetDetail("first")
		handle.SetDetail("notes")
		msg := awaitProgressMsg(t, handle.state, model.watch())
		_, ok := msg.(progressFrameMsg)
		require.True(t, ok, "coalesced updates must produce one frame, got %T", msg)

		updated, next := model.Update(msg)
		got, isModel := updated.(*progressModel)
		require.True(t, isModel)
		assert.False(t, got.out.finished)
		assert.Empty(t, handle.state.pending)
		view := updated.View().Content
		assert.Contains(t, view, "Notes")
		assert.Contains(t, view, "notes")
		assert.Contains(t, view, "2/4")
		assert.NotContains(t, view, "first")

		blocked := make(chan tea.Msg, 1)
		go func() { blocked <- next() }()
		synctest.Wait()
		select {
		case early := <-blocked:
			t.Fatalf("rearmed watch returned without a wake: %T", early)
		default:
		}
		handle.SetDetail("again")
		synctest.Wait()
		select {
		case msg = <-blocked:
		case <-time.After(time.Second):
			t.Fatal("second update did not redraw")
		}
		_, ok = msg.(progressFrameMsg)
		require.True(t, ok)
		assert.Contains(t, updated.View().Content, "again")
	})
}

func TestProgressWatchKeepsFrameWhenEventArrives(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		streams, _, _, _ := testIO()
		c := MustNew("test", WithIO(streams)).NewBareContext()
		handle, model := newTestProgress(c, 2, 0, "Build", nil)
		state := handle.state

		got := make(chan tea.Msg, 1)
		go func() { got <- model.watch()() }()
		synctest.Wait()

		event := &progressEvent{reason: "cached", done: make(chan struct{})}
		state.mu.Lock()
		state.pending = []*progressEvent{event}
		state.signalLocked()
		state.mu.Unlock()

		msg := awaitQueued(t, state, got)
		_, ok := msg.(progressFrameMsg)
		require.True(t, ok, "a wake is a frame even when a skip arrived, got %T", msg)

		msg = awaitProgressMsg(t, state, model.watch())
		skip, ok := msg.(progressSkipMsg)
		require.True(t, ok)
		assert.Same(t, event, skip.event)
	})
}

func TestProgressWatchHeadEventLeavesFrameBuffered(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		streams, _, _, _ := testIO()
		c := MustNew("test", WithIO(streams)).NewBareContext()
		handle, model := newTestProgress(c, 2, 0, "Build", nil)
		state := handle.state
		handle.SetDetail("waiting")

		event := &progressEvent{reason: "cached", done: make(chan struct{})}
		state.mu.Lock()
		state.pending = []*progressEvent{event}
		state.mu.Unlock()

		msg := awaitProgressMsg(t, handle.state, model.watch())
		skip, ok := msg.(progressSkipMsg)
		require.True(t, ok, "a queued skip is delivered before reading a frame, got %T", msg)
		assert.Same(t, event, skip.event)

		state.finishEvent(event, nil)
		msg = awaitProgressMsg(t, state, model.watch())
		_, ok = msg.(progressFrameMsg)
		require.True(t, ok, "the frame wake must still be buffered, got %T", msg)
	})
}

func TestProgressWatchQuestionStaysQueued(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		streams, _, _, _ := testIO()
		c := MustNew("test", WithIO(streams)).NewBareContext()
		handle, model := newTestProgress(c, 1, 0, "Build", nil)
		state := handle.state

		got := make(chan tea.Msg, 1)
		go func() { got <- model.watch()() }()
		synctest.Wait()

		q := &progressInteraction{ctx: state.op}
		event := &progressEvent{question: q, done: make(chan struct{})}
		state.mu.Lock()
		state.interaction = q
		state.pending = []*progressEvent{event}
		state.signalLocked()
		state.mu.Unlock()

		msg := awaitQueued(t, state, got)
		_, ok := msg.(progressFrameMsg)
		require.True(t, ok, "got %T", msg)
		assert.Empty(t, model.View().Content)

		msg = awaitProgressMsg(t, state, model.watch())
		question, ok := msg.(progressInteractionMsg)
		require.True(t, ok)
		assert.Same(t, event, question.event)
	})
}

func TestProgressWatchStopAndClose(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		streams, _, _, _ := testIO()
		c := MustNew("test", WithIO(streams)).NewBareContext()
		handle, model := newTestProgress(c, 2, 0, "Build", nil)
		state := handle.state

		got := make(chan tea.Msg, 1)
		go func() { got <- model.watch()() }()
		synctest.Wait()
		state.mu.Lock()
		state.signalLocked()
		state.stopped = true
		state.mu.Unlock()
		assert.Nil(t, awaitQueued(t, state, got))

		handle, model = newTestProgress(c, 2, 0, "Build", nil)
		state = handle.state
		go func() { got <- model.watch()() }()
		synctest.Wait()
		state.close()
		state.result.complete(nil)
		_, ok := awaitQueued(t, state, got).(progressDoneMsg)
		require.True(t, ok)

		msg := awaitProgressMsg(t, handle.state, model.watch())
		_, ok = msg.(progressDoneMsg)
		require.True(t, ok, "a closed operation returns completion, got %T", msg)
	})
}

func awaitQueued(t *testing.T, state *progressState, got <-chan tea.Msg) tea.Msg {
	t.Helper()
	synctest.Wait()
	select {
	case msg := <-got:
		return msg
	case <-time.After(time.Second):
		releaseProgressWatch(state)
		<-got
		t.Fatal("progress watch did not return")
		return nil
	}
}

func releaseProgressWatch(state *progressState) {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.stopped = true
	if state.frames == nil {
		return
	}
	select {
	case <-state.frames:
	default:
	}
	close(state.frames)
	state.frames = nil
}

func TestProgressNarrowHeaderFits(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	app := MustNew("test", WithIO(io))
	c := app.NewBareContext()
	model := newTestProgressModel(c, 22, 16, "Generating release notes", nil)
	model.width = 32
	view := model.renderLive()
	line, _, _ := splitFirstLine(view)
	assert.Contains(t, line, "Generating release notes")
	assert.Contains(t, line, "16/22")
	assert.LessOrEqual(t, ansi.StringWidth(line), 32)
}

func TestProgressDetailRemoval(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	app := MustNew("test", WithIO(io))
	c := app.NewBareContext()
	handle, model := newTestProgress(c, 2, 1, "Files", nil)
	handle.SetDetail("a-very-long-detail-name-that-will-be-truncated-in-the-view")
	longView := model.renderLive()
	assert.Contains(t, longView, "a-very-long-detail")
	handle.SetDetail("short")
	assert.Contains(t, model.renderLive(), "short")
	assert.NotContains(t, model.renderLive(), "a-very-long-detail")
	handle.SetDetail("")
	assert.NotContains(t, model.renderLive(), "short")
}

func TestProgressPercentageRounding(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		current int
		total   int
		percent int
		label   string
	}{
		{name: "one of three", current: 1, total: 3, percent: 33, label: "33%"},
		{name: "two of three", current: 2, total: 3, percent: 67, label: "67%"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.percent, roundedPercent(tc.current, tc.total))
			assert.Equal(t, tc.label, percentLabel(tc.current, tc.total))
		})
	}
}

func TestProgressClampWidth(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		w, limit int
		want     int
	}{
		{name: "default", w: 0, limit: 0, want: DefaultWidth},
		{name: "below cap", w: 40, limit: 80, want: 40},
		{name: "above cap", w: 120, limit: 80, want: 80},
		{name: "one column", w: 40, limit: 1, want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, clampWidth(tc.w, tc.limit))
		})
	}
}

func TestBuildProgressModelUsesMutedTrack(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	io.SetStderrTTY(true)
	app := MustNew("test", WithIO(io))
	c := app.NewBareContext()
	model := buildProgressModel(c, &progressConfig{
		fillSet:   true,
		fillFull:  ProgressFillFullBlock,
		fillEmpty: ProgressEmptyLight,
	}, 40)
	rt := app.Theme()
	assert.Equal(t, rt.Style(theme.TextMuted).GetForeground(), model.EmptyColor)
	assert.Equal(t, ProgressFillFullBlock, model.Full)
	assert.Equal(t, ProgressEmptyLight, model.Empty)
}

func newTestProgress(c *Context, total, current int, title string, cfg *progressConfig) (*Progress, *progressModel) {
	if cfg == nil {
		cfg = &progressConfig{}
	}
	parent := context.Background()
	op, cancel := context.WithCancel(parent)
	state := &progressState{
		total:     total,
		current:   current,
		completed: current,
		title:     title,
		frames:    make(chan struct{}, 1),
		owner:     c,
		cfg:       cfg,
		parent:    parent,
		op:        op,
		cancel:    cancel,
		result:    newOperationResult(),
	}
	return &Progress{state: state}, newProgressModel(state)
}

func newTestProgressModel(c *Context, total, current int, title string, cfg *progressConfig) *progressModel {
	_, model := newTestProgress(c, total, current, title, cfg)
	return model
}

func splitFirstLine(s string) (line, rest string, ok bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func TestProgressSuccessLineFitsWidth(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	c := MustNew("test", WithIO(io)).NewBareContext()
	model := newTestProgressModel(c, 4, 4, "Generating a very long release note title", nil)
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
	cfg := &progressConfig{hideCounter: true}
	model := newTestProgressModel(c, 4, 1, "Copy", cfg)
	model.width = 40
	assert.NotContains(t, model.renderLive(), "1/4")
	assert.NotContains(t, model.renderLive(), "1 / 4")
	model.out = teaOutcome{kind: kindCancel, finished: true}
	assert.Contains(t, model.renderFinal(), "1 / 4")
}

func (p *Progress) snapshot() progressSnap {
	if p == nil || p.state == nil {
		return progressSnap{}
	}
	return p.state.snapshot()
}
