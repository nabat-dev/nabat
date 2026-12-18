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
	"fmt"
	"time"
)

// defaultSpinnerDelay is how long work runs before the spinner appears.
// Faster work prints one static line.
const defaultSpinnerDelay = 200 * time.Millisecond

// SpinnerOption configures [Context.Spinner].
type SpinnerOption interface {
	applySpinner(*spinnerConfig) error
}

// StatusOption configures [Context.Status].
type StatusOption interface {
	applyStatus(*statusConfig) error
}

// ProgressOption configures [Context.Progress] and [Context.ProgressEach].
type ProgressOption interface {
	applyProgress(*progressConfig) error
}

// LiveOption configures [Context.Spinner], [Context.Status], [Context.Progress],
// and [Context.ProgressEach]. [WithTitle], [WithSuccessMessage], and
// [WithDelay] return it.
type LiveOption interface {
	SpinnerOption
	StatusOption
	ProgressOption
}

// SpinnerStatusOption configures [Context.Spinner] and [Context.Status].
// [WithSpinnerType] and [WithSpinnerIcons] return it. Progress does not accept it.
type SpinnerStatusOption interface {
	SpinnerOption
	StatusOption
}

// sharedOption is the value behind [LiveOption] and [SpinnerStatusOption].
type sharedOption struct {
	spinnerFn  func(*spinnerConfig) error
	statusFn   func(*statusConfig) error
	progressFn func(*progressConfig) error
}

func (o sharedOption) applySpinner(c *spinnerConfig) error {
	if o.spinnerFn == nil {
		return nil
	}
	return o.spinnerFn(c)
}

func (o sharedOption) applyStatus(c *statusConfig) error {
	if o.statusFn == nil {
		return nil
	}
	return o.statusFn(c)
}

func (o sharedOption) applyProgress(c *progressConfig) error {
	if o.progressFn == nil {
		return nil
	}
	return o.progressFn(c)
}

// WithDelay sets how long work runs before a live TTY display appears.
// The default is 200ms. Zero starts immediately. A negative delay is invalid.
// Work that finishes first prints one line and skips the live view.
//
// Example:
//
//	c.Spinner(fn, WithDelay(0))
func WithDelay(d time.Duration) LiveOption {
	apply := func() error {
		if d < 0 {
			return fmt.Errorf("nabat: WithDelay: delay must be >= 0")
		}
		return nil
	}
	return sharedOption{
		spinnerFn: func(c *spinnerConfig) error {
			if err := apply(); err != nil {
				return err
			}
			c.delay = d
			c.delaySet = true
			return nil
		},
		statusFn: func(c *statusConfig) error {
			if err := apply(); err != nil {
				return err
			}
			c.delay = d
			c.delaySet = true
			return nil
		},
		progressFn: func(c *progressConfig) error {
			if err := apply(); err != nil {
				return err
			}
			c.delay = d
			c.delaySet = true
			return nil
		},
	}
}

// WithSuccessMessage sets the line shown after success. Failure and
// cancellation keep the latest title.
func WithSuccessMessage(msg string) LiveOption {
	return sharedOption{
		spinnerFn:  func(c *spinnerConfig) error { c.success = msg; return nil },
		statusFn:   func(c *statusConfig) error { c.success = msg; return nil },
		progressFn: func(c *progressConfig) error { c.success = msg; return nil },
	}
}

// WithTitle sets the header title for a spinner, status, or progress operation.
// For Status it appears above the rows with an animated spinner while the work
// function runs and a completion icon when it returns. For Spinner it is the
// initial animated line (and the plain line printed in the non-TTY path).
// For progress it is the live title, the plain startup line, and the success
// text when no success message was set.
//
// Example:
//
//	c.Spinner(fn, nabat.WithTitle("Deploying"))
//	c.Status(fn, nabat.WithTitle("Deploying"))
//	c.Progress(3, fn, nabat.WithTitle("Deploying"))
func WithTitle(title string) LiveOption {
	return sharedOption{
		spinnerFn:  func(c *spinnerConfig) error { c.title = title; return nil },
		statusFn:   func(c *statusConfig) error { c.title = title; return nil },
		progressFn: func(c *progressConfig) error { c.title = title; return nil },
	}
}
