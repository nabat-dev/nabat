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
	"math"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProgressValidatesBeforeWork(t *testing.T) {
	t.Parallel()

	t.Run("nil callback", func(t *testing.T) {
		t.Parallel()

		io, _, stdout, _ := testIO()
		app := MustNew("test", WithIO(io))
		app.MustCommand("run", WithRun(func(c *Context) error {
			return c.Progress(3, nil)
		}))
		err := Run(t, app, []string{"run"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "callback is nil")
		assert.Empty(t, stdout.String())
	})

	cases := []struct {
		name   string
		total  int
		opts   []ProgressOption
		substr string
	}{
		{name: "non-positive total", total: 0, substr: "total must be > 0"},
		{name: "zero width", total: 3, opts: []ProgressOption{WithProgressWidth(0)}, substr: "WithProgressWidth"},
		{name: "nil option", total: 3, opts: []ProgressOption{nil}, substr: "progress option"},
		{name: "negative delay", total: 3, opts: []ProgressOption{WithDelay(-1)}, substr: "WithDelay"},
		{name: "wide fill", total: 3, opts: []ProgressOption{WithProgressFillCharacters('中', ProgressEmptyLight)}, substr: "WithProgressFillCharacters"},
		{name: "control fill", total: 3, opts: []ProgressOption{WithProgressFillCharacters('\n', ProgressEmptyLight)}, substr: "WithProgressFillCharacters"},
		{name: "percentage then hidden counter", total: 3, opts: []ProgressOption{WithProgressPercentage(), WithoutProgressCounter()}, substr: "conflicts"},
		{name: "hidden counter then percentage", total: 3, opts: []ProgressOption{WithoutProgressCounter(), WithProgressPercentage()}, substr: "conflicts"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertProgressRejected(t, tc.total, tc.opts, tc.substr)
		})
	}
}

func assertProgressRejected(t *testing.T, total int, opts []ProgressOption, substr string) {
	t.Helper()

	io, _, stdout, _ := testIO()
	app := MustNew("test", WithIO(io))
	called := false
	app.MustCommand("run", WithRun(func(c *Context) error {
		return c.Progress(total, func(context.Context, *Progress, *ProgressCounter) error {
			called = true
			return nil
		}, opts...)
	}))
	err := Run(t, app, []string{"run"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), substr)
	assert.False(t, called, "invalid config must not start the callback")
	assert.Empty(t, stdout.String())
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

	sets := []struct {
		name         string
		total, start int
		n, want      int
	}{
		{name: "negative set", total: 10, start: 0, n: -1, want: 0},
	}
	adds := []struct {
		name         string
		total, start int
		n, want      int
	}{
		{name: "set then large negative add", total: 10, start: 5, n: -100, want: 0},
		{name: "set then step back", total: 10, start: 3, n: -1, want: 2},
		{name: "add past total", total: 10, start: 0, n: 100, want: 10},
	}
	for _, tc := range sets {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertProgressCurrent(t, tc.total, tc.start, func(counter *ProgressCounter) { counter.Set(tc.n) }, tc.want)
		})
	}
	for _, tc := range adds {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertProgressCurrent(t, tc.total, tc.start, func(counter *ProgressCounter) { counter.Add(tc.n) }, tc.want)
		})
	}

	t.Run("rewind ends at four of ten", func(t *testing.T) {
		t.Parallel()

		io, _, stdout, stderr := testIO()
		app := MustNew("test", WithIO(io))
		app.MustCommand("run", WithRun(func(c *Context) error {
			return c.Progress(10, func(_ context.Context, _ *Progress, counter *ProgressCounter) error {
				counter.Set(5)
				counter.Add(-100)
				counter.Set(-1)
				counter.Set(3)
				counter.Add(-1)
				counter.Add(100)
				counter.Set(4)
				return nil
			})
		}))
		require.NoError(t, Run(t, app, []string{"run"}))
		assert.Empty(t, stdout.String())
		assert.Contains(t, stderr.String(), "4/10")
		assert.NotContains(t, stderr.String(), "\x1b")
	})
}

func assertProgressCurrent(t *testing.T, total, start int, apply func(*ProgressCounter), want int) {
	t.Helper()

	streams, _, _, _ := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	err := c.Progress(total, func(_ context.Context, p *Progress, counter *ProgressCounter) error {
		counter.Set(start)
		apply(counter)
		assert.Equal(t, want, p.snapshot().current)
		return nil
	})
	require.NoError(t, err)
}

func TestProgressConcurrentIncrement(t *testing.T) {
	t.Parallel()

	const goroutines = 32
	const incrementsPerGoroutine = 100
	total := goroutines * incrementsPerGoroutine

	io, _, _, _ := testIO()
	app := MustNew("test", WithIO(io))
	app.MustCommand("test", WithRun(func(c *Context) error {
		return c.Progress(total, func(_ context.Context, p *Progress, counter *ProgressCounter) error {
			var wg sync.WaitGroup
			start := make(chan struct{})
			for range goroutines {
				wg.Go(func() {
					<-start
					for range incrementsPerGoroutine {
						counter.Increment()
					}
				})
			}
			close(start)
			wg.Wait()
			assert.Equal(t, total, p.snapshot().current)
			counter.Add(1)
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
		var counter *ProgressCounter
		err := c.Progress(5, func(_ context.Context, bar *Progress, count *ProgressCounter) error {
			p = bar
			counter = count
			counter.Set(2)
			p.SetTitle("Copy")
			p.SetDetail("file")
			return nil
		})
		counter.Set(4)
		p.SetTitle("later")
		p.SetDetail("gone")
		p.Skip("late")
		assert.Equal(t, 2, p.snapshot().current)
		assert.Equal(t, "Copy", p.snapshot().title)
		assert.Equal(t, "file", p.snapshot().detail)
		assert.Equal(t, 0, p.snapshot().skipped)
		assert.ErrorIs(t, p.Interact(context.Background(), func(*Context) error { return nil }), ErrInvalidOption)
		return err
	}))
	require.NoError(t, Run(t, app, []string{"run"}))
}

func TestProgressFailureAfterTotal(t *testing.T) {
	t.Parallel()

	io, _, _, stderr := testIO()
	app := MustNew("test", WithIO(io))
	app.MustCommand("run", WithRun(func(c *Context) error {
		err := c.Progress(3, func(_ context.Context, _ *Progress, counter *ProgressCounter) error {
			counter.Set(3)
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
		return c.Progress(4, func(_ context.Context, _ *Progress, counter *ProgressCounter) error {
			counter.Set(1)
			return context.Canceled
		}, WithTitle("Copy"), WithProgressPercentage())
	}))
	err := Run(t, app, []string{"run"})
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "Canceled · 1 / 4")
	assert.NotContains(t, stderr.String(), "\x1b")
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
		return c.Progress(2, func(ctx context.Context, _ *Progress, counter *ProgressCounter) error {
			if calls == 1 {
				counter.Set(1)
				c.requestInterrupt(nil)
				<-ctx.Done()
				return ctx.Err()
			}
			counter.Set(2)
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
	assert.Equal(t, "Copy\nCopy · 2 completed\n", stderr.String())
	assert.Equal(t, 2, calls)
}

func TestProgressMixedErrorStillPrints(t *testing.T) {
	t.Parallel()

	io, _, _, stderr := testIO()
	app := MustNew("test", WithIO(io))
	saveErr := errors.New("failed to save checkpoint")
	app.MustCommand("run", WithRun(func(c *Context) error {
		return c.Progress(2, func(ctx context.Context, _ *Progress, counter *ProgressCounter) error {
			counter.Set(1)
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

func TestProgressCanceledParent(t *testing.T) {
	t.Parallel()

	t.Run("manual", func(t *testing.T) {
		t.Parallel()
		assertCanceledParent(t, func(c *Context) error {
			return c.Progress(2, func(context.Context, *Progress, *ProgressCounter) error {
				return errProgressCalled
			})
		})
	})

	cases := []struct {
		name  string
		steps []string
	}{
		{name: "each", steps: []string{"a"}},
		{name: "each nil slice", steps: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			steps := tc.steps
			assertCanceledParent(t, func(c *Context) error {
				return c.ProgressEach(steps, func(context.Context, *Progress, string) error {
					return errProgressCalled
				})
			})
		})
	}
}

var errProgressCalled = errors.New("progress callback ran")

func assertCanceledParent(t *testing.T, run func(*Context) error) {
	t.Helper()

	streams, _, stdout, stderr := testIO()
	app := MustNew("test", WithIO(streams))
	app.MustCommand("run", WithRun(func(c *Context) error {
		parent, cancel := context.WithCancel(c.Context())
		cancel()
		c.SetContext(parent)
		err := run(c)
		require.ErrorIs(t, err, context.Canceled)
		assert.NotErrorIs(t, err, errProgressCalled)
		return nil
	}))
	require.NoError(t, Run(t, app, []string{"run"}))
	assert.Empty(t, stdout.String())
	assert.Empty(t, stderr.String())
}

func TestProgressIntegerLimits(t *testing.T) {
	t.Parallel()

	sets := []struct {
		name         string
		total, start int
		n, want      int
	}{
		{name: "two of ten", total: 10, start: 0, n: 2, want: 2},
		{name: "saturates at total", total: 10, start: 5, n: math.MaxInt, want: 10},
		{name: "max int total", total: math.MaxInt, start: 0, n: math.MaxInt, want: math.MaxInt},
	}
	adds := []struct {
		name         string
		total, start int
		n, want      int
	}{
		{name: "add three", total: 10, start: 2, n: 3, want: 5},
		{name: "underflow from total", total: 10, start: 10, n: math.MinInt, want: 0},
		{name: "add past max int total", total: math.MaxInt, start: math.MaxInt, n: 1, want: math.MaxInt},
		{name: "underflow from max int", total: math.MaxInt, start: math.MaxInt, n: math.MinInt, want: 0},
	}
	for _, tc := range sets {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertProgressCurrent(t, tc.total, tc.start, func(counter *ProgressCounter) { counter.Set(tc.n) }, tc.want)
		})
	}
	for _, tc := range adds {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertProgressCurrent(t, tc.total, tc.start, func(counter *ProgressCounter) { counter.Add(tc.n) }, tc.want)
		})
	}
}

func TestProgressManualOutcomes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		run  func(*Context) error
		want string
	}{
		{name: "forward", run: func(c *Context) error {
			return c.Progress(10, func(_ context.Context, _ *Progress, counter *ProgressCounter) error {
				counter.Set(2)
				counter.Add(3)
				return nil
			})
		}, want: "5/10 · 5 completed\n"},
		{name: "rewind after skip", run: func(c *Context) error {
			return c.Progress(10, func(_ context.Context, p *Progress, counter *ProgressCounter) error {
				counter.Set(5)
				p.Skip("cached")
				counter.Set(2)
				return nil
			}, WithTitle("Build"))
		}, want: "Build\n↷ cached\nBuild · 2/10 · 1 skipped\n"},
		{name: "saturation is not rewind", run: func(c *Context) error {
			return c.Progress(10, func(_ context.Context, p *Progress, counter *ProgressCounter) error {
				counter.Set(10)
				counter.Add(3)
				p.Skip("already full")
				return nil
			}, WithTitle("Build"))
		}, want: "Build\n↷ already full\nBuild · 10 completed · 1 skipped\n"},
		{name: "more skips than total", run: func(c *Context) error {
			return c.Progress(2, func(_ context.Context, p *Progress, _ *ProgressCounter) error {
				p.Skip("a")
				p.Skip("b")
				p.Skip("c")
				return nil
			})
		}, want: "↷ a\n↷ b\n↷ c\n2/2 · 0 completed · 3 skipped\n"},
		{name: "rewind then skips", run: func(c *Context) error {
			return c.Progress(2, func(_ context.Context, p *Progress, counter *ProgressCounter) error {
				counter.Set(2)
				counter.Add(-1)
				p.Skip("a")
				p.Skip("b")
				p.Skip("c")
				return nil
			})
		}, want: "↷ a\n↷ b\n↷ c\n2/2 · 3 skipped\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			streams, _, stdout, stderr := testIO()
			c := MustNew("test", WithIO(streams)).NewBareContext()
			require.NoError(t, tc.run(c))
			assert.Empty(t, stdout.String())
			assert.Equal(t, tc.want, stderr.String())
		})
	}
}

func TestProgressSkipWriteFailure(t *testing.T) {
	t.Parallel()

	writeErr := errors.New("skip failed")
	cases := []struct {
		name   string
		stderr io.Writer
		tty    bool
		opts   []ProgressOption
		want   error
	}{
		{name: "stderr write error", stderr: failWriter{err: writeErr}, want: writeErr},
		{name: "tty short write", stderr: shortWriter{}, tty: true, opts: []ProgressOption{WithDelay(time.Hour)}, want: io.ErrShortWrite},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			streams := NewIO(&bytes.Buffer{}, &bytes.Buffer{}, tc.stderr)
			streams.SetStderrTTY(tc.tty)
			c := MustNew("test", WithIO(streams)).NewBareContext()
			err := c.Progress(2, func(_ context.Context, p *Progress, _ *ProgressCounter) error {
				p.Skip("cached")
				return nil
			}, tc.opts...)
			require.ErrorIs(t, err, tc.want)
		})
	}
}
