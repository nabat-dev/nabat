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
	"sync"
	"testing"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"nabat.dev/theme"
)

func TestProgressValidatesBeforeWork(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		total  int
		opts   []ProgressOption
		nilFn  bool
		substr string
	}{
		{name: "non-positive total", total: 0, substr: "total must be > 0"},
		{name: "zero width", total: 3, opts: []ProgressOption{WithProgressWidth(0)}, substr: "WithProgressWidth"},
		{name: "nil option", total: 3, opts: []ProgressOption{nil}, substr: "progress option"},
		{name: "nil callback", total: 3, nilFn: true, substr: "callback is nil"},
		{name: "negative delay", total: 3, opts: []ProgressOption{WithDelay(-1)}, substr: "WithDelay"},
		{name: "wide fill", total: 3, opts: []ProgressOption{WithProgressFillCharacters('中', ProgressEmptyLight)}, substr: "WithProgressFillCharacters"},
		{name: "control fill", total: 3, opts: []ProgressOption{WithProgressFillCharacters('\n', ProgressEmptyLight)}, substr: "WithProgressFillCharacters"},
		{name: "percentage then hidden counter", total: 3, opts: []ProgressOption{WithProgressPercentage(), WithoutProgressCounter()}, substr: "conflicts"},
		{name: "hidden counter then percentage", total: 3, opts: []ProgressOption{WithoutProgressCounter(), WithProgressPercentage()}, substr: "conflicts"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			io, _, stdout, _ := testIO()
			app := MustNew("test", WithIO(io))
			called := false
			app.MustCommand("run", WithRun(func(c *Context) error {
				fn := func(context.Context, *Progress) error {
					called = true
					return nil
				}
				if tc.nilFn {
					return c.Progress(tc.total, nil, tc.opts...)
				}
				return c.Progress(tc.total, fn, tc.opts...)
			}))
			err := Run(t, app, []string{"run"})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.substr)
			assert.False(t, called, "invalid config must not start the callback")
			assert.Empty(t, stdout.String())
		})
	}
}

func TestProgressFillPresetsArePrintableSingleCell(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		r    rune
	}{
		{name: "half block", r: ProgressFillHalfBlock},
		{name: "full block", r: ProgressFillFullBlock},
		{name: "light shade", r: ProgressEmptyLight},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.True(t, unicode.IsPrint(tc.r))
			assert.Equal(t, 1, ansi.StringWidth(string(tc.r)))
		})
	}
}

func TestProgressClampsCounts(t *testing.T) {
	t.Parallel()

	io, _, stdout, stderr := testIO()
	app := MustNew("test", WithIO(io))
	app.MustCommand("run", WithRun(func(c *Context) error {
		return c.Progress(10, func(_ context.Context, p *Progress) error {
			steps := []struct {
				name  string
				apply func(*Progress)
				want  int
			}{
				{name: "set then large negative add", apply: func(p *Progress) { p.Set(5); p.Add(-100) }, want: 0},
				{name: "negative set", apply: func(p *Progress) { p.Set(-1) }, want: 0},
				{name: "set then step back", apply: func(p *Progress) { p.Set(3); p.Add(-1) }, want: 2},
				{name: "add past total", apply: func(p *Progress) { p.Add(100) }, want: 10},
			}
			for _, step := range steps {
				step.apply(p)
				assert.Equal(t, step.want, p.snapshot().current, step.name)
			}
			p.Set(4)
			return nil
		})
	}))

	require.NoError(t, Run(t, app, []string{"run"}))
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "4 / 10")
	assert.NotContains(t, stderr.String(), "\x1b")
}

func TestProgressConcurrentIncrement(t *testing.T) {
	t.Parallel()

	const goroutines = 32
	const incrementsPerGoroutine = 100
	total := goroutines * incrementsPerGoroutine

	io, _, _, _ := testIO()
	app := MustNew("test", WithIO(io))
	app.MustCommand("test", WithRun(func(c *Context) error {
		return c.Progress(total, func(_ context.Context, p *Progress) error {
			var wg sync.WaitGroup
			for range goroutines {
				wg.Go(func() {
					for range incrementsPerGoroutine {
						p.Increment()
					}
				})
			}
			wg.Wait()
			assert.Equal(t, total, p.snapshot().current)
			p.Add(1)
			assert.Equal(t, total, p.snapshot().current, "count stays at total")
			return nil
		})
	}))

	require.NoError(t, Run(t, app, []string{"test"}))
}

func TestProgressLateUpdateIgnored(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	app := MustNew("test", WithIO(io))
	app.MustCommand("run", WithRun(func(c *Context) error {
		var p *Progress
		err := c.Progress(5, func(_ context.Context, bar *Progress) error {
			p = bar
			p.Set(2)
			return nil
		})
		p.Set(4)
		assert.Equal(t, 2, p.snapshot().current)
		return err
	}))
	require.NoError(t, Run(t, app, []string{"run"}))
}

func TestProgressFailureAfterTotal(t *testing.T) {
	t.Parallel()

	io, _, _, stderr := testIO()
	app := MustNew("test", WithIO(io))
	app.MustCommand("run", WithRun(func(c *Context) error {
		err := c.Progress(3, func(_ context.Context, p *Progress) error {
			p.Set(3)
			return assert.AnError
		}, WithTitle("Files"))
		require.ErrorIs(t, err, assert.AnError)
		return nil
	}))
	require.NoError(t, Run(t, app, []string{"run"}))
	out := stderr.String()
	assert.Contains(t, out, "Files")
	assert.Contains(t, out, "3 / 3")
}

func TestProgressNonTTYCancelLine(t *testing.T) {
	t.Parallel()

	io, _, stdout, stderr := testIO()
	app := MustNew("test", WithIO(io))
	app.MustCommand("run", WithRun(func(c *Context) error {
		return c.Progress(4, func(ctx context.Context, p *Progress) error {
			p.Set(1)
			return context.Canceled
		}, WithTitle("Copy"), WithProgressPercentage())
	}))
	err := Run(t, app, []string{"run"})
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "Canceled · 1 / 4")
	assert.NotContains(t, stderr.String(), "\x1b")
}

func TestProgressNarrowHeaderFits(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	app := MustNew("test", WithIO(io))
	c := app.NewBareContext()
	handle := &Progress{
		total:   22,
		current: 16,
		title:   "Generating release notes",
		frames:  make(chan struct{}, 1),
	}
	model := newProgressModel(c, handle, &progressConfig{}, context.Background(), context.Background(), func() {}, newOperationResult())
	model.width = 32
	view := model.renderLive()
	line, _, _ := splitFirstLine(view)
	assert.Contains(t, line, "Generating release notes")
	assert.Contains(t, line, "16 / 22")
	assert.LessOrEqual(t, ansi.StringWidth(line), 32)
}

func TestProgressDetailRemoval(t *testing.T) {
	t.Parallel()

	io, _, _, _ := testIO()
	app := MustNew("test", WithIO(io))
	c := app.NewBareContext()
	handle := &Progress{total: 2, current: 1, title: "Files", frames: make(chan struct{}, 1)}
	model := newProgressModel(c, handle, &progressConfig{}, context.Background(), context.Background(), func() {}, newOperationResult())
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
		current int
		total   int
		percent int
		label   string
	}{
		{current: 1, total: 3, percent: 33, label: "33%"},
		{current: 2, total: 3, percent: 67, label: "67%"},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.percent, roundedPercent(tc.current, tc.total))
		assert.Equal(t, tc.label, percentLabel(tc.current, tc.total))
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

func TestProgressCancelThenRunAgain(t *testing.T) {
	t.Parallel()

	io, _, stdout, stderr := testIO()
	app := MustNew("test", WithIO(io))
	var firstID string
	calls := 0
	app.MustCommand("run", WithRun(func(c *Context) error {
		calls++
		id := fmt.Sprintf("%p", c.Context())
		if firstID == "" {
			firstID = id
		} else {
			assert.NotEqual(t, firstID, id)
		}
		return c.Progress(2, func(ctx context.Context, p *Progress) error {
			if calls == 1 {
				p.Set(1)
				c.requestInterrupt(nil)
				<-ctx.Done()
				return ctx.Err()
			}
			p.Set(2)
			return nil
		}, WithTitle("Copy"))
	}))

	err := Run(t, app, []string{"run"})
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "Canceled · 1 / 2")
	assert.NotContains(t, stderr.String(), "error:")

	stderr.Reset()
	require.NoError(t, Run(t, app, []string{"run"}))
	assert.Equal(t, "Copy\n", stderr.String())
	assert.Equal(t, 2, calls)
}

func TestProgressMixedErrorStillPrints(t *testing.T) {
	t.Parallel()

	io, _, _, stderr := testIO()
	app := MustNew("test", WithIO(io))
	saveErr := errors.New("failed to save checkpoint")
	app.MustCommand("run", WithRun(func(c *Context) error {
		return c.Progress(2, func(ctx context.Context, p *Progress) error {
			p.Set(1)
			c.requestInterrupt(nil)
			<-ctx.Done()
			return fmt.Errorf("release failed: %w", errors.Join(ctx.Err(), saveErr))
		}, WithTitle("Copy"))
	}))

	err := Run(t, app, []string{"run"})
	require.Error(t, err)
	assert.ErrorIs(t, err, saveErr)
	assert.Contains(t, stderr.String(), "error:")
	assert.Contains(t, stderr.String(), "failed to save checkpoint")
}

func splitFirstLine(s string) (line, rest string, ok bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}
