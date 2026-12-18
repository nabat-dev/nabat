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
	"log/slog"
	"os"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"

	"nabat.dev/theme"
)

// Context is what each [RunFunc] receives: args, flags, the working directory,
// and the parent [App]. Read values with [Context.Bind] or [BindAs]. It
// forwards [context.Context] to the context from [App.Run]. Do not share it
// across goroutines or keep it after the handler returns. A progress question
// gets its own context for the prompt and must not keep that either.
type Context struct {
	ctx context.Context
	app *App
	cmd *cobra.Command

	// io is the parent [App]'s [IOStreams]. Use [Context.IO]. Print, Success,
	// Warn, Error, JSON, and Progress write through it and follow its color rules.
	io *IOStreams

	// cancelCommand cancels this run's command context. It is nil on a bare
	// Context, so Ctrl+C then cancels only the current operation.
	cancelCommand context.CancelFunc

	// displayedCancel is the cancel error this run already printed. The default
	// printer hides that error once, and only for this run.
	displayedCancel error

	logger          *slog.Logger
	args            []string
	passthroughArgs []string
	hasPassthrough  bool
	values          map[string]any
	set             map[string]bool // true = value came from arg/env/prompt, not a default
	interactive     bool
	dir             string // virtual working directory for this invocation
}

var _ context.Context = (*Context)(nil)

// Deadline reports the current deadline, if any.
func (c *Context) Deadline() (time.Time, bool) {
	if c == nil || c.ctx == nil {
		return time.Time{}, false
	}
	return c.ctx.Deadline()
}

// Done returns a channel closed when work should be canceled.
func (c *Context) Done() <-chan struct{} {
	if c == nil || c.ctx == nil {
		return nil
	}
	return c.ctx.Done()
}

// Err reports why Done was closed.
func (c *Context) Err() error {
	if c == nil || c.ctx == nil {
		return nil
	}
	return c.ctx.Err()
}

// Value looks up a value in the underlying Go context.
func (c *Context) Value(key any) any {
	if c == nil || c.ctx == nil {
		return nil
	}
	return c.ctx.Value(key)
}

// Context returns the underlying [context.Context]. Derive from this when
// calling [Context.SetContext]. Passing c itself loops forever.
func (c *Context) Context() context.Context {
	if c == nil || c.ctx == nil {
		return context.Background()
	}
	return c.ctx
}

// SetContext replaces the underlying [context.Context]. Use it from
// [App.OnPreRun] or [Command.OnPreRun] to attach request values. Derive from
// [Context.Context], not from c. [Context.Dir] stays as it is.
//
// Example:
//
//	c.SetContext(context.WithValue(c.Context(), key, val))
func (c *Context) SetContext(ctx context.Context) {
	c.ctx = ctx
}

// Args returns a copy of the positionals before "--". The slice is never nil.
// Tokens after "--" are in [Context.Passthrough].
//
// Example:
//
//	for _, name := range c.Args() {
//	    fmt.Println(name)
//	}
func (c *Context) Args() []string {
	out := make([]string, 0, len(c.args))
	return append(out, c.args...)
}

// Passthrough returns a copy of the tokens after "--", or an empty slice.
// The slice is never nil. [Context.HasPassthrough] reports whether "--" was
// present at all. Declare it with [WithPassthrough] so help mentions it.
//
// Example:
//
//	return run(c.Passthrough())
func (c *Context) Passthrough() []string {
	out := make([]string, 0, len(c.passthroughArgs))
	return append(out, c.passthroughArgs...)
}

// HasPassthrough reports whether "--" appeared on the command line, even when
// no tokens followed it. Pair with [Context.Passthrough] to read the tokens.
func (c *Context) HasPassthrough() bool {
	return c.hasPassthrough
}

// IsInteractive reports whether stdin/stdout are both terminals.
func (c *Context) IsInteractive() bool {
	return c.interactive
}

// Explicit reports whether the user set this arg or flag on the command line,
// in the environment, or at a prompt. A registered default alone does not count.
//
// Example:
//
//	if format == "json" && !c.Explicit("output") {
//	    format = "table"
//	}
func (c *Context) Explicit(name string) bool {
	if c == nil {
		return false
	}
	return c.set[name]
}

// IO returns the stdin/stdout/stderr bundle for this invocation. The result
// matches [App.IO] on the parent app and is never nil during a normal [RunFunc].
func (c *Context) IO() *IOStreams {
	if c == nil {
		return nil
	}
	return c.io
}

// discardLogger is what [Context.Logger] returns when none was set, so callers
// do not write to the process-wide slog default.
var discardLogger = slog.New(slog.DiscardHandler)

// Logger returns the structured logger for this invocation (extension,
// [WithLogger]/[App.SetLogger], or a discard logger by default).
func (c *Context) Logger() *slog.Logger {
	if c.logger != nil {
		return c.logger
	}
	return discardLogger
}

// Theme returns the app's resolved theme for this invocation.
// It matches [App.Theme] on the parent app.
//
// Example:
//
//	name := c.Theme().Name()
func (c *Context) Theme() theme.ResolvedTheme {
	if c == nil || c.app == nil {
		return theme.ResolvedTheme{}
	}
	return c.app.Theme()
}

// Style returns the lipgloss style for tok from the active theme.
// It is sugar for c.Theme().Style(tok).
func (c *Context) Style(tok theme.Token) lipgloss.Style {
	return c.Theme().Style(tok)
}

// Render returns s styled with tok. Writers drop that color for NO_COLOR and
// when the output is not a TTY.
//
// Example:
//
//	c.Printf("%s\n", c.Render(theme.StatusSuccess, "No changes."))
func (c *Context) Render(tok theme.Token, s string) string {
	return c.Style(tok).Render(s)
}

func (a *App) newContext(cmd *cobra.Command, args []string) (*Context, error) {
	goCtx := cmd.Context()
	if goCtx == nil {
		goCtx = context.Background()
	}

	var preDash, postDash []string
	hasPassthrough := false
	if n := cmd.ArgsLenAtDash(); n >= 0 {
		hasPassthrough = true
		preDash = append([]string(nil), args[:n]...)
		postDash = append([]string(nil), args[n:]...)
	} else {
		preDash = append([]string(nil), args...)
	}

	ctx := &Context{
		ctx:             goCtx,
		app:             a,
		cmd:             cmd,
		io:              a.io,
		args:            preDash,
		passthroughArgs: postDash,
		hasPassthrough:  hasPassthrough,
		values:          map[string]any{},
		set:             map[string]bool{},
		interactive:     a.io.IsInteractive(),
	}
	if cancel, ok := goCtx.Value(commandCancelKey{}).(context.CancelFunc); ok {
		ctx.cancelCommand = cancel
	}
	if attached, ok := dirFromContext(goCtx); ok {
		ctx.dir = attached
	} else {
		wd, err := os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("nabat: working directory: %w", err)
		}
		ctx.dir = wd
	}

	if err := a.resolveArgs(ctx); err != nil {
		return nil, err
	}
	if err := a.resolveFlags(ctx); err != nil {
		return nil, err
	}
	if a.cfg.logger != nil {
		ctx.logger = a.cfg.logger
	}
	return ctx, nil
}
