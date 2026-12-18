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

// progressEvent is one skip line or one question waiting to be shown.
type progressEvent struct {
	reason   string
	question *progressInteraction
	done     chan struct{}
	err      error
}

// progressQueueHead is one locked look at the queue and the flags that
// decide what the driver or watcher does next.
type progressQueueHead struct {
	event   *progressEvent
	stopped bool
	closed  bool
}

// queueHead copies the head and the lifecycle flags, then releases the lock.
// Callers must not hold the lock across a wait, a write, or a callback.
func (state *progressState) queueHead() progressQueueHead {
	state.mu.Lock()
	defer state.mu.Unlock()
	head := progressQueueHead{stopped: state.stopped, closed: state.closed}
	if len(state.pending) > 0 {
		head.event = state.pending[0]
	}
	return head
}

// enqueueLocked appends event. The caller holds state.mu.
func (state *progressState) enqueueLocked(event *progressEvent) bool {
	state.pending = append(state.pending, event)
	state.signalLocked()
	// A TTY delivers through the renderer. Plain output has no renderer,
	// so the first caller drains and everyone else waits on that drain.
	if state.tty || state.driving {
		return false
	}
	state.driving = true
	return true
}

func (state *progressState) drainPlain() {
	for {
		state.mu.Lock()
		if len(state.pending) == 0 {
			// Clear the flag only when the queue is empty. A skip made
			// while a question runs must not start a second drain.
			state.driving = false
			state.mu.Unlock()
			return
		}
		event := state.pending[0]
		state.mu.Unlock()
		state.dispatchDirect(event)
	}
}

func (state *progressState) waitDrained() {
	state.mu.Lock()
	var done <-chan struct{}
	if n := len(state.pending); n > 0 {
		// Events leave in order, so the last done channel covers the queue.
		done = state.pending[n-1].done
	}
	state.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (state *progressState) dispatchDirect(event *progressEvent) {
	if event.question != nil {
		if err := state.questionStartErr(event.question); err != nil {
			state.finishEvent(event, err)
			return
		}
		var stop func()
		if state.tty {
			// The live program is not running yet, so it is not listening.
			// Cover SIGTERM only while this prompt owns the raw terminal.
			stop = listenTerm(func() { state.owner.requestInterrupt(state.cancel) })
		}
		err := event.question.invoke(state)
		if stop != nil {
			stop()
		}
		state.finishEvent(event, err)
		return
	}
	err := state.writeSkip(event.reason)
	if err != nil {
		state.failTerminal(err)
	}
	state.finishEvent(event, err)
}

func (state *progressState) finishEvent(event *progressEvent, err error) {
	state.mu.Lock()
	defer state.mu.Unlock()
	// A late completion for an event that is no longer the head must not
	// close done a second time.
	if event == nil || len(state.pending) == 0 || state.pending[0] != event {
		return
	}
	state.pending[0] = nil
	state.pending = state.pending[1:]
	if event.question != nil && state.interaction == event.question {
		state.interaction = nil
	}
	// Store the error before closing done, so a waiter sees it.
	event.err = err
	close(event.done)
}

func (state *progressState) failTerminal(err error) {
	if err == nil {
		return
	}
	state.mu.Lock()
	first := state.terminalErr == nil
	if first {
		state.terminalErr = err
	}
	cancel := state.cancel
	state.mu.Unlock()
	// Cancel outside the lock. The worker may be waiting to take it.
	if first && cancel != nil {
		cancel()
	}
}

func (state *progressState) abandonLive(model *progressModel, sink *liveSink, runErr error) {
	state.mu.Lock()
	// Wake first. signalLocked ignores a state that is already stopped.
	if !state.closed {
		state.signalLocked()
	}
	state.stopped = true
	cancel := state.cancel
	state.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	for {
		state.mu.Lock()
		if len(state.pending) == 0 {
			state.mu.Unlock()
			return
		}
		event := state.pending[0]
		printing := model != nil && model.printing == event
		state.mu.Unlock()
		if printing {
			// The insert already started. Do not write the skip again.
			var err error
			if sink != nil {
				err = sink.Err()
			}
			state.finishEvent(event, err)
			continue
		}
		if event.question != nil {
			state.finishEvent(event, abandonedQuestionErr(event.question, runErr))
			continue
		}
		if sink != nil && sink.Err() != nil {
			state.finishEvent(event, sink.Err())
			continue
		}
		err := state.writeSkip(event.reason)
		if err != nil {
			state.failTerminal(err)
		}
		state.finishEvent(event, err)
	}
}
