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
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"gopherly.dev/termio"
	"gopherly.dev/termio/colorprofile"

	"nabat.dev/theme"
)

type config struct {
	name      string
	envPrefix string

	// theme is the recipe a [WithTheme] / [WithCustomTheme] option installed.
	// It is resolved once per App at finalize time against the detected
	// [theme.Capabilities]; the result lands in resolvedTheme. The recipe
	// itself stays around so tests and tooling can re-resolve under
	// different capabilities without re-applying every option.
	//
	// Stored as [theme.Resolver] (interface) so [theme.Theme] (the common
	// declarative form) and bespoke programmatic resolvers both fit
	// without an extra union type. nil means no theme; finalize uses
	// the zero ResolvedTheme in that case, which renders as terminal
	// defaults.
	//
	// Multiple [WithTheme] / [WithCustomTheme] calls compose: the
	// last one wins. There is no mutual-exclusion check; the override
	// machinery in [WithThemeOverride] handles the "tweak one slot of
	// an installed theme" case without requiring a custom theme.
	theme theme.Resolver

	// themeOverrides holds [theme.Override] mutations registered via
	// [WithThemeOverride] (and friends). They apply to the resolved
	// theme at finalize time, after the resolver runs but before the
	// resulting [theme.ResolvedTheme] is locked in. Overrides only
	// apply when c.theme is a concrete [theme.Theme] (not a bespoke
	// [theme.Resolver]); the latter does its own resolution and the
	// catalog overrides have nowhere safe to land.
	themeOverrides []theme.Override

	// strictThemeRequirements promotes the missing-token warning
	// into a hard error returned from [New]. Default is warn-only:
	// the App writes the diagnostic to [IOStreams.ErrOut]
	// but lets construction succeed so an opinionated minimal
	// theme can still ship.
	strictThemeRequirements bool

	// resolvedTheme is the immutable token / accessor surface every consumer
	// reads from. It is populated by [App.finalize] just after IOStreams is
	// known and before any command runs; reads after that are race-free
	// because the value is never mutated.
	resolvedTheme theme.ResolvedTheme

	// rootSpec accumulates RootOption values applied directly to nabat.New(...).
	// Every RootOption value satisfies Option via [rootOpt.applyToConfig], which
	// writes into rootSpec. The root's *cobra.Command is built from rootSpec
	// inside [New].
	rootSpec *commandSpec

	// pendingCommands holds top-level subcommands declared via [WithCommand]
	// at the New(...) level. They are registered after the root command, help,
	// version, and extensions are wired up. Errors aggregate into a single
	// [*ConfigErrors] returned from [New].
	pendingCommands []*commandReg

	io         *IOStreams
	outProfile colorprofile.Profile

	logger *slog.Logger

	// errorHandler, when non-nil, replaces default CLI error printing in [App.Run].
	errorHandler func(error)

	// help is a built-in core feature; see help_options.go for the public
	// option surface, the helpConfig struct, and [App.registerHelp] for how
	// these fields drive registration. The pointer is never nil after
	// defaultConfig(); the --help flag is on by default and the `help`
	// subcommand is opt-in via [WithHelpCommand].
	help *helpConfig

	// version, when non-nil, enables the built-in version feature; see
	// version_options.go for the public option surface and [App.registerVersion]
	// for how this drives registration.
	version *versionConfig

	// completion, when non-nil, enables the built-in completion subcommand;
	// see completion_options.go for the public option surface and
	// [App.registerCompletion] for how this drives registration.
	completion *completionConfig

	// extensions are installed by [WithExtension] and run inside [New] after
	// the root command and core features (help, version, completion) are
	// wired up.
	extensions []Extension
}

func defaultConfig() (*config, error) {
	t, err := theme.Get(theme.Default)
	if err != nil {
		return nil, fmt.Errorf("nabat: defaultConfig: built-in default theme: %w", err)
	}
	env := os.Environ()
	policy := colorprofile.Detect(os.Stdout, env)
	return &config{
		theme:      t,
		io:         termio.System(termio.WithColorPolicy(policy)),
		outProfile: policy.Profile(),
		help:       defaultHelpConfig(),
		rootSpec:   &commandSpec{},
	}, nil
}

// finalize resolves the theme during [New]. A [theme.Theme] reports errors
// from [theme.Theme.ResolveErr]. Other resolvers do not.
func (c *config) finalize() error {
	caps := detectCapabilities(c.io, c.outProfile)

	var resolved theme.ResolvedTheme
	if c.theme != nil {
		if t, ok := c.theme.(theme.Theme); ok {
			if len(c.themeOverrides) > 0 {
				t = t.With(c.themeOverrides...)
			}
			r, err := t.ResolveErr(caps)
			if err != nil {
				return fmt.Errorf("nabat: %w", err)
			}
			resolved = r
		} else {
			// Bespoke resolvers self-resolve; we cannot apply
			// per-Palette overrides into an opaque Resolver without
			// breaking its contract. Surface this as a no-op
			// silently; the user opted into a custom resolver and
			// the override path is for the declarative Theme case.
			resolved = c.theme.Resolve(caps)
		}
	}
	c.resolvedTheme = resolved

	if reqErr := c.checkThemeRequirements(); reqErr != nil {
		return reqErr
	}

	return nil
}

// checkThemeRequirements checks core tokens and [ExtensionWithRequirements].
// It warns on stderr, or fails [New] when [WithStrictThemeRequirements] is set.
func (c *config) checkThemeRequirements() error {
	reqs := append([]theme.Requirement(nil), theme.CoreRequirements()...)
	for _, ext := range c.extensions {
		if er, ok := ext.(ExtensionWithRequirements); ok {
			reqs = append(reqs, er.ThemeRequires())
		}
	}
	if err := c.resolvedTheme.CheckRequirements(reqs); err != nil {
		if c.strictThemeRequirements {
			return fmt.Errorf("nabat: %w", err)
		}
		if c.io != nil {
			//nolint:errcheck // Best-effort warning; a stderr write failure here cannot meaningfully be surfaced.
			fmt.Fprintf(c.io.ErrOut, "nabat: warning: %v\n", err)
		}
	}
	return nil
}

func (c *config) validate() error {
	var errs ConfigErrors
	if c.name == "" {
		errs.AddErr(errors.New("nabat: app name cannot be empty"))
	}
	if c.io == nil {
		errs.AddErr(errors.New("nabat: IOStreams cannot be nil"))
	}
	if c.help != nil {
		if err := c.help.validate(); err != nil {
			errs.AddErr(err)
		}
	}
	if errs.HasIssues() {
		return &errs
	}
	return nil
}

// Option configures an [App] in [New] or [MustNew]. [RootOption] and
// [WithCommand] count. A [CommandOption] that is not a [RootOption], such as
// [WithHidden], belongs inside [WithCommand]. Nil is [ErrNilOption].
type Option interface {
	applyToConfig(*config) error
}

// optionFn turns a func(*config) error into an [Option].
type optionFn func(*config) error

func (f optionFn) applyToConfig(c *config) error { return f(c) }

// AppOptions joins options and applies them in order. A nil entry is
// [ErrNilOption].
func AppOptions(opts ...Option) Option {
	return optionFn(func(c *config) error {
		for i, o := range opts {
			if o == nil {
				return fmt.Errorf("%w: AppOptions at index %d", ErrNilOption, i)
			}
			if err := o.applyToConfig(c); err != nil {
				return err
			}
		}
		return nil
	})
}

// WithTheme sets a built-in theme by name. Prefer constants such as
// [theme.Dracula]. A plain string from a flag or env var also works. A later
// [WithTheme] or [WithCustomTheme] wins. Use [WithThemeOverride] for one token.
//
// Example:
//
//	New("myctl", WithTheme(theme.Dracula))
//
// An unknown name is a [*ConfigErrors] from [New] and lists the known names.
func WithTheme(name string) Option {
	return optionFn(func(c *config) error {
		t, err := theme.Get(name)
		if err != nil {
			return err
		}
		c.theme = t
		return nil
	})
}

// WithCustomTheme sets a [theme.Resolver]. A [theme.Theme] works as-is.
// A later theme option wins. Prefer [WithThemeOverride] for one token.
//
// Example:
//
//	app, err := nabat.New("myctl", nabat.WithCustomTheme(acmeTheme))
//
// A nil resolver is [ErrNilOption].
func WithCustomTheme(r theme.Resolver) Option {
	return optionFn(func(c *config) error {
		if r == nil {
			return fmt.Errorf("%w: WithCustomTheme resolver cannot be nil", ErrNilOption)
		}
		c.theme = r
		return nil
	})
}

// WithThemeOverride sets one token on the active theme. A later call for
// the same token wins. This covers every variant of a [theme.Theme] and is
// ignored for an opaque [theme.Recipe].
//
// Example:
//
//	nabat.New("myctl",
//	    nabat.WithTheme(theme.Dracula),
//	    nabat.WithThemeOverride(theme.StatusError, magenta),
//	)
func WithThemeOverride(t theme.Token, s lipgloss.Style) Option {
	return optionFn(func(c *config) error {
		c.themeOverrides = append(c.themeOverrides, theme.SetToken(t, s))
		return nil
	})
}

// WithThemeOverrides applies [theme.Override] values in order, like
// [WithThemeOverride]. A nil entry is [ErrNilOption].
func WithThemeOverrides(overrides ...theme.Override) Option {
	return optionFn(func(c *config) error {
		for i, o := range overrides {
			if o == nil {
				return fmt.Errorf("%w: WithThemeOverrides[%d] is nil", ErrNilOption, i)
			}
		}
		c.themeOverrides = append(c.themeOverrides, overrides...)
		return nil
	})
}

// WithStrictThemeRequirements makes a missing theme token fail [New] with
// [*ConfigErrors]. Otherwise the app prints a warning on stderr.
func WithStrictThemeRequirements() Option {
	return optionFn(func(c *config) error {
		c.strictThemeRequirements = true
		return nil
	})
}

// WithEnvPrefix sets the prefix for [WithEnv] keys. Fields without [WithEnv]
// ignore the environment. Keep the trailing underscore: "MYAPP_" plus "token"
// reads MYAPP_TOKEN.
//
// Example:
//
//	New("myctl", WithEnvPrefix("MYAPP_"))
func WithEnvPrefix(prefix string) Option {
	return optionFn(func(c *config) error {
		c.envPrefix = prefix
		return nil
	})
}

// WithIO replaces the app's [IOStreams]. Tests use [nabattest.NewIO].
// Production usually keeps [NewSystemIO]. Nil is [ErrNilOption].
//
// Example:
//
//	io, _, out, _ := nabattest.NewIO()
//	app := MustNew("myctl", WithIO(io))
//	// ... run app ...
//	require.Contains(t, out.String(), "deployed")
func WithIO(s *IOStreams) Option {
	return optionFn(func(c *config) error {
		if s == nil {
			return fmt.Errorf("%w: WithIO IOStreams cannot be nil", ErrNilOption)
		}
		c.io = s
		c.outProfile = colorprofile.Detect(s.RawOut(), os.Environ()).Profile()
		return nil
	})
}

// WithErrorHandler replaces the stderr text from [App.Run]. The handler gets
// the same error [App.Run] returns. The default is an "error:" line and
// "Run <command> --help for usage." Nil is [ErrNilOption].
func WithErrorHandler(fn func(error)) Option {
	return optionFn(func(c *config) error {
		if fn == nil {
			return fmt.Errorf("%w: WithErrorHandler handler cannot be nil", ErrNilOption)
		}
		c.errorHandler = fn
		return nil
	})
}

// WithLogger sets the logger from [Context.Logger]. Without this, or the
// logging extension, records are discarded. Nil is [ErrNilOption].
func WithLogger(l *slog.Logger) Option {
	return optionFn(func(c *config) error {
		if l == nil {
			return fmt.Errorf("%w: WithLogger logger cannot be nil", ErrNilOption)
		}
		c.logger = l
		return nil
	})
}

// App is the CLI for one binary. Build it with [New], add commands with
// [WithCommand] or [App.Command], and start it with [App.Run].
//
// Register commands before [App.Run]. After that, [App.Command] returns
// [ErrRegistrationFrozen]. Do not register from several goroutines.
type App struct {
	cfg *config

	root *cobra.Command

	// mu guards meta and globalPreRun while commands are still being registered.
	mu           sync.RWMutex
	meta         map[*cobra.Command]*commandSpec
	globalPreRun []func(*Context) error

	// io is the shared stdin, stdout, and stderr. Read it with [App.IO].
	// Set it with [WithIO].
	io         *IOStreams
	outProfile colorprofile.Profile

	// registrationFrozen is set on the first [App.Run]. Later [App.Command]
	// calls return [ErrRegistrationFrozen].
	registrationFrozen atomic.Bool
}

// addMeta stores spec for cmd while holding the lock.
func (a *App) addMeta(cmd *cobra.Command, spec *commandSpec) {
	a.mu.Lock()
	a.meta[cmd] = spec
	a.mu.Unlock()
}

// rollbackCommand undoes a child registration when [WithCommandInit] fails.
func (a *App) rollbackCommand(parent, cmd *cobra.Command) {
	parent.RemoveCommand(cmd)
	a.mu.Lock()
	delete(a.meta, cmd)
	a.mu.Unlock()
}

// globalHooks copies the pre-run hooks so the caller can iterate without the lock.
func (a *App) globalHooks() []func(*Context) error {
	a.mu.RLock()
	out := append([]func(*Context) error(nil), a.globalPreRun...)
	a.mu.RUnlock()
	return out
}

// AppSurface is what an extension sees in [Extension.Init]. It is a subset of
// [*App], and [*App] implements it.
type AppSurface interface {
	// Command registration
	Command(name string, opts ...CommandOption) (*Command, error)
	MustCommand(name string, opts ...CommandOption) *Command
	OnPreRun(fn func(*Context) error) error

	// Identity
	Name() string
	EnvPrefix() string

	// Output handles
	IO() *IOStreams
	Theme() theme.ResolvedTheme
	SetLogger(l *slog.Logger)

	// UnsafeRoot is for extensions that walk the command tree, such as man
	// pages. Prefer the methods above.
	UnsafeRoot() *cobra.Command
}

// Extension adds commands, hooks, or a logger during [New] via [WithExtension].
// Init runs after help, version, and completion. Use [AppSurface], and do not
// change the root or commands you did not create. [fmt.Stringer] names the
// extension in errors.
type Extension interface {
	fmt.Stringer
	Init(AppSurface) error
}

// AsExtension registers fn to run during [New]. Prefer [WithExtension] for a
// packaged extension. Nil fn is [ErrNilOption].
func AsExtension(name string, fn func(AppSurface) error) Option {
	return optionFn(func(c *config) error {
		if fn == nil {
			return fmt.Errorf("%w: AsExtension(%q): fn cannot be nil", ErrNilOption, name)
		}
		c.extensions = append(c.extensions, inlineExtension{name: name, fn: fn})
		return nil
	})
}

type inlineExtension struct {
	name string
	fn   func(AppSurface) error
}

func (e inlineExtension) String() string { return e.name }

func (e inlineExtension) Init(a AppSurface) error { return e.fn(a) }

// ExtensionWithRequirements is an [Extension] that names the theme tokens it
// reads. [New] warns, or fails under [WithStrictThemeRequirements], when those
// tokens are missing.
type ExtensionWithRequirements interface {
	Extension
	ThemeRequires() theme.Requirement
}

// WithExtension installs an [Extension] during [New], in order. Pass the pair
// from constructors such as manpage.New.
//
// Example:
//
//	New("myctl",
//	    WithExtension(manpage.New()),
//	    WithExtension(logging.New()),
//	)
//
// A constructor error is returned as-is. A nil extension is [ErrNilOption].
// [Extension.Init] errors come back from [New].
func WithExtension(ext Extension, err error) Option {
	return optionFn(func(c *config) error {
		if err != nil {
			return err
		}
		if ext == nil {
			return fmt.Errorf("%w: WithExtension: extension cannot be nil", ErrNilOption)
		}
		c.extensions = append(c.extensions, ext)
		return nil
	})
}

// SetLogger sets the logger from [Context.Logger]. Prefer [WithLogger] when
// constructing the app. Nil discards. Call it before [App.Run].
func (a *App) SetLogger(l *slog.Logger) {
	a.cfg.logger = l
}

// UnsafeRoot returns the root [*cobra.Command]. Prefer [App.Command] for
// normal work.
func (a *App) UnsafeRoot() *cobra.Command {
	return a.root
}

// Theme returns the resolved theme from [WithTheme], [WithCustomTheme], or
// the default.
func (a *App) Theme() theme.ResolvedTheme {
	return a.cfg.resolvedTheme
}

// Name returns the name passed to [New].
func (a *App) Name() string {
	return a.cfg.name
}

// EnvPrefix returns the prefix from [WithEnvPrefix], or UPPER(name)+"_".
func (a *App) EnvPrefix() string {
	return a.cfg.envPrefix
}

// IO returns this app's streams. It is never nil after [New] succeeds.
func (a *App) IO() *IOStreams {
	return a.io
}

// NewBareContext returns a [*Context] with this app's streams and theme, and
// no command. Use it outside a [RunFunc]. Tests should use [nabattest.Context].
// [Context.Dir] is the working directory, or empty if [os.Getwd] fails.
func (a *App) NewBareContext() *Context {
	if a == nil {
		return nil
	}
	ctx := &Context{
		ctx:         context.Background(),
		app:         a,
		io:          a.io,
		values:      map[string]any{},
		set:         map[string]bool{},
		interactive: false,
	}
	if a.io != nil {
		ctx.interactive = a.io.IsInteractive()
	}
	if a.cfg.logger != nil {
		ctx.logger = a.cfg.logger
	}
	if wd, err := os.Getwd(); err == nil {
		ctx.dir = wd
	}
	return ctx
}

// OnPreRun registers a hook that runs before every command handler.
// [ErrHandled] skips the rest and [App.Run] returns nil. Nil fn is
// [ErrNilOption].
func (a *App) OnPreRun(fn func(*Context) error) error {
	if fn == nil {
		return fmt.Errorf("%w: OnPreRun: fn cannot be nil", ErrNilOption)
	}
	a.mu.Lock()
	a.globalPreRun = append(a.globalPreRun, fn)
	a.mu.Unlock()
	return nil
}

// New builds an [App]. name is the root command and the default env prefix
// (uppercased plus "_") unless [WithEnvPrefix] sets one.
//
// Example:
//
//	app, err := nabat.New("myctl",
//	    nabat.WithTheme(theme.Dracula),
//	    nabat.WithCommand("deploy", nabat.WithRun(deploy)),
//	)
//
// Errors include [ErrNilOption], [*ConfigErrors], bad options, flag
// registration, and extension Init.
func New(name string, opts ...Option) (*App, error) {
	cfg, cfgErr := defaultConfig()
	if cfgErr != nil {
		return nil, cfgErr
	}
	cfg.name = name
	cfg.envPrefix = strings.ToUpper(name) + "_"

	var configErrs ConfigErrors
	for i, opt := range opts {
		if opt == nil {
			configErrs.AddErr(fmt.Errorf("%w at index %d", ErrNilOption, i))
			continue
		}
		if err := opt.applyToConfig(cfg); err != nil {
			configErrs.AddErr(fmt.Errorf("nabat: option at index %d: %w", i, err))
		}
	}
	if err := cfg.validate(); err != nil {
		if cErrs, ok := errors.AsType[*ConfigErrors](err); ok {
			for _, issue := range cErrs.Unwrap() {
				configErrs.AddErr(issue)
			}
		} else {
			configErrs.AddErr(err)
		}
	}
	if configErrs.HasIssues() {
		return nil, &configErrs
	}

	// Resolve the theme recipe against the IO bundle's capabilities.
	// finalize MUST run after every option has been applied (so the right
	// resolver is in cfg.theme and the right IO is in cfg.io) and BEFORE any
	// command, extension, or pre-run hook can read Theme(). Storing the
	// result on cfg means every later reader (including tests that swap
	// IOStreams via WithIO at construction) sees the same immutable view.
	if err := cfg.finalize(); err != nil {
		return nil, err
	}

	rootSpec := cfg.rootSpec
	if err := validateUniqueNames(rootSpec, "root command"); err != nil {
		return nil, err
	}

	root := &cobra.Command{
		Use:           buildUseString(cfg.name, rootSpec.args, rootSpec.passthrough),
		Short:         rootSpec.description,
		Long:          rootSpec.longDescription,
		Aliases:       rootSpec.aliases,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	app := &App{
		cfg:        cfg,
		root:       root,
		meta:       make(map[*cobra.Command]*commandSpec),
		io:         cfg.io,
		outProfile: cfg.outProfile,
	}
	app.addMeta(root, rootSpec)

	root.SetOut(app.io.Out)
	root.SetErr(app.io.ErrOut)
	root.SetIn(app.io.In)

	// PersistentPreRunE on the root runs once for every invoked command and
	// is the single execution point for global pre-run hooks. It builds the
	// per-invocation [Context] and propagates it (along with any short-circuit
	// signal from a hook returning [ErrHandled]) via the Cobra command's context
	// so [App.attachRunE] can retrieve it without a separate sync.Map.
	root.PersistentPreRunE = func(cobraCmd *cobra.Command, args []string) error {
		nctx, err := app.newContext(cobraCmd, args)
		if err != nil {
			return err
		}
		current := cobraCmd.Context()
		ownedCopy := cobraCmd != app.root && current == app.root.Context()
		state := &runState{ctx: nctx, ownedCopy: ownedCopy, prior: current}
		for _, fn := range app.globalHooks() {
			if hookErr := fn(nctx); hookErr != nil {
				if errors.Is(hookErr, ErrHandled) {
					state.handled = true
					cobraCmd.SetContext(context.WithValue(current, runStateKey{}, state))
					return nil
				}
				return hookErr
			}
		}
		cobraCmd.SetContext(context.WithValue(current, runStateKey{}, state))
		return nil
	}

	if err := app.registerHelp(); err != nil {
		return nil, err
	}
	if err := app.registerVersion(); err != nil {
		return nil, err
	}
	if err := app.registerCompletion(); err != nil {
		return nil, err
	}

	for i := range rootSpec.flags {
		if regErr := registerFlagOnCommand(root, rootSpec.flags[i], cfg.envPrefix); regErr != nil {
			return nil, regErr
		}
	}
	if err := app.finalizeCommand(root, rootSpec); err != nil {
		return nil, err
	}

	rootWrapper := &Command{app: app, cobra: root, spec: rootSpec}
	for i, hook := range rootSpec.commandInitHooks {
		if hook == nil {
			return nil, fmt.Errorf("%w: root command: WithCommandInit/WithRootInit at index %d is nil", ErrNilOption, i)
		}
		if hookErr := hook(rootWrapper); hookErr != nil {
			return nil, fmt.Errorf("nabat: root command: WithCommandInit: %w", hookErr)
		}
	}

	for _, ext := range cfg.extensions {
		if err := ext.Init(app); err != nil {
			return nil, fmt.Errorf("nabat: extension %s: %w", ext, err)
		}
	}

	// Register declarative subcommands. Both the root spec's children (any
	// WithCommand passed inside another RootOption position) and pending
	// top-level commands (WithCommand passed directly to New) flatten under
	// the root. Errors aggregate into one *ConfigErrors so users see every
	// problem at once.
	if err := app.registerPending(rootSpec.children); err != nil {
		return nil, err
	}
	if err := app.registerPending(cfg.pendingCommands); err != nil {
		return nil, err
	}

	if err := app.validate(); err != nil {
		return nil, err
	}

	return app, nil
}

// registerPending registers pending subcommands under the root, including
// nested children. Errors collect into one [*ConfigErrors].
func (a *App) registerPending(regs []*commandReg) error {
	if len(regs) == 0 {
		return nil
	}
	var errs ConfigErrors
	a.registerPendingUnder(a.root, regs, &errs)
	if errs.HasIssues() {
		return &errs
	}
	return nil
}

// registerPendingUnder is the recursive worker for [App.registerPending]. It
// registers each entry of regs as a child of parent and recurses into the
// new command's own children. Aggregates failures into errs without
// short-circuiting so callers see every problem in one report.
func (a *App) registerPendingUnder(parent *cobra.Command, regs []*commandReg, errs *ConfigErrors) {
	for _, reg := range regs {
		cmd, err := a.newCommand(parent, reg.name, reg.opts...)
		if err != nil {
			errs.AddErr(err)
			continue
		}
		a.registerPendingUnder(cmd.cobra, cmd.spec.children, errs)
	}
}

func (a *App) validate() error {
	var errs ConfigErrors
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		children := cmd.Commands()
		if len(children) == 0 {
			return
		}
		seenNames := map[string]bool{}
		for _, child := range children {
			if seenNames[child.Name()] {
				errs.AddErr(fmt.Errorf("nabat: command %q: duplicate child command name %q", cmd.Name(), child.Name()))
			}
			seenNames[child.Name()] = true
		}

		shortSeen := map[string]string{}
		cmd.PersistentFlags().VisitAll(func(fl *pflag.Flag) {
			if fl.Shorthand == "" {
				return
			}
			if prev, ok := shortSeen[fl.Shorthand]; ok && prev != fl.Name {
				errs.AddErr(fmt.Errorf("nabat: command %q: persistent shorthand -%s conflicts between --%s and --%s", cmd.Name(), fl.Shorthand, prev, fl.Name))
			} else {
				shortSeen[fl.Shorthand] = fl.Name
			}
		})

		for _, child := range children {
			walk(child)
		}
	}
	walk(a.root)

	if errs.HasIssues() {
		return &errs
	}
	return nil
}

// validateUniqueNames reports an error when args and flags share a name in the
// given spec. commandPath is used in the error message ("root command" or
// `command "name"`).
func validateUniqueNames(spec *commandSpec, commandPath string) error {
	names := make(map[string]string, len(spec.args)+len(spec.flags))
	for _, in := range spec.args {
		names[in.name] = "arg"
	}
	for _, fl := range spec.flags {
		if prev, exists := names[fl.name]; exists {
			return fmt.Errorf("nabat: %s: name %q is used by both %s and flag: %w", commandPath, fl.name, prev, ErrArgFlagNameCollision)
		}
		names[fl.name] = "flag"
	}
	return nil
}

// renderMarkdown renders markdown with glamour on a TTY, or returns
// content unchanged otherwise. Style order: notty, [theme.ResolvedTheme.Glamour],
// then the "dark" preset as a last resort for an empty ResolvedTheme.
func (a *App) renderMarkdown(content string) string {
	if content == "" {
		return ""
	}

	rt := a.cfg.resolvedTheme

	var styleOpt glamour.TermRendererOption
	switch {
	case !a.io.IsStdoutTTY():
		styleOpt = glamour.WithStylePath("notty")
	default:
		if cfg := rt.Glamour(); cfg != nil {
			styleOpt = glamour.WithStyles(*cfg)
		} else {
			styleOpt = glamour.WithStylePath("dark")
		}
	}

	r, err := glamour.NewTermRenderer(
		styleOpt,
		glamour.WithWordWrap(a.io.TerminalWidth()),
		glamour.WithPreservedNewLines(),
	)
	if err != nil {
		return content
	}
	out, err := r.Render(content)
	if err != nil {
		return content
	}
	return out
}

// MustNew is [New], but it panics on failure. Use [New] in tests and libraries.
func MustNew(name string, opts ...Option) *App {
	a, err := New(name, opts...)
	if err != nil {
		panic(fmt.Errorf("nabat initialization failed: %w", err))
	}
	return a
}

// Command adds a subcommand under the root. On error nothing is registered.
// Prefer [WithCommand] inside [New] when you want one combined error. It can
// return [ErrRegistrationFrozen], [ErrNilOption], [ErrArgFlagNameCollision],
// or a name or option error.
func (a *App) Command(name string, opts ...CommandOption) (*Command, error) {
	if a.registrationFrozen.Load() {
		return nil, ErrRegistrationFrozen
	}
	return a.newCommand(a.root, name, opts...)
}

// MustCommand is [App.Command], but it panics. A panic here is a programmer bug.
func (a *App) MustCommand(name string, opts ...CommandOption) *Command {
	c, err := a.Command(name, opts...)
	if err != nil {
		panic(fmt.Errorf("nabat: %w", err))
	}
	return c
}

// useProcessSignals is true in a real process. Tests turn it off because
// [signal.Notify] inside a synctest bubble panics: the runtime signal
// goroutine lives outside the bubble. A subprocess that must see SIGINT
// or SIGTERM turns it back on before Run.
var useProcessSignals = true

// Run parses [os.Args] and runs the matching command. ctx is the parent for
// each [RunFunc]. On failure it prints an error and a help hint, unless
// [WithErrorHandler] is set.
func (a *App) Run(ctx context.Context) error { //nolint:contextcheck // both branches derive from ctx; tests skip signal.Notify
	if ctx == nil {
		ctx = context.Background()
	}
	var signalCtx context.Context
	var stopSignals context.CancelFunc
	if useProcessSignals {
		signalCtx, stopSignals = signal.NotifyContext(ctx, os.Interrupt)
	} else {
		signalCtx, stopSignals = context.WithCancel(ctx)
	}
	defer stopSignals()

	commandCtx, cancelCommand := context.WithCancel(signalCtx)
	defer cancelCommand()
	commandCtx = context.WithValue(commandCtx, commandCancelKey{}, cancelCommand)

	a.registrationFrozen.Store(true)
	var selected *cobra.Command
	defer func() { a.releaseRunContext(selected) }()

	var err error
	selected, err = a.root.ExecuteContextC(commandCtx)
	// Defers have not run. Cleanup must not decide this result.
	if err == nil {
		err = commandCtx.Err()
	}
	if err != nil {
		if a.cfg.errorHandler != nil {
			a.cfg.errorHandler(err)
		} else {
			printCmd := selected
			if printCmd == nil {
				printCmd = a.root
			}
			a.printError(printCmd, err)
		}
	}
	return err
}

// releaseRunContext drops the context Nabat put on the selected command.
// An outside context is put back. The root is replaced on the next run.
func (a *App) releaseRunContext(cmd *cobra.Command) {
	if cmd == nil || cmd == a.root || cmd.Context() == nil {
		return
	}
	current := cmd.Context()
	if current == a.root.Context() {
		cmd.SetContext(nil) //nolint:staticcheck // cobra clears a command context with nil
		return
	}
	state, ok := current.Value(runStateKey{}).(*runState)
	if !ok || state == nil {
		return
	}
	if state.ownedCopy {
		cmd.SetContext(nil) //nolint:staticcheck // cobra clears a command context with nil
		return
	}
	cmd.SetContext(state.prior)
}

// RunArgs is [App.Run] with explicit args. Do not call it on the same [App]
// from two goroutines.
func (a *App) RunArgs(ctx context.Context, args ...string) error {
	a.root.SetArgs(args)
	defer a.root.SetArgs(nil)
	return a.Run(ctx)
}

func (a *App) printError(cmd *cobra.Command, err error) {
	if err == nil {
		return
	}
	if _, same := inspectCancel(err, displayedCancel(cmd)); same {
		return
	}
	out := &writer{w: a.io.ErrOut}
	errStyle := a.cfg.resolvedTheme.Style(theme.StatusError)
	msg := formatUserError(err)
	rt := a.cfg.resolvedTheme
	muted := rt.Style(theme.TextMuted)
	accent := rt.Style(theme.AccentPrimary)
	out.printf("%s %s\n", errStyle.Render("error:"), msg)
	out.printf("%s %s %s\n",
		muted.Render("Run"),
		accent.Render(cmd.CommandPath()+" --help"),
		muted.Render("for usage."),
	)
}

// formatUserError drops a leading "nabat: " from the outer message. Wrapped
// causes stay in the text.
func formatUserError(err error) string {
	msg := err.Error()
	const prefix = "nabat: "
	if after, ok := strings.CutPrefix(msg, prefix); ok {
		return after
	}
	return msg
}

// runStateKey is the context key for [runState].
type runStateKey struct{}

// commandCancelKey is the context key for this run's cancel function.
type commandCancelKey struct{}

// runState carries this run's [Context] from PersistentPreRunE to RunE.
// ownedCopy and prior say how to restore the command context afterward.
type runState struct {
	ctx       *Context
	handled   bool
	ownedCopy bool
	prior     context.Context
}

// attachRunE sets cmd.RunE. A global [ErrHandled] skips the handler. A command
// with no handler and no hooks prints help.
func (a *App) attachRunE(cmd *cobra.Command, spec *commandSpec) {
	hasSpecHooks := len(spec.preRun) > 0 || len(spec.validations) > 0 || len(spec.postRun) > 0
	cmd.RunE = func(cobraCmd *cobra.Command, args []string) error {
		state, ok := cobraCmd.Context().Value(runStateKey{}).(*runState)
		if !ok || state == nil {
			// Defensive: unreachable in a normally-built App because every
			// command tree is rooted at a.root whose PersistentPreRunE always
			// fires first and sets the state.
			ctx, err := a.newContext(cobraCmd, args)
			if err != nil {
				return err
			}
			state = &runState{ctx: ctx}
		}
		if state.handled {
			return nil
		}
		ctx := state.ctx

		// Discovery UX: command with no run and no spec hooks falls back to
		// help once global hooks have had their chance to short-circuit.
		if spec.run == nil && !hasSpecHooks {
			return cobraCmd.Help()
		}
		for _, fn := range spec.preRun {
			if hookErr := fn(ctx); hookErr != nil {
				if errors.Is(hookErr, ErrHandled) {
					return nil
				}
				return hookErr
			}
		}
		for _, fn := range spec.validations {
			if validateErr := fn(ctx); validateErr != nil {
				return validateErr
			}
		}
		var runErr error
		if spec.run != nil {
			runErr = spec.run(ctx)
		}
		for _, fn := range spec.postRun {
			if postErr := fn(ctx); postErr != nil && runErr == nil {
				runErr = postErr
			}
		}
		return runErr
	}
}
