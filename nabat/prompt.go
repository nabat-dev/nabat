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
	"errors"
	"fmt"
	"os"
	"time"

	"charm.land/huh/v2"
)

// widgetMode selects which interactive widget is rendered for a string prompt.
// The default (zero value) is a single-line input widget.
type widgetMode int

const (
	widgetInput      widgetMode = iota // default: single-line text input
	widgetMultiline                    // multi-line text area (and optional external editor)
	widgetFilePicker                   // file-system browser
)

// promptConfig is the mutation target for every [FieldOption] helper. Each
// field maps 1:1 to a Huh widget option. The typed-seal mechanism on each
// [FieldOption] helper ensures only kind-appropriate fields are set at compile
// time; cross-kind misuse (e.g. [WithEditor] on a bool field) is a build error.
type promptConfig struct {
	// text is the title rendered above the prompt body. Set automatically
	// from the prompt's first positional argument by the ad-hoc prompts
	// and by [WithPrompt] for declarative args.
	text string

	// description is rendered as the small help line beneath the title.
	// Set via the second positional argument of [WithPrompt] / [WithFormField].
	description string

	// mode selects which widget is rendered for string fields.
	// Non-string fields ignore this field.
	mode widgetMode

	// placeholder is the greyed-out hint inside text-style inputs.
	// Populated by [WithHint]; takes a typed value rendered with fmt.Sprint.
	placeholder string

	// charLimit caps the number of characters accepted by string widgets.
	charLimit int

	// inline asks Huh to render the prompt as a single line where supported.
	inline bool

	// password switches Input widgets to masked echo.
	password bool

	// suggestions populates the autocomplete dropdown of Input widgets and
	// doubles as the choice list for select-style widgets driven by args.
	suggestions []string

	// affirmative / negative replace the default "Yes"/"No" labels on Confirm.
	affirmative string
	negative    string

	// filtering enables incremental filtering on Select / MultiSelect widgets.
	filtering bool

	// height bounds the visible row count of Select/MultiSelect lists.
	height int

	// limit caps how many items a MultiSelect lets the user pick.
	limit int

	// editor and friends configure the external editor for multiline mode.
	editor          bool
	editorCmd       string
	editorExtension string

	// allowedTypes / dirAllowed / currentDir configure the file-picker widget.
	// contextDir is the invocation [Context.Dir], used when currentDir is empty.
	allowedTypes []string
	dirAllowed   bool
	currentDir   string
	contextDir   string

	// showHidden / showSize / showPermissions are file-picker display flags.
	// Set by [WithShowHidden], [WithShowSize], [WithShowPermissions].
	showHidden      bool
	showSize        bool
	showPermissions bool

	// validate is a typed validation callback set by [WithValidate]. It
	// wraps the user's func(T) error via a type assertion closure.
	validate func(any) error

	// fallback / hasFallback supply a default to use when a prompt is
	// skipped because the program is non-interactive. Set by [WithDefault]
	// and [WithPrefill].
	fallback    any
	hasFallback bool

	// initial / hasInitial supply the starting value shown in the TTY
	// widget. Set by [WithInitial] and [WithPrefill]. Distinct from
	// fallback: initial seeds the interactive UI; fallback is returned
	// when the program is non-interactive.
	initial    any
	hasInitial bool

	// Confirm-specific bypass and type-to-confirm fields. Set by
	// [WithYes], [WithConfirmValue], [WithConfirmInput], [WithBypassHint].
	bypassYes    bool
	confirmValue string
	confirmInput string
	bypassHint   string

	// optionsFunc / optionsFuncBinds support dynamic select choices.
	// Set by [WithOptionsFunc]. Stored as any; the build closure casts back.
	optionsFunc      any
	optionsFuncBinds any
}

// applyInitial writes the interactive starting value into target when
// [WithInitial] or [WithPrefill] was set. A type mismatch is a no-op: the
// option applicator already stores a value of the correct T, so a mismatch
// indicates an internal wiring bug rather than caller input.
func applyInitial[T any](target *T, pc promptConfig) {
	if target == nil || !pc.hasInitial {
		return
	}
	v, ok := pc.initial.(T)
	if !ok {
		return
	}
	*target = v
}

// runPromptForm runs one Huh form. Outside a progress question it uses
// RunWithContext. Inside one, a live stderr TTY gets its own graceful
// program, and accessible or redirected stderr stays on line input.
func (c *Context) runPromptForm(form *huh.Form, fields []huh.Field, accessible bool, timeout time.Duration) error {
	if form == nil {
		return fmt.Errorf("%w: prompt form is nil", ErrInvalidOption)
	}
	if c == nil || c.io == nil {
		return fmt.Errorf("%w: prompt requires IO", ErrInvalidOption)
	}
	if os.Getenv("TERM") == "dumb" {
		accessible = true
	}
	form.WithInput(c.io.RawIn()).WithOutput(c.io.RawErrOut())
	if c.progressOperation() == nil {
		if err := c.Context().Err(); err != nil {
			return err
		}
		err := form.RunWithContext(c.Context())
		if errors.Is(err, huh.ErrTimeout) {
			if ctxErr := c.Context().Err(); ctxErr != nil {
				return ctxErr
			}
		}
		return err
	}
	if err := c.Context().Err(); err != nil {
		return err
	}
	if accessible || !c.io.IsStderrTTY() {
		return c.runAccessibleFields(fields, timeout)
	}
	return c.runProgressPrompt(form, timeout)
}

func (c *Context) runPromptField(field huh.Field) error {
	form := huh.NewForm(huh.NewGroup(field))
	c.app.applyHuhThemeForAdHocPrompt(form)
	return c.runPromptForm(form, []huh.Field{field}, false, 0)
}
