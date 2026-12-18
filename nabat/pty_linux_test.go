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

//go:build linux

package nabat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/charmbracelet/x/term"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	ptyUnlock = 0x40045431 // TIOCSPTLCK
	ptyNumber = 0x80045430 // TIOCGPTN
)

func TestProgressPTYInterrupt(t *testing.T) {
	if mode := os.Getenv("NABAT_PTY_CHILD"); mode != "" {
		os.Exit(runPTYChild(mode))
	}

	cases := []struct {
		name string
		mode string
		sig  syscall.Signal
		key  bool
	}{
		{name: "sigint during delay", mode: "delay", sig: syscall.SIGINT},
		{name: "ctrl-c during live view", mode: "live", key: true},
		{name: "sigterm during live view", mode: "live", sig: syscall.SIGTERM},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runPTYParent(t, tc.mode, tc.sig, tc.key)
			require.NoError(t, err)
			assert.Contains(t, out, "started")
			assert.Equal(t, 1, strings.Count(out, "Canceled"))
		})
	}
}

func runPTYParent(t *testing.T, mode string, sig syscall.Signal, key bool) (string, error) {
	t.Helper()

	master, slave, pts := openPTY(t)
	before, err := term.GetState(slave.Fd())
	require.NoError(t, err)

	ready, err := os.CreateTemp(t.TempDir(), "ready")
	require.NoError(t, err)
	readyPath := ready.Name()
	require.NoError(t, ready.Close())
	require.NoError(t, os.Remove(readyPath))

	cmd := exec.Command(os.Args[0], "-test.run=^TestProgressPTYInterrupt$") //nolint:gosec // re-exec this test binary, not a caller path
	cmd.Env = append(os.Environ(),
		"NABAT_PTY_CHILD="+mode,
		"NABAT_PTY_READY="+readyPath,
	)
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	require.NoError(t, cmd.Start())
	require.NoError(t, slave.Close())

	var (
		mu  sync.Mutex
		buf bytes.Buffer
	)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		writer := &lockedBuffer{mu: &mu, buf: &buf}
		if _, copyErr := io.Copy(writer, master); copyErr != nil && !errors.Is(copyErr, io.EOF) {
			if _, writeErr := fmt.Fprintf(writer, "\nread: %v", copyErr); writeErr != nil {
				return
			}
		}
	}()

	waitReady(t, readyPath)
	if mode == "live" {
		waitOutput(t, &mu, &buf, "Copy")
		resizePTY(t, pts, 40, 100)
		require.NoError(t, cmd.Process.Signal(syscall.SIGWINCH))
	}
	if key {
		_, err = master.Write([]byte{0x03})
		require.NoError(t, err)
	} else {
		require.NoError(t, cmd.Process.Signal(sig))
	}

	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-time.After(20 * time.Second):
		if killErr := cmd.Process.Kill(); killErr != nil {
			t.Errorf("kill hung pty child: %v", killErr)
		}
		t.Fatal("pty child hung")
	}
	restored, err := os.OpenFile(pts, os.O_RDWR, 0) //nolint:gosec // path comes from TIOCGPTN
	require.NoError(t, err)
	after, err := term.GetState(restored.Fd())
	require.NoError(t, err)
	require.NoError(t, restored.Close())
	assert.Equal(t, fmt.Sprint(before), fmt.Sprint(after))

	require.NoError(t, master.Close())
	<-readDone

	mu.Lock()
	out := buf.String()
	mu.Unlock()
	return out, waitErr
}

func waitReady(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("child did not become ready")
}

func waitOutput(t *testing.T, mu *sync.Mutex, buf *bytes.Buffer, needle string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := strings.Contains(buf.String(), needle)
		mu.Unlock()
		if ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("live view did not show %q", needle)
}

func resizePTY(t *testing.T, pts string, row, col uint16) {
	t.Helper()
	f, err := os.OpenFile(pts, os.O_RDWR, 0) //nolint:gosec // path comes from TIOCGPTN
	require.NoError(t, err)
	defer func() { require.NoError(t, f.Close()) }()
	ws := struct {
		row, col, x, y uint16
	}{row: row, col: col}
	ioctl(t, f.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
}

func openPTY(t *testing.T) (master, slave *os.File, pts string) {
	t.Helper()

	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() {
		if closeErr := master.Close(); closeErr != nil && !errors.Is(closeErr, os.ErrClosed) {
			t.Errorf("close pty master: %v", closeErr)
		}
	})

	unlock := int32(0)
	ioctl(t, master.Fd(), ptyUnlock, uintptr(unsafe.Pointer(&unlock)))
	var n uint32
	ioctl(t, master.Fd(), ptyNumber, uintptr(unsafe.Pointer(&n)))

	pts = fmt.Sprintf("/dev/pts/%d", n)
	slave, err = os.OpenFile(pts, os.O_RDWR|syscall.O_NOCTTY, 0) //nolint:gosec // path comes from TIOCGPTN
	require.NoError(t, err)

	ws := struct {
		row, col, x, y uint16
	}{row: 24, col: 80}
	ioctl(t, slave.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
	require.True(t, term.IsTerminal(slave.Fd()))
	return master, slave, pts
}

type lockedBuffer struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *lockedBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func ioctl(t *testing.T, fd, req, arg uintptr) {
	t.Helper()
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg)
	require.Equal(t, syscall.Errno(0), errno)
}

func TestProgressPTYSkipHistory(t *testing.T) {
	if os.Getenv("NABAT_PTY_SKIP") == "1" {
		os.Exit(runPTYSkipChild())
	}
	out, err := runPTYScenario(t, "^TestProgressPTYSkipHistory$", "NABAT_PTY_SKIP=1", nil)
	require.NoError(t, err)
	assert.Contains(t, out, "config excluded by user")
	assert.Contains(t, out, "1 skipped")
	assert.NotContains(t, out, "error:")
}

func TestProgressPTYQuestionCancel(t *testing.T) {
	if os.Getenv("NABAT_PTY_ASK_CANCEL") == "1" {
		os.Exit(runPTYAskCancelChild())
	}
	out, err := runPTYScenario(t, "^TestProgressPTYQuestionCancel$", "NABAT_PTY_ASK_CANCEL=1", []byte{0x03})
	if err != nil {
		t.Fatalf("child failed: %v\n%s", err, out)
	}
	assert.Contains(t, out, "binding")
	assert.Equal(t, 1, strings.Count(out, "Canceled"))
	assert.NotContains(t, out, "completed")
}

func TestProgressPTYDetailRepaint(t *testing.T) {
	if os.Getenv("NABAT_PTY_DETAIL") == "1" {
		os.Exit(runPTYDetailChild())
	}
	out, err := runPTYScenario(t, "^TestProgressPTYDetailRepaint$", "NABAT_PTY_DETAIL=1", nil)
	require.NoError(t, err)
	assert.Contains(t, out, "release-notes-temp")
	assert.Contains(t, out, "2 completed")
	assert.NotContains(t, out, "error:")
}

func TestProgressPTYInteraction(t *testing.T) {
	if os.Getenv("NABAT_PTY_ASK") == "1" {
		os.Exit(runPTYAskChild())
	}
	out, err := runPTYScenario(t, "^TestProgressPTYInteraction$", "NABAT_PTY_ASK=1", []byte{0x1b, '[', 'B', '\r'})
	require.NoError(t, err)
	assert.Contains(t, out, "binding")
	assert.Contains(t, out, "minor")
	assert.Contains(t, out, "1 completed")
}

func runPTYScenario(t *testing.T, testName, env string, keys []byte) (string, error) {
	t.Helper()
	master, slave, pts := openPTY(t)
	before, err := term.GetState(slave.Fd())
	require.NoError(t, err)
	ready, err := os.CreateTemp(t.TempDir(), "ready")
	require.NoError(t, err)
	readyPath := ready.Name()
	require.NoError(t, ready.Close())
	require.NoError(t, os.Remove(readyPath))

	cmd := exec.Command(os.Args[0], "-test.run="+testName) //nolint:gosec // re-exec this test binary, not a caller path
	cmd.Env = append(os.Environ(), env, "NABAT_PTY_READY="+readyPath, "TERM=xterm-256color")
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	require.NoError(t, cmd.Start())
	require.NoError(t, slave.Close())

	var (
		mu  sync.Mutex
		buf bytes.Buffer
	)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		writer := &lockedBuffer{mu: &mu, buf: &buf}
		if _, copyErr := io.Copy(writer, master); copyErr != nil && !errors.Is(copyErr, io.EOF) {
			if _, writeErr := fmt.Fprintf(writer, "\nread: %v", copyErr); writeErr != nil {
				return
			}
		}
	}()
	waitReady(t, readyPath)
	if len(keys) > 0 {
		waitOutput(t, &mu, &buf, "binding")
		_, err = master.Write(keys)
		require.NoError(t, err)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-time.After(20 * time.Second):
		if killErr := cmd.Process.Kill(); killErr != nil {
			t.Errorf("kill hung pty child: %v", killErr)
		}
		t.Fatal("pty child hung")
	}
	restored, err := os.OpenFile(pts, os.O_RDWR, 0) //nolint:gosec // path comes from TIOCGPTN
	require.NoError(t, err)
	after, err := term.GetState(restored.Fd())
	require.NoError(t, err)
	require.NoError(t, restored.Close())
	assert.Equal(t, fmt.Sprint(before), fmt.Sprint(after))
	require.NoError(t, master.Close())
	<-readDone
	mu.Lock()
	out := buf.String()
	mu.Unlock()
	return out, waitErr
}

func runPTYSkipChild() int {
	app := MustNew("progress", WithCommand("run", WithRun(func(c *Context) error {
		if err := os.WriteFile(os.Getenv("NABAT_PTY_READY"), []byte("1"), 0o600); err != nil { //nolint:gosec // parent passes this path
			return err
		}
		return c.ProgressEach([]string{"config", "router"}, func(_ context.Context, p *Progress, step string) error {
			p.SetDetail(step)
			if step == "config" {
				p.Skip("config excluded by user")
				return nil
			}
			return nil
		}, WithTitle("Select versions"), WithDelay(0))
	})))
	if err := app.RunArgs(context.Background(), "run"); err != nil {
		fmt.Fprintf(os.Stderr, "child: %v\n", err)
		return 1
	}
	return 0
}

func runPTYAskCancelChild() int {
	app := MustNew("progress", WithCommand("run", WithRun(func(c *Context) error {
		if err := os.WriteFile(os.Getenv("NABAT_PTY_READY"), []byte("1"), 0o600); err != nil { //nolint:gosec // parent passes this path
			return err
		}
		err := c.Progress(1, func(ctx context.Context, p *Progress, _ *ProgressCounter) error {
			_, askErr := p.InteractAs(ctx, func(ui *Context) (string, error) {
				return ui.Select("binding", []string{"patch", "minor"}, "patch")
			})
			return askErr
		}, WithTitle("Select versions"), WithDelay(0))
		if errors.Is(err, context.Canceled) {
			return nil
		}
		if err != nil {
			return err
		}
		return errors.New("question was not canceled")
	})))
	if err := app.RunArgs(context.Background(), "run"); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "child: %v\n", err)
		return 1
	}
	return 0
}

func runPTYAskChild() int {
	app := MustNew("progress", WithCommand("run", WithRun(func(c *Context) error {
		if err := os.WriteFile(os.Getenv("NABAT_PTY_READY"), []byte("1"), 0o600); err != nil { //nolint:gosec // parent passes this path
			return err
		}
		var got string
		err := c.Progress(1, func(ctx context.Context, p *Progress, counter *ProgressCounter) error {
			choice, askErr := p.InteractAs(ctx, func(ui *Context) (string, error) {
				return ui.Select("binding", []string{"patch", "minor"}, "patch")
			})
			got = choice
			if askErr != nil {
				return askErr
			}
			counter.Increment()
			return nil
		}, WithTitle("Select versions"), WithDelay(0))
		if err != nil {
			return err
		}
		if got != "minor" {
			return fmt.Errorf("choice %q", got)
		}
		if _, writeErr := fmt.Fprintln(c.io.ErrOut, got); writeErr != nil {
			return writeErr
		}
		return nil
	})))
	if err := app.RunArgs(context.Background(), "run"); err != nil {
		fmt.Fprintf(os.Stderr, "child: %v\n", err)
		return 1
	}
	return 0
}

func runPTYDetailChild() int {
	app := MustNew("progress", WithCommand("run", WithRun(func(c *Context) error {
		return c.Progress(2, func(_ context.Context, p *Progress, counter *ProgressCounter) error {
			time.Sleep(50 * time.Millisecond)
			if err := os.WriteFile(os.Getenv("NABAT_PTY_READY"), []byte("1"), 0o600); err != nil { //nolint:gosec // parent passes this path
				return err
			}
			p.SetDetail("release-notes-temp")
			time.Sleep(80 * time.Millisecond)
			p.SetDetail("")
			counter.Set(2)
			return nil
		}, WithTitle("Build"), WithDelay(0))
	})))
	if err := app.RunArgs(context.Background(), "run"); err != nil {
		fmt.Fprintf(os.Stderr, "child: %v\n", err)
		return 1
	}
	return 0
}

func runPTYChild(mode string) int {
	delay := time.Hour
	if mode == "live" {
		delay = 0
	}
	app := MustNew("progress", WithCommand("run", WithRun(func(c *Context) error {
		if _, err := fmt.Fprintln(c.io.ErrOut, "started"); err != nil {
			return err
		}
		return c.Progress(3, func(ctx context.Context, _ *Progress, counter *ProgressCounter) error {
			if err := os.WriteFile(os.Getenv("NABAT_PTY_READY"), []byte("1"), 0o600); err != nil { //nolint:gosec // parent passes this path
				return err
			}
			counter.Set(1)
			<-ctx.Done()
			return ctx.Err()
		}, WithTitle("Copy"), WithDelay(delay))
	})))
	err := app.RunArgs(context.Background(), "run")
	if errors.Is(err, context.Canceled) {
		return 0
	}
	fmt.Fprintf(os.Stderr, "child: %v\n", err)
	return 1
}
