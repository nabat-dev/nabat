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
	"sort"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/spinner"

	"nabat.dev/theme"
)

// statusConfig holds the resolved configuration for a [Context.Status] call.
type statusConfig struct {
	title       string
	success     string
	columns     []string
	spinnerType SpinnerType
	icons       Icons
	noElapsed   bool
	delay       time.Duration
	delaySet    bool
}

// WithTitle sets the header title for [Context.Spinner] or [Context.Status].
// For Status it appears above the rows with an animated spinner while the work
// function runs and a completion icon when it returns. For Spinner it is the
// initial animated line (and the plain line printed in the non-TTY path).
//
// Example:
//
//	c.Spinner(fn, nabat.WithTitle("Deploying"))
//	c.Status(fn, nabat.WithTitle("Deploying"))
func WithTitle(title string) LiveOption {
	return sharedOption{
		spinnerFn:  func(c *spinnerConfig) error { c.title = title; return nil },
		statusFn:   func(c *statusConfig) error { c.title = title; return nil },
		progressFn: func(c *progressConfig) error { c.title = title; return nil },
	}
}

// WithColumns sets status column headers for the label and Set() cells.
// An "AGE" header is appended unless [WithoutElapsed] is set.
//
// Example:
//
//	c.Status(fn, WithTitle("Events"), WithColumns("OBJECT", "REASON", "MESSAGE"))
func WithColumns(names ...string) StatusOption {
	return statusOnlyOption(func(c *statusConfig) error {
		c.columns = append([]string(nil), names...)
		return nil
	})
}

// WithoutElapsed suppresses the auto-generated elapsed time column from the
// status display. When set, the "AGE" header is also omitted when
// [WithColumns] is in use.
func WithoutElapsed() StatusOption {
	return statusOnlyOption(func(c *statusConfig) error {
		c.noElapsed = true
		return nil
	})
}

// WithStatusIcons overrides the default row state icons for a [Context.Status]
// call. Only the non-empty fields in icons are used; empty fields keep their
// built-in defaults ("✓", "✗", "!", "•").
//
// Example:
//
//	c.Status(fn, nabat.WithStatusIcons(nabat.Icons{
//	    Success: "+",
//	    Error:   "x",
//	}))
func WithStatusIcons(icons Icons) StatusOption {
	return statusOnlyOption(func(c *statusConfig) error {
		c.icons = icons
		return nil
	})
}

// Status is the live handle passed to [Context.Status]. Use [Status.Row],
// [Status.SetTitle], and [Status.SetCompletion]. Row is safe for concurrent
// use; a snapshot may miss rows added mid-collection until the next tick.
type Status struct {
	mu          sync.Mutex
	headerTitle string
	closed      bool
	rows        []*StatusRow          // insertion-ordered
	rowIdx      map[string]*StatusRow // key -> row
	icons       Icons
	start       time.Time
	completion  *RowState // nil = derive from fn error
}

// SetTitle replaces the header title. It is safe to call from any goroutine;
// last writer wins. Only meaningful when [WithTitle] was used. A call after
// the work function returns is a harmless no-op.
func (s *Status) SetTitle(title string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.headerTitle = title
}

// SetCompletion sets the header icon used after a successful callback.
// Failure and cancellation keep their own icons. A success message is shown
// only when the chosen state is [RowSuccess]. It is safe to call from any
// goroutine; last writer wins. A call after the callback returns does nothing.
func (s *Status) SetCompletion(state RowState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.completion = &state
}

func (s *Status) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, r := range s.rows {
		r.mu.Lock()
		r.closed = true
		r.mu.Unlock()
	}
}

func (s *Status) getTitle() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.headerTitle
}

// Row returns the keyed row, creating it on first use. The key is for
// dedup only; set the visible label with [StatusRow.Label]. Safe for
// concurrent use.
//
// Example:
//
//	st.Row(id).Label(obj).Set(reason, msg).Warn()
func (s *Status) Row(key string) *StatusRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.rowIdx[key]; ok {
		return r
	}
	if s.rowIdx == nil {
		s.rowIdx = make(map[string]*StatusRow)
	}
	r := &StatusRow{
		key:     key,
		created: time.Now(),
		closed:  s.closed,
	}
	if s.closed {
		return r
	}
	s.rows = append(s.rows, r)
	s.rowIdx[key] = r
	return r
}

// rowSnapshots returns point-in-time copies of visible rows in display order.
// Hidden rows are excluded. Rows with a priority are sorted first (ascending),
// then unprioritized rows follow in insertion order.
func (s *Status) rowSnapshots() []rowSnapshot {
	s.mu.Lock()
	rows := append([]*StatusRow(nil), s.rows...)
	s.mu.Unlock()

	// Separate prioritized and unprioritized visible rows.
	// priority is copied under the row lock so sort does not race with
	// concurrent [StatusRow.Priority] writers.
	type indexed struct {
		row      *StatusRow
		insertID int
		priority int
	}
	var prioritized, unprioritized []indexed
	for i, r := range rows {
		r.mu.Lock()
		hidden := r.hidden
		var (
			hasPrio bool
			prioVal int
		)
		if r.priority != nil {
			hasPrio = true
			prioVal = *r.priority
		}
		r.mu.Unlock()
		if hidden {
			continue
		}
		if hasPrio {
			prioritized = append(prioritized, indexed{r, i, prioVal})
		} else {
			unprioritized = append(unprioritized, indexed{r, i, 0})
		}
	}

	// Sort prioritized rows by priority value, preserving insertion order on ties.
	sort.SliceStable(prioritized, func(a, b int) bool {
		if prioritized[a].priority != prioritized[b].priority {
			return prioritized[a].priority < prioritized[b].priority
		}
		return prioritized[a].insertID < prioritized[b].insertID
	})

	ordered := make([]*StatusRow, 0, len(prioritized)+len(unprioritized))
	for _, x := range prioritized {
		ordered = append(ordered, x.row)
	}
	for _, x := range unprioritized {
		ordered = append(ordered, x.row)
	}

	snaps := make([]rowSnapshot, 0, len(ordered))
	for _, r := range ordered {
		snaps = append(snaps, r.snapshot())
	}
	return snaps
}

// headerState chooses the header icon. Failure and cancellation win over
// [Status.SetCompletion]. On success, an explicit completion is used, then
// [RowSuccess]. Row states do not bubble up to the header.
func (s *Status) headerState(kind resultKind) RowState {
	switch kind {
	case kindFailure:
		return RowError
	case kindCancel:
		return RowWarning
	}
	s.mu.Lock()
	comp := s.completion
	s.mu.Unlock()
	if comp != nil {
		return *comp
	}
	return RowSuccess
}

// headerDecision is the one final header: icon state and the text beside it.
// A success message is used only for [RowSuccess]. Failure without a title
// uses a short fallback so the line is not an icon alone.
func (s *Status) headerDecision(kind resultKind, success string) (RowState, string) {
	title := s.getTitle()
	switch kind {
	case kindFailure:
		if title == "" {
			return RowError, "Failed"
		}
		return RowError, title
	case kindCancel:
		if title == "" {
			return RowWarning, "Canceled"
		}
		return RowWarning, cancelLabel(title)
	}
	state := s.headerState(kindSuccess)
	msg := title
	if state == RowSuccess && success != "" {
		msg = success
	}
	return state, msg
}

// headerColumns builds the column header row for rendering.
// Returns nil when no columns were configured.
func headerColumns(columns []string, noElapsed bool) []string {
	if len(columns) == 0 {
		return nil
	}
	out := append([]string(nil), columns...)
	if !noElapsed {
		out = append(out, "AGE")
	}
	return out
}

// renderPlainTable returns an aligned plain-text table of all visible rows
// with no ANSI styling. Used by the non-TTY fallback path.
func (s *Status) renderPlainTable(cfg *statusConfig) string {
	snaps := s.rowSnapshots()
	if len(snaps) == 0 {
		return ""
	}

	headers := headerColumns(cfg.columns, cfg.noElapsed)
	widths := computeColumnWidths(snaps, cfg.noElapsed)

	// Expand widths to cover header labels too.
	if len(headers) > 0 {
		for i, h := range headers {
			w := visibleWidth(h)
			if i >= len(widths) {
				widths = append(widths, w)
			} else if w > widths[i] {
				widths[i] = w
			}
		}
	}

	var sb strings.Builder

	// Header row.
	if len(headers) > 0 {
		// Indent to match the icon+space prefix of data rows: " " + icon(1) + "  " = 4.
		sb.WriteString("    ")
		for i, h := range headers {
			w := 0
			if i < len(widths) {
				w = widths[i]
			}
			sb.WriteString(padRight(h, w))
			if i < len(headers)-1 {
				sb.WriteString("  ")
			}
		}
		sb.WriteString("\n")
	}

	// Data rows.
	for _, snap := range snaps {
		icon := resolvedIcon(snap, cfg.icons)
		sb.WriteString(" ")
		sb.WriteString(icon)
		sb.WriteString("  ")
		cols := rowColumns(snap, cfg.noElapsed)
		for i, col := range cols {
			w := 0
			if i < len(widths) {
				w = widths[i]
			}
			sb.WriteString(padRight(col, w))
			if i < len(cols)-1 {
				sb.WriteString("  ")
			}
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

// Status runs fn with a live multi-row status display on stderr.
// On a TTY, fn runs while the UI animates, and Status returns after fn
// returns. Non-TTY output writes the title once, then a final table.
// The header follows the callback outcome. Row states stay on their rows.
// Bad options yield [*ConfigErrors].
//
// Example:
//
//	return c.Status(func(ctx context.Context, st *Status) error {
//	    st.Row("build").Set("compiling").Success()
//	    return nil
//	}, WithTitle("Deploy"))
func (c *Context) Status(fn func(context.Context, *Status) error, opts ...StatusOption) error {
	cfg := &statusConfig{spinnerType: SpinnerDots()}
	var errs ConfigErrors
	for i, opt := range opts {
		if opt == nil {
			errs.AddErr(fmtErrInvalidOption("status option", i))
			continue
		}
		if err := opt.applyStatus(cfg); err != nil {
			errs.AddErr(err)
		}
	}
	if fn == nil {
		errs.AddErr(fmt.Errorf("%w: status callback is nil", ErrInvalidOption))
	}
	if errs.HasIssues() {
		return &errs
	}

	parent, ctx, cancel, err := c.startOperation()
	if err != nil {
		return err
	}
	defer cancel()
	c.clearDisplayedCancel()

	handle := &Status{
		headerTitle: cfg.title,
		icons:       cfg.icons,
		start:       time.Now(),
	}
	delay := defaultSpinnerDelay
	if cfg.delaySet {
		delay = cfg.delay
	}

	if !c.io.IsStderrTTY() {
		if cfg.title != "" {
			if _, titleErr := fmt.Fprintln(c.io.ErrOut, cfg.title); titleErr != nil {
				return titleErr
			}
		}
		fnErr := fn(ctx, handle)
		handle.close()
		return c.finishPlainStatus(handle, cfg, parent, ctx, fnErr)
	}

	result := newOperationResult()
	go func() {
		fnErr := fn(ctx, handle)
		handle.close()
		result.complete(fnErr)
	}()

	fnErr, ready := waitLive(ctx, result, delay)
	if ready {
		return c.finishFastStatus(handle, cfg, parent, ctx, cancel, result, fnErr)
	}

	model := c.newStatusProgram(handle, cfg, parent, ctx, cancel, result)
	final, sink, runErr := c.runTea(cancel, model)
	return c.settleTea(parent, ctx, cancel, result, final, sink, runErr)
}

func (c *Context) newStatusProgram(handle *Status, cfg *statusConfig, parent, op context.Context, cancel context.CancelFunc, result *operationResult) statusModel {
	rt := c.app.Theme()
	info := rt.Style(theme.StatusInfo)
	return newStatusModel(
		c,
		spinner.New(
			spinner.WithSpinner(spinner.Spinner(cfg.spinnerType)),
			spinner.WithStyle(info),
		),
		handle,
		cfg,
		info,
		rt.Style(theme.StatusActive),
		rt,
		parent,
		op,
		cancel,
		result,
	)
}

func (c *Context) finishPlainStatus(handle *Status, cfg *statusConfig, parent, op context.Context, fnErr error) error {
	parentErr, opErr := parent.Err(), op.Err()
	classified, kind := classifyDisplay(fnErr, nil, parentErr, opErr)
	var b strings.Builder
	if table := handle.renderPlainTable(cfg); table != "" {
		b.WriteString(table)
	}
	state, _ := handle.headerDecision(kind, cfg.success)
	if state == RowSuccess && cfg.success != "" && cfg.success != cfg.title {
		b.WriteString(cfg.success)
		b.WriteByte('\n')
	}
	if kind == kindCancel {
		b.WriteString("Canceled\n")
	}
	wrote := false
	if b.Len() > 0 {
		if _, wErr := fmt.Fprint(c.io.ErrOut, b.String()); wErr != nil {
			return classifyFirst(fnErr, wErr, parentErr, opErr)
		}
		wrote = true
	}
	if kind == kindCancel && wrote {
		c.noteDisplayedCancel(classified)
	}
	return classified
}

func (c *Context) finishFastStatus(handle *Status, cfg *statusConfig, parent, op context.Context, cancel context.CancelFunc, result *operationResult, fnErr error) error {
	parentErr, opErr := parent.Err(), op.Err()
	classified, kind := classifyDisplay(fnErr, nil, parentErr, opErr)
	model := c.newStatusProgram(handle, cfg, parent, op, cancel, result)
	model.out = teaOutcome{result: classified, kind: kind, fnErr: fnErr, parentErr: parentErr, opErr: opErr, finished: true}
	view := model.View().Content
	if strings.TrimSpace(view) == "" {
		return classified
	}
	sink := &liveSink{w: c.io.RawErrOut(), cancel: cancel}
	if wErr := c.writeAdapted(sink, "", view); wErr != nil {
		return classifyFirst(fnErr, wErr, parentErr, opErr)
	}
	if kind == kindCancel {
		c.noteDisplayedCancel(classified)
	}
	return classified
}

func classifyFirst(fnErr, writeErr, parentErr, opErr error) error {
	result, _ := classifyDisplay(fnErr, writeErr, parentErr, opErr)
	return result
}
