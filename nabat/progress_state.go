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
	"sync"
)

// progressStepState isolates one automatic step. A late call sees the flags
// from the step that created the handle.
type progressStepState struct {
	finished bool
	skipped  bool
}

// progressState is the single locked record for one progress operation.
type progressState struct {
	mu        sync.Mutex
	total     int
	current   int
	title     string
	detail    string
	closed    bool
	frames    chan struct{}
	skipped   int
	completed int
	rewound   bool

	owner      *Context
	cfg        *progressConfig
	parent     context.Context
	op         context.Context
	cancel     context.CancelFunc
	result     *operationResult
	tty        bool
	directSink *liveSink

	pending     []*progressEvent
	interaction *progressInteraction
	driving     bool
	stopped     bool
	terminalErr error
}

// progressSnap is a consistent read of the fields the renderer needs.
type progressSnap struct {
	current   int
	total     int
	title     string
	detail    string
	completed int
	skipped   int
	rewound   bool
}

func (p *Progress) mutate(apply func(*progressState)) {
	if p == nil || p.state == nil || apply == nil {
		return
	}
	state := p.state
	state.mu.Lock()
	defer state.mu.Unlock()
	// A finished automatic step keeps its handle. Later calls must not
	// change the step that is running now.
	if state.closed || state.stopped || (p.step != nil && p.step.finished) {
		return
	}
	apply(state)
	state.signalLocked()
}

func (state *progressState) add(n int) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closed || state.stopped {
		return
	}
	// Clamp the delta before adding. A large positive n overflows
	// current+n before the result can be limited to total.
	delta := min(max(n, -state.current), state.total-state.current)
	state.setLocked(state.current + delta)
}

func (state *progressState) set(n int) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closed || state.stopped {
		return
	}
	state.setLocked(n)
}

// setLocked stores n. The caller holds state.mu.
func (state *progressState) setLocked(n int) {
	next := min(max(n, 0), state.total)
	// Only a real step backward freezes the completed count. Filling the
	// counter and then asking for more stays a success, not a rewind.
	if next < state.current {
		state.rewound = true
	}
	if !state.rewound {
		state.completed += next - state.current
	}
	state.current = next
	state.signalLocked()
}

func (state *progressState) signalLocked() {
	if state.closed || state.stopped || state.frames == nil {
		return
	}
	// One buffered wake is enough. A full slot means a reader is already
	// going to look. Do not block the caller on the renderer.
	select {
	case state.frames <- struct{}{}:
	default:
	}
}

func (state *progressState) snapshot() progressSnap {
	state.mu.Lock()
	defer state.mu.Unlock()
	return progressSnap{
		current:   state.current,
		total:     state.total,
		title:     state.title,
		detail:    state.detail,
		completed: state.completed,
		skipped:   state.skipped,
		rewound:   state.rewound,
	}
}

func (state *progressState) close() {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closed {
		return
	}
	state.closed = true
	// Close the wake channel only after the flag is set. A reader that
	// loses the race loads the flag again instead of spinning.
	if state.frames != nil {
		close(state.frames)
	}
}

func (state *progressState) finishStep(ctx context.Context, step *progressStepState, err error) error {
	state.mu.Lock()
	defer state.mu.Unlock()
	if step == nil || step.finished {
		return err
	}
	step.finished = true
	// Drop the detail so the next step does not inherit this name.
	state.detail = ""
	if err != nil {
		state.signalLocked()
		return err
	}
	if cerr := ctx.Err(); cerr != nil {
		state.signalLocked()
		return cerr
	}
	if state.closed || state.stopped {
		state.signalLocked()
		return context.Canceled
	}
	// A committed skip already advanced. A nil return must not advance again.
	if !step.skipped && state.current < state.total {
		state.setLocked(state.current + 1)
		return nil
	}
	state.signalLocked()
	return nil
}
