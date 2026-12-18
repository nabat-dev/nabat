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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProgressEachValidation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		steps []string
	}{
		{name: "options collected", steps: []string{"a"}},
		{name: "empty options collected", steps: nil},
		{name: "empty slice options collected", steps: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			streams, _, stdout, stderr := testIO()
			c := MustNew("test", WithIO(streams)).NewBareContext()
			err := c.ProgressEach(tc.steps, nil, WithProgressWidth(0), nil)
			require.Error(t, err)
			var cfg *ConfigErrors
			require.ErrorAs(t, err, &cfg)
			assert.GreaterOrEqual(t, len(cfg.Unwrap()), 2)
			assert.Empty(t, stdout.String())
			assert.Empty(t, stderr.String())
		})
	}
}

func TestProgressEachInvalidOption(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		steps []string
	}{
		{name: "nil slice", steps: nil},
		{name: "empty slice", steps: []string{}},
		{name: "non-empty", steps: []string{"a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			streams, _, stdout, stderr := testIO()
			c := MustNew("test", WithIO(streams)).NewBareContext()
			called := false
			err := c.ProgressEach(tc.steps, func(context.Context, *Progress, string) error {
				called = true
				return nil
			}, nil)
			require.Error(t, err)
			assert.False(t, called)
			assert.Empty(t, stdout.String())
			assert.Empty(t, stderr.String())
		})
	}
}

func TestProgressEachNilCallback(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		steps []string
	}{
		{name: "non-empty", steps: []string{"a"}},
		{name: "nil slice", steps: nil},
		{name: "empty slice", steps: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			streams, _, stdout, stderr := testIO()
			c := MustNew("test", WithIO(streams)).NewBareContext()
			err := c.ProgressEach(tc.steps, nil)
			require.Error(t, err)
			assert.ErrorContains(t, err, "callback is nil")
			assert.Empty(t, stdout.String())
			assert.Empty(t, stderr.String())
		})
	}
}

func TestProgressEachCanceledAfterValidation(t *testing.T) {
	t.Parallel()

	valid := []struct {
		name  string
		steps []string
		opts  []ProgressOption
	}{
		{name: "nil slice", steps: nil},
		{name: "empty slice", steps: []string{}, opts: []ProgressOption{WithTitle("Unused")}},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			streams, _, stdout, stderr := testIO()
			c := canceledBareContext(t, streams)
			called := false
			err := c.ProgressEach(tc.steps, func(context.Context, *Progress, string) error {
				called = true
				return nil
			}, tc.opts...)
			require.ErrorIs(t, err, context.Canceled)
			assert.False(t, called)
			assert.Empty(t, stdout.String())
			assert.Empty(t, stderr.String())
		})
	}

	t.Run("invalid option wins", func(t *testing.T) {
		t.Parallel()

		streams, _, stdout, stderr := testIO()
		c := canceledBareContext(t, streams)
		called := false
		err := c.ProgressEach([]string{}, func(context.Context, *Progress, string) error {
			called = true
			return nil
		}, WithProgressWidth(0))
		require.Error(t, err)
		var cfg *ConfigErrors
		require.ErrorAs(t, err, &cfg)
		assert.NotErrorIs(t, err, context.Canceled)
		assert.False(t, called)
		assert.Empty(t, stdout.String())
		assert.Empty(t, stderr.String())
	})
}

func canceledBareContext(t *testing.T, streams *IOStreams) *Context {
	t.Helper()

	c := MustNew("test", WithIO(streams)).NewBareContext()
	parent, cancel := context.WithCancel(c.Context())
	cancel()
	c.SetContext(parent)
	return c
}

func TestProgressEachEmpty(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		steps []string
		opts  []ProgressOption
	}{
		{name: "nil slice", steps: nil},
		{name: "empty slice", steps: []string{}, opts: []ProgressOption{WithTitle("Unused")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			streams, _, stdout, stderr := testIO()
			c := MustNew("test", WithIO(streams)).NewBareContext()
			err := c.ProgressEach(tc.steps, func(context.Context, *Progress, string) error {
				t.Fatal("empty work must not run")
				return nil
			}, tc.opts...)
			require.NoError(t, err)
			assert.Empty(t, stdout.String())
			assert.Empty(t, stderr.String())
		})
	}
}

func TestProgressEachOrderAndOutcomes(t *testing.T) {
	t.Parallel()

	type step struct{ Name string }
	streams, _, stdout, stderr := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	var seen []string
	var first *Progress
	var done <-chan struct{}
	err := c.ProgressEach([]step{{"binding"}, {"config"}, {"router"}}, func(ctx context.Context, p *Progress, item step) error {
		if done == nil {
			done = ctx.Done()
			first = p
			assert.Equal(t, 0, p.snapshot().current)
		} else {
			assert.Equal(t, done, ctx.Done())
			assert.NotSame(t, first, p)
		}
		seen = append(seen, item.Name)
		if item.Name == "config" {
			p.Skip("")
			p.Skip("again")
			return nil
		}
		return nil
	}, WithTitle("Build"))
	require.NoError(t, err)
	assert.Equal(t, []string{"binding", "config", "router"}, seen)
	assert.Empty(t, stdout.String())
	assert.Equal(t, "Build\n↷ skipped\nBuild · 2 completed · 1 skipped\n", stderr.String())
}

func TestProgressEachStops(t *testing.T) {
	t.Parallel()

	t.Run("callback error", func(t *testing.T) {
		t.Parallel()

		streams, _, _, stderr := testIO()
		c := MustNew("test", WithIO(streams)).NewBareContext()
		var seen []string
		err := c.ProgressEach([]string{"a", "b"}, func(_ context.Context, _ *Progress, item string) error {
			seen = append(seen, item)
			if item == "a" {
				return errors.New("stop")
			}
			return nil
		})
		require.EqualError(t, err, "stop")
		assert.Equal(t, []string{"a"}, seen)
		assert.Equal(t, "0 / 2\n", stderr.String())
	})

	t.Run("skip then cancel", func(t *testing.T) {
		t.Parallel()

		streams, _, _, stderr := testIO()
		c := MustNew("test", WithIO(streams)).NewBareContext()
		var seen []string
		err := c.ProgressEach([]string{"a", "b"}, func(_ context.Context, p *Progress, item string) error {
			seen = append(seen, item)
			if item == "a" {
				p.Skip("cached")
				return context.Canceled
			}
			return nil
		})
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, []string{"a"}, seen)
		assert.Contains(t, stderr.String(), "↷ cached")
		assert.NotContains(t, stderr.String(), "completed")
	})
}

func TestProgressEachStepLifetime(t *testing.T) {
	t.Parallel()

	streams, _, _, _ := testIO()
	c := MustNew("test", WithIO(streams)).NewBareContext()
	started := make(chan struct{})
	release := make(chan struct{})
	var first *Progress
	go func() {
		<-started
		first.SetTitle("stale")
		first.SetDetail("stale")
		first.Skip("stale")
		close(release)
	}()
	err := c.ProgressEach([]string{"a", "b"}, func(ctx context.Context, p *Progress, item string) error {
		if item == "a" {
			first = p
			p.SetDetail("old")
			return nil
		}
		p.SetDetail("b")
		close(started)
		<-release
		assert.Equal(t, "b", p.snapshot().detail)
		assert.Equal(t, 0, p.snapshot().skipped)
		assert.ErrorIs(t, first.Interact(ctx, func(*Context) error { return nil }), ErrInvalidOption)
		return nil
	})
	require.NoError(t, err)
}
