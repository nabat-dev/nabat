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

// Package example is the compiled progress API used by the repository tests.
package example

import (
	"context"
	"errors"
	"time"

	"nabat.dev/nabat"
)

func build(
	c *nabat.Context,
	cached bool,
	validate, test, pack func(context.Context) error,
) error {
	return c.Progress(3, func(
		ctx context.Context, p *nabat.Progress, counter *nabat.ProgressCounter,
	) error {
		p.SetDetail("Validate")
		if err := validate(ctx); err != nil {
			return err
		}
		counter.Increment()

		p.SetDetail("Run tests")
		if cached {
			p.Skip("Run tests skipped because the result is cached")
		} else {
			if err := test(ctx); err != nil {
				return err
			}
			counter.Increment()
		}

		p.SetDetail("Build package")
		if err := pack(ctx); err != nil {
			return err
		}
		counter.Increment()
		return nil
	}, nabat.WithTitle("Build"))
}

func review(
	c *nabat.Context,
	show func(ui *nabat.Context) error,
) error {
	return c.Progress(1, func(
		ctx context.Context, p *nabat.Progress, counter *nabat.ProgressCounter,
	) error {
		p.SetTitle("Review")
		if err := p.Interact(ctx, show); err != nil {
			return err
		}
		counter.Increment()
		return nil
	})
}

// Module is one release unit the caller wants to version.
type Module struct {
	Name     string
	Proposed string
}

func processFiles(
	c *nabat.Context,
	files []string,
	cached func(string) bool,
	process func(context.Context, string) error,
) error {
	if len(files) == 0 {
		return nil
	}
	return c.Progress(len(files), func(
		ctx context.Context, p *nabat.Progress, counter *nabat.ProgressCounter,
	) error {
		for _, name := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			p.SetDetail(name)
			if cached(name) {
				p.Skip(name + " already processed")
				continue
			}
			if err := process(ctx, name); err != nil {
				return err
			}
			counter.Increment()
		}
		return nil
	}, nabat.WithTitle("Processing files"))
}

func generateNotes(
	c *nabat.Context,
	modules []Module,
	generate func(context.Context, Module) error,
) error {
	return c.ProgressEach(modules, func(
		ctx context.Context, p *nabat.Progress, step Module,
	) error {
		p.SetDetail(step.Name)
		return generate(ctx, step)
	}, nabat.WithTitle("Generating release notes"))
}

func chooseVersions(
	c *nabat.Context,
	modules []Module,
	plan map[string]string,
) error {
	return c.ProgressEach(modules, func(
		ctx context.Context, p *nabat.Progress, step Module,
	) error {
		p.SetDetail(step.Name)
		bump, err := p.InteractAs(ctx, func(ui *nabat.Context) (string, error) { //nolint:contextcheck // ui carries the question context
			return ui.Select(step.Name, []string{"patch", "minor", "major"}, step.Proposed)
		})
		if err != nil {
			return err
		}
		plan[step.Name] = bump
		return nil
	}, nabat.WithTitle("Select versions"))
}

func selectVersions(
	c *nabat.Context,
	modules []Module,
	plan map[string]string,
) error {
	return c.ProgressEach(modules, func(
		ctx context.Context, p *nabat.Progress, step Module,
	) error {
		p.SetDetail(step.Name)
		bump, err := p.InteractAs(ctx, func(ui *nabat.Context) (string, error) { //nolint:contextcheck // ui carries the question context
			var choice string
			err := ui.Form(nabat.WithSelectField(
				&choice, step.Name, "",
				[]string{"patch", "minor", "major", "Skip"}, step.Proposed,
			))
			return choice, err
		})
		if err != nil {
			return err
		}
		if bump == "Skip" {
			p.Skip(step.Name + " excluded by user")
			return nil
		}
		plan[step.Name] = bump
		return nil
	}, nabat.WithTitle("Select versions"))
}

func reposition(c *nabat.Context) error {
	return c.Progress(10, func(
		_ context.Context, _ *nabat.Progress, counter *nabat.ProgressCounter,
	) error {
		counter.Set(2)
		counter.Add(3)
		return nil
	})
}

func retryChoice(
	ctx context.Context, p *nabat.Progress, step Module,
) (string, error) {
	ask := func(ui *nabat.Context) (string, error) { //nolint:contextcheck // ui carries the question context
		return ui.Select(step.Name, []string{"patch", "minor", "major"}, step.Proposed)
	}
	questionCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	bump, err := p.InteractAs(questionCtx, ask)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return p.InteractAs(ctx, ask)
	}
	return bump, err
}
