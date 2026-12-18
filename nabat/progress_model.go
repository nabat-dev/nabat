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
	"bytes"
	"fmt"
	"io"
	"math"
	"strings"

	"charm.land/bubbles/v2/progress"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"gopherly.dev/termio/colorprofile"

	"nabat.dev/theme"

	tea "charm.land/bubbletea/v2"
)

// progressFrameMsg asks the model to redraw from the latest snapshot.
type progressFrameMsg struct{}

// progressSkipMsg is one committed skip waiting for a persistent line.
type progressSkipMsg struct {
	event *progressEvent
}

// progressInteractionMsg asks the model to hand the terminal to a question.
type progressInteractionMsg struct {
	event *progressEvent
}

// progressInteractionDoneMsg is sent after Bubble Tea releases and restores
// the terminal. The callback result stays on the interaction record.
type progressInteractionDoneMsg struct {
	event       *progressEvent
	terminalErr error
}

// progressDoneMsg is sent after the callback has been joined and classified.
// tea.Quit is returned from Update, not from the Ctrl+C key, so Bubble Tea
// can flush the frozen view. Quitting on the key itself would render before
// the callback finishes cleanup.
type progressDoneMsg struct {
	outcome teaOutcome
}

type progressModel struct {
	state     *progressState
	bar       progress.Model
	th        theme.ResolvedTheme
	width     int
	maxWidth  int
	out       teaOutcome
	sink      *liveSink
	printing  *progressEvent
	executing *progressEvent
}

func newProgressModel(state *progressState) *progressModel {
	width := state.displayWidth()
	maxWidth := 0
	if state.cfg != nil && state.cfg.widthSet {
		maxWidth = state.cfg.width
	}
	return &progressModel{
		state:    state,
		bar:      buildProgressModel(state.owner, state.cfg, width),
		th:       state.owner.app.Theme(),
		width:    width,
		maxWidth: maxWidth,
	}
}

func (m *progressModel) outcome() teaOutcome {
	if m == nil {
		return teaOutcome{}
	}
	return m.out
}

func (m *progressModel) configure(sink *liveSink) []tea.ProgramOption {
	m.sink = sink
	opts := []tea.ProgramOption{tea.WithFilter(m.filter)}
	if m.disableOuterInput() {
		opts = append(opts, tea.WithInput(nil))
	}
	return opts
}

func (m *progressModel) disableOuterInput() bool {
	if m.state == nil || m.state.owner == nil || m.state.owner.io == nil {
		return true
	}
	in := m.state.owner.io.RawIn()
	if !m.state.owner.io.IsStdinTTY() {
		return true
	}
	_, ok := in.(term.File)
	return !ok
}

func (m *progressModel) Init() tea.Cmd { return m.watch() }

func (m *progressModel) nextWatch() (tea.Model, tea.Cmd) {
	cmd := m.watch()
	return m, cmd
}

func (m *progressModel) watch() tea.Cmd {
	state := m.state
	return func() tea.Msg {
		for {
			head := state.queueHead()
			if head.stopped {
				return nil
			}
			if head.event != nil {
				if head.event.question != nil {
					return progressInteractionMsg{event: head.event}
				}
				return progressSkipMsg{event: head.event}
			}
			if head.closed {
				return state.doneMessage()
			}
			_, ok := <-state.frames
			if !ok {
				// A closed wake is not a frame. closed is set first, so
				// the next pass returns completion instead of spinning.
				continue
			}
			if state.queueHead().stopped {
				return nil
			}
			// This wake is the redraw. A skip or question that arrived
			// during the receive stays at the head for the next watch.
			return progressFrameMsg{}
		}
	}
}

func (state *progressState) doneMessage() tea.Msg {
	fnErr := state.result.wait()
	parentErr := state.parent.Err()
	opErr := state.op.Err()
	state.mu.Lock()
	termErr := state.terminalErr
	state.mu.Unlock()
	result, kind := classifyDisplay(fnErr, termErr, parentErr, opErr)
	return progressDoneMsg{outcome: teaOutcome{
		result:    result,
		kind:      kind,
		fnErr:     fnErr,
		parentErr: parentErr,
		opErr:     opErr,
		finished:  true,
	}}
}

func (m *progressModel) filter(_ tea.Model, msg tea.Msg) tea.Msg {
	skip, ok := msg.(progressSkipMsg)
	if !ok || skip.event == nil {
		return msg
	}
	m.printing = skip.event
	_, styled := m.state.skipText(skip.event.reason, m.contentWidth())
	return tea.Println(m.state.owner.adaptColor(styled))()
}

func (m *progressModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.printing != nil {
		event := m.printing
		m.printing = nil
		var err error
		if m.sink != nil {
			err = m.sink.Err()
		}
		if err != nil {
			m.state.failTerminal(err)
		}
		m.state.finishEvent(event, err)
		return m.nextWatch()
	}
	switch msg := msg.(type) {
	case progressDoneMsg:
		m.out = msg.outcome
		return m, tea.Quit
	case progressFrameMsg:
		return m.nextWatch()
	case progressSkipMsg:
		return m.nextWatch()
	case progressInteractionMsg:
		return m.beginInteraction(msg.event)
	case progressInteractionDoneMsg:
		return m.finishInteraction(msg)
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			m.width = msg.Width
			m.bar.SetWidth(m.contentWidth())
		}
		return m, nil
	case tea.KeyPressMsg:
		// Cancel the work and keep the program alive until the callback
		// returns. tea.Quit here would flush a frame before cleanup finishes.
		if msg.String() == "ctrl+c" {
			m.state.owner.requestInterrupt(m.state.cancel)
			return m, nil
		}
	}
	return m, nil
}

func (m *progressModel) beginInteraction(event *progressEvent) (tea.Model, tea.Cmd) {
	if event == nil || event.question == nil {
		return m.nextWatch()
	}
	if err := m.state.questionStartErr(event.question); err != nil {
		m.state.finishEvent(event, err)
		return m.nextWatch()
	}
	m.executing = event
	return m, tea.Exec(&progressExec{state: m.state, event: event}, func(err error) tea.Msg {
		event.question.terminalErr = err
		return progressInteractionDoneMsg{event: event, terminalErr: err}
	})
}

func (m *progressModel) finishInteraction(msg progressInteractionDoneMsg) (tea.Model, tea.Cmd) {
	if m.executing != msg.event || msg.event == nil || msg.event.question == nil {
		return m, nil
	}
	q := msg.event.question
	m.executing = nil
	err := interactionResult(q, msg.terminalErr)
	if msg.terminalErr != nil {
		m.state.failTerminal(err)
	}
	m.state.finishEvent(msg.event, err)
	return m.nextWatch()
}

func (m *progressModel) View() tea.View {
	if m.out.finished {
		return tea.NewView(m.renderFinal())
	}
	if m.executing != nil || m.state.questionPending() {
		return tea.NewView("")
	}
	return tea.NewView(m.renderLive())
}

func (m *progressModel) contentWidth() int {
	return clampWidth(m.width, m.maxWidth)
}

// clampWidth limits one measured width. w is either the terminal size or
// the last resize; limit is the caller's maximum, or zero when there is none.
// A width of 0 would drop the whole line.
func clampWidth(w, limit int) int {
	if w <= 0 {
		w = DefaultWidth
	}
	if limit > 0 && w > limit {
		w = limit
	}
	if w < 1 {
		w = 1
	}
	return w
}

func (m *progressModel) renderLive() string {
	snap := m.state.snapshot()
	width := m.contentWidth()
	m.bar.SetWidth(width)
	var b strings.Builder
	indicator := liveIndicator(m.state.cfg, snap)
	title := sanitizeTTYText(snap.title)
	if title != "" || indicator != "" {
		header := fitHeader(
			m.th.Style(theme.AccentPrimary).Render(title),
			m.th.Style(theme.TextMuted).Render(indicator),
			width,
		)
		b.WriteString(header)
		b.WriteByte('\n')
	}
	pct := 0.0
	if snap.total > 0 {
		pct = float64(snap.current) / float64(snap.total)
	}
	b.WriteString(m.bar.ViewAs(pct))
	b.WriteByte('\n')
	detail := sanitizeTTYText(snap.detail)
	if detail != "" {
		b.WriteString(m.th.Style(theme.TextMuted).Render(truncateCells(detail, width)))
		b.WriteByte('\n')
	}
	return b.String()
}

func (m *progressModel) renderFinal() string {
	snap := m.state.snapshot()
	width := m.contentWidth()
	switch m.out.kind {
	case kindSuccess:
		return m.successLine(snap, width)
	case kindCancel:
		indicator := progressIndicator(m.state.cfg, snap, true)
		return m.line(RowWarning, cancelLabel(snap.title), indicator, width)
	default:
		return m.line(RowError, sanitizeTTYText(snap.title), countLabel(snap.current, snap.total), width)
	}
}

func (m *progressModel) successLine(snap progressSnap, width int) string {
	icon := m.th.Style(iconToken(RowSuccess)).Render(staticIcon(RowSuccess, Icons{}))
	prefix, suffix := progressSuccessParts(m.state.cfg, snap, false)
	return fitSuccess(icon, prefix, suffix, width)
}

func fitSuccess(icon, prefix, suffix string, width int) string {
	if width <= 1 {
		return truncateCells(icon, max(width, 0)) + "\n"
	}
	iconW := ansi.StringWidth(icon)
	avail := width - iconW - 1
	if avail < 1 {
		return truncateCells(icon, width) + "\n"
	}
	body := prefix + suffix
	if ansi.StringWidth(body) <= avail {
		return icon + " " + body + "\n"
	}
	suffixW := ansi.StringWidth(suffix)
	if suffixW >= avail {
		return icon + " " + truncateCells(suffix, avail) + "\n"
	}
	return icon + " " + truncateCells(prefix, avail-suffixW) + suffix + "\n"
}

func (m *progressModel) line(state RowState, title, indicator string, width int) string {
	icon := m.th.Style(iconToken(state)).Render(staticIcon(state, Icons{}))
	bodyWidth := max(width-ansi.StringWidth(icon)-1, 1)
	shown := ""
	if indicator != "" {
		shown = m.th.Style(theme.TextMuted).Render(indicator)
	}
	body := fitHeader(title, shown, bodyWidth)
	if body == "" {
		return icon + "\n"
	}
	return icon + " " + body + "\n"
}

func iconToken(state RowState) theme.Token {
	switch state {
	case RowSuccess:
		return theme.StatusSuccess
	case RowError:
		return theme.StatusError
	case RowWarning:
		return theme.StatusWarning
	default:
		return theme.TextMuted
	}
}

func liveIndicator(cfg *progressConfig, snap progressSnap) string {
	if cfg != nil && cfg.hideCounter {
		return ""
	}
	return progressIndicator(cfg, snap, false)
}

// progressIndicator is the count, or a rounded percent when that mode is on.
// Cancellation keeps the spaced count unless percentage mode is selected.
func progressIndicator(cfg *progressConfig, snap progressSnap, cancelLine bool) string {
	if cfg != nil && cfg.percentage && (cancelLine || !cfg.hideCounter) {
		return percentLabel(snap.current, snap.total)
	}
	if cancelLine {
		return countLabel(snap.current, snap.total)
	}
	return compactCount(snap.current, snap.total)
}

func roundedPercent(current, total int) int {
	if total <= 0 {
		return 0
	}
	return int(math.Round(float64(current) / float64(total) * 100))
}

func countLabel(current, total int) string {
	return fmt.Sprintf("%d / %d", current, total)
}

func compactCount(current, total int) string {
	return fmt.Sprintf("%d/%d", current, total)
}

func percentLabel(current, total int) string {
	return fmt.Sprintf("%d%%", roundedPercent(current, total))
}

func (state *progressState) displayWidth() int {
	w := DefaultWidth
	if state.owner != nil && state.owner.io != nil {
		if f, ok := state.owner.io.RawErrOut().(term.File); ok {
			if cols, _, err := term.GetSize(f.Fd()); err == nil && cols > 0 {
				w = cols
			}
		}
	}
	limit := 0
	if state.cfg != nil && state.cfg.widthSet {
		limit = state.cfg.width
	}
	return clampWidth(w, limit)
}

func (state *progressState) skipText(reason string, width int) (plain, styled string) {
	// The arrow separates a skip from a success line in the scrollback.
	text := sanitizeTTYText(reason)
	if text == "" {
		text = "skipped"
	}
	plain = "↷ " + text
	if state.tty && width > 0 {
		plain = truncateCells(plain, width)
	}
	styled = plain
	if state.owner != nil {
		styled = state.owner.Theme().Style(theme.TextMuted).Render(plain)
	}
	return plain, styled
}

func (c *Context) adaptColor(s string) string {
	if c == nil || c.app == nil {
		return s
	}
	var buf bytes.Buffer
	adapted := colorprofile.From(c.app.cfg.outProfile).Apply(&buf)
	if _, err := io.WriteString(adapted, s); err != nil {
		// Keep the original text when the profile writer fails.
		return s
	}
	return buf.String()
}

func plainProgressLine(state *progressState, kind resultKind) string {
	snap := state.snapshot()
	// The title already printed when plain output started.
	switch kind {
	case kindSuccess:
		prefix, suffix := progressSuccessParts(state.cfg, snap, true)
		return prefix + suffix
	case kindCancel:
		return "Canceled · " + countLabel(snap.current, snap.total)
	default:
		return countLabel(snap.current, snap.total)
	}
}

func progressSuccessParts(cfg *progressConfig, snap progressSnap, plain bool) (prefix, suffix string) {
	msg := ""
	if cfg != nil {
		msg = cfg.success
		if msg == "" {
			msg = snap.title
		}
	} else if snap.title != "" {
		msg = snap.title
	}
	msg = sanitizeTTYText(msg)
	skip := ""
	if snap.skipped > 0 {
		skip = fmt.Sprintf(" · %d skipped", snap.skipped)
	}
	if snap.rewound {
		// The position moved backward, so "N completed" would be a guess.
		// Show the position and any skips that were actually recorded.
		frac := numericFallback(cfg, snap, plain)
		if msg == "" {
			return frac + skip, ""
		}
		return msg, " · " + frac + skip
	}
	if msg == "" {
		msg = numericFallback(cfg, snap, plain)
	}
	return msg, fmt.Sprintf(" · %d completed%s", snap.completed, skip)
}

func numericFallback(cfg *progressConfig, snap progressSnap, plain bool) string {
	// Percent belongs to the live bar. Plain output keeps the fraction.
	if !plain && cfg != nil && cfg.percentage {
		return percentLabel(snap.current, snap.total)
	}
	return compactCount(snap.current, snap.total)
}

func buildProgressModel(c *Context, cfg *progressConfig, width int) progress.Model {
	if width < 1 {
		width = 1
	}
	rt := c.app.Theme()
	opts := []progress.Option{
		progress.WithWidth(width),
		// The count is drawn above the bar, so the bar itself has no label.
		progress.WithoutPercentage(),
		progress.WithColors(rt.Style(theme.AccentPrimary).GetForeground()),
	}
	if cfg != nil && cfg.fillSet {
		opts = append(opts, progress.WithFillCharacters(cfg.fillFull, cfg.fillEmpty))
	}
	model := progress.New(opts...)
	model.EmptyColor = rt.Style(theme.TextMuted).GetForeground()
	return model
}
