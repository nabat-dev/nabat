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

package example

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"nabat.dev/nabat"
	"nabat.dev/nabat/nabattest"
)

func TestConsumerExamples(t *testing.T) {
	t.Parallel()

	builds := []struct {
		name                  string
		cached                bool
		validate, tests, pack int
	}{
		{name: "build cached", cached: true, validate: 1, tests: 0, pack: 1},
		{name: "build uncached", cached: false, validate: 1, tests: 1, pack: 1},
	}
	for _, tc := range builds {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var validate, tests, pack int
			err := runConsumer(t, func(c *nabat.Context) error {
				return build(c, tc.cached,
					func(context.Context) error { validate++; return nil },
					func(context.Context) error { tests++; return nil },
					func(context.Context) error { pack++; return nil },
				)
			})
			require.NoError(t, err)
			assert.Equal(t, tc.validate, validate)
			assert.Equal(t, tc.tests, tests)
			assert.Equal(t, tc.pack, pack)
		})
	}

	t.Run("review", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("show failed")
		err := runConsumer(t, func(c *nabat.Context) error {
			return review(c, func(*nabat.Context) error { return boom })
		})
		require.ErrorIs(t, err, boom)
		require.NoError(t, runConsumer(t, func(c *nabat.Context) error {
			return review(c, func(*nabat.Context) error { return nil })
		}))
	})

	t.Run("files", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, runConsumer(t, func(c *nabat.Context) error {
			return processFiles(c, nil, func(string) bool { return false }, func(context.Context, string) error {
				t.Fatal("empty list must not process")
				return nil
			})
		}))
		var seen []string
		err := runConsumer(t, func(c *nabat.Context) error {
			return processFiles(c, []string{"a", "b", "c"}, func(name string) bool { return name == "b" },
				func(_ context.Context, name string) error {
					seen = append(seen, name)
					return nil
				})
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"a", "c"}, seen)
	})

	t.Run("notes", func(t *testing.T) {
		t.Parallel()
		modules := []Module{{Name: "binding"}, {Name: "router"}}
		var seen []string
		err := runConsumer(t, func(c *nabat.Context) error {
			return generateNotes(c, modules, func(_ context.Context, step Module) error {
				seen = append(seen, step.Name)
				if step.Name == "binding" {
					return errors.New("notes failed")
				}
				return nil
			})
		})
		require.EqualError(t, err, "notes failed")
		assert.Equal(t, []string{"binding"}, seen)
	})

	t.Run("versions", func(t *testing.T) {
		t.Parallel()
		modules := []Module{
			{Name: "binding", Proposed: "minor"},
			{Name: "config", Proposed: "Skip"},
			{Name: "router", Proposed: "patch"},
		}
		plan := map[string]string{}
		err := runConsumer(t, func(c *nabat.Context) error {
			if err := chooseVersions(c, modules[:1], plan); err != nil {
				return err
			}
			return selectVersions(c, modules, plan)
		})
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"binding": "minor", "router": "patch"}, plan)
		_, skipped := plan["config"]
		assert.False(t, skipped)
	})
}

func TestConsumerRetryChoice(t *testing.T) {
	t.Parallel()
	err := runConsumer(t, func(c *nabat.Context) error {
		return c.Progress(1, func(ctx context.Context, p *nabat.Progress, _ *nabat.ProgressCounter) error {
			got, askErr := retryChoice(ctx, p, Module{Name: "binding", Proposed: "minor"})
			if askErr != nil {
				return askErr
			}
			if got != "minor" {
				return errors.New("unexpected choice")
			}
			return nil
		})
	})
	require.NoError(t, err)
}

func TestConsumerReposition(t *testing.T) {
	t.Parallel()
	out, err := runConsumerOutput(t, reposition)
	require.NoError(t, err)
	assert.Contains(t, out, "5/10 · 5 completed")
}

func runConsumer(t *testing.T, fn func(*nabat.Context) error) error {
	t.Helper()
	_, err := runConsumerOutput(t, fn)
	return err
}

func runConsumerOutput(t *testing.T, fn func(*nabat.Context) error) (string, error) {
	t.Helper()
	io, _, _, stderr := nabattest.NewIO()
	app := nabat.MustNew("example", nabat.WithIO(io))
	app.MustCommand("run", nabat.WithRun(fn))
	err := nabattest.Run(t, app, []string{"run"})
	return stderr.String(), err
}
