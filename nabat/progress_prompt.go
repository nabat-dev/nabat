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
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"charm.land/huh/v2"

	tea "charm.land/bubbletea/v2"
)

func (c *Context) progressOperation() *progressState {
	if c == nil || c.ctx == nil {
		return nil
	}
	state, ok := c.ctx.Value(progressContextKey{}).(*progressState)
	if !ok {
		return nil
	}
	return state
}

func (c *Context) runAccessibleFields(fields []huh.Field, timeout time.Duration) error {
	if timeout > 0 {
		return huh.ErrTimeoutUnsupported
	}
	ctx := c.Context()
	w := c.io.ErrOut
	r := c.io.RawIn()
	for _, field := range fields {
		if err := ctx.Err(); err != nil {
			return err
		}
		if field == nil {
			continue
		}
		field.Init()
		_ = field.Focus()
		if err := field.RunAccessible(w, r); err != nil {
			return err
		}
		if err := field.Error(); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		if err := writerErr(w); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func writerErr(w io.Writer) error {
	type sticky interface{ Err() error }
	if s, ok := w.(sticky); ok && s != nil {
		return s.Err()
	}
	return nil
}

// progressPrompt is the question program that runs while the progress bar
// has released the terminal. Quit is graceful so the closing view is empty.
type progressPrompt struct {
	form      *huh.Form
	interrupt func()
	stopped   bool
	ctrlC     bool
}

type progressPromptStopMsg struct{}

func (m *progressPrompt) Init() tea.Cmd { return m.form.Init() }

func (m *progressPrompt) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.stopped {
		return m, nil
	}
	switch v := msg.(type) {
	case progressPromptStopMsg:
		m.stopped = true
		return m, tea.Quit
	case tea.KeyPressMsg:
		if v.String() == "ctrl+c" {
			m.ctrlC = true
			m.stopped = true
			if m.interrupt != nil {
				m.interrupt()
			}
			return m, tea.Quit
		}
	}
	_, cmd := m.form.Update(msg)
	return m, cmd
}

func (m *progressPrompt) View() tea.View {
	if m.stopped || m.form.State != huh.StateNormal {
		return tea.NewView("")
	}
	v := tea.NewView(m.form.View())
	v.ReportFocus = true
	return v
}

func (c *Context) runProgressPrompt(form *huh.Form, timeout time.Duration) error {
	questionCtx := c.Context()
	if err := questionCtx.Err(); err != nil {
		return err
	}
	promptCtx, cancelPrompt := context.WithCancel(questionCtx)
	defer cancelPrompt()
	if timeout > 0 {
		var stopTimer context.CancelFunc
		promptCtx, stopTimer = context.WithTimeout(promptCtx, timeout)
		defer stopTimer()
	}
	form.SubmitCmd = tea.Quit
	form.CancelCmd = tea.Quit
	m := &progressPrompt{
		form:      form,
		interrupt: func() { c.requestInterrupt(nil) },
	}
	in, stopInput := progressPromptInput(c.io.RawIn())
	out, sink := wrapLiveOutput(c.io.RawErrOut(), cancelPrompt)
	program := tea.NewProgram(m,
		tea.WithInput(in),
		tea.WithOutput(out),
		tea.WithoutSignalHandler(),
	)
	hookDone := make(chan struct{})
	stopHook := context.AfterFunc(promptCtx, func() {
		defer close(hookDone)
		program.Send(progressPromptStopMsg{})
	})
	_, runErr := program.Run()
	if !stopHook() {
		<-hookDone
	}
	stopInput()
	return classifyPrompt(m, questionCtx, promptCtx, timeout, sink.Err(), runErr)
}

func classifyPrompt(m *progressPrompt, questionCtx, promptCtx context.Context, timeout time.Duration, writeErr, runErr error) error {
	if writeErr != nil {
		return writeErr
	}
	if runErr != nil {
		return runErr
	}
	if m.ctrlC {
		return context.Canceled
	}
	if err := questionCtx.Err(); err != nil {
		return err
	}
	if m.form.State == huh.StateAborted {
		return huh.ErrUserAborted
	}
	if timeout > 0 && promptCtx.Err() != nil {
		return huh.ErrTimeout
	}
	return promptCtx.Err()
}

// progressPromptReader stops new reads after a synthetic prompt ends.
// Real files are not wrapped, so their Fd and Name stay available.
type progressPromptReader struct {
	mu      sync.Mutex
	in      io.Reader
	stopped bool
}

func progressPromptInput(in io.Reader) (io.Reader, func()) {
	if in == nil {
		return nil, func() {}
	}
	if _, ok := in.(*os.File); ok {
		return in, func() {}
	}
	r := &progressPromptReader{in: in}
	return r, r.stop
}

func (r *progressPromptReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return 0, io.EOF
	}
	return r.in.Read(p)
}

func (r *progressPromptReader) stop() {
	r.mu.Lock()
	r.stopped = true
	r.mu.Unlock()
}
