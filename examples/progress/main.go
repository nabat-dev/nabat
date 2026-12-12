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

// Command progress shows three local Progress patterns: one file at a time,
// a batch of steps, and absolute counts. Pass "fail" to stop on the third
// file. Ctrl+C cancels the command.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"nabat.dev/nabat"
)

func main() {
	app := nabat.MustNew("progress",
		nabat.WithCommand("files", nabat.WithRun(func(c *nabat.Context) error { return runFiles(c, false) })),
		nabat.WithCommand("fail", nabat.WithRun(func(c *nabat.Context) error { return runFiles(c, true) })),
		nabat.WithCommand("batch", nabat.WithRun(runBatch)),
		nabat.WithCommand("counts", nabat.WithRun(runCounts)),
	)
	if err := app.Run(context.Background()); err != nil {
		if errors.Is(err, context.Canceled) {
			os.Exit(130)
		}
		os.Exit(1)
	}
}

func runFiles(c *nabat.Context, fail bool) error {
	names := []string{"notes.md", "changelog.md", "readme.md"}
	return c.Progress(len(names), func(ctx context.Context, p *nabat.Progress) error {
		for i, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			p.SetDetail(name)
			if err := process(ctx, name); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if fail && i == 2 {
				return fmt.Errorf("%s: write failed", name)
			}
			p.Increment()
		}
		return nil
	}, nabat.WithTitle("Processing files"), nabat.WithSuccessMessage("Processed files"))
}

func runBatch(c *nabat.Context) error {
	steps := []string{"scan", "plan", "apply"}
	return c.Progress(len(steps), func(ctx context.Context, p *nabat.Progress) error {
		for _, step := range steps {
			if err := ctx.Err(); err != nil {
				return err
			}
			p.SetTitle(step)
			if err := process(ctx, step); err != nil {
				return err
			}
			p.Increment()
		}
		return nil
	}, nabat.WithTitle("Batch"), nabat.WithSuccessMessage("Batch done"))
}

func runCounts(c *nabat.Context) error {
	const total = 8
	return c.Progress(total, func(ctx context.Context, p *nabat.Progress) error {
		for n := 2; n <= total; n += 2 {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := process(ctx, fmt.Sprintf("%d", n)); err != nil {
				return err
			}
			p.Set(n)
		}
		return nil
	}, nabat.WithTitle("Absolute counts"), nabat.WithSuccessMessage("Counts recorded"))
}

func process(ctx context.Context, name string) error {
	timer := time.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
