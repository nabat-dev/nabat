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
	"strings"

	"charm.land/bubbles/v2/progress"
	"github.com/charmbracelet/x/ansi"

	"nabat.dev/theme"

	tea "charm.land/bubbletea/v2"
)

// progressFrameMsg asks the model to redraw from the latest snapshot.
type progressFrameMsg struct{}

// progressDoneMsg is sent after the callback has been joined and classified.
// tea.Quit is returned from Update, not from the Ctrl+C key, so Bubble Tea
// can flush the frozen view. Quitting on the key itself would render before
// the callback finishes cleanup.
type progressDoneMsg struct {
	outcome teaOutcome
}

type progressModel struct {
	owner    *Context
	handle   *Progress
	cfg      *progressConfig
	bar      progress.Model
	th       theme.ResolvedTheme
	width    int
	maxWidth int
	parent   context.Context
	op       context.Context
	cancel   context.CancelFunc
	result   *operationResult
	out      teaOutcome
}

func newProgressModel(c *Context, handle *Progress, cfg *progressConfig, parent, op context.Context, cancel context.CancelFunc, result *operationResult) progressModel {
	width := DefaultWidth
	maxWidth := 0
	if cfg.widthSet {
		maxWidth = cfg.width
	}
	return progressModel{
		owner:    c,
		handle:   handle,
		cfg:      cfg,
		bar:      buildProgressModel(c, cfg, width),
		th:       c.app.Theme(),
		width:    width,
		maxWidth: maxWidth,
		parent:   parent,
		op:       op,
		cancel:   cancel,
		result:   result,
	}
}

func (m progressModel) outcome() teaOutcome { return m.out }

func (m progressModel) Init() tea.Cmd {
	return tea.Batch(m.wait, m.watch())
}

func (m progressModel) wait() tea.Msg {
	fnErr := m.result.wait()
	parentErr := m.parent.Err()
	opErr := m.op.Err()
	result, kind := classifyDisplay(fnErr, nil, parentErr, opErr)
	return progressDoneMsg{outcome: teaOutcome{
		result:    result,
		kind:      kind,
		fnErr:     fnErr,
		parentErr: parentErr,
		opErr:     opErr,
		finished:  true,
	}}
}

func (m progressModel) watch() tea.Cmd {
	frames := m.handle.frames
	return func() tea.Msg {
		_, ok := <-frames
		if !ok {
			return nil
		}
		return progressFrameMsg{}
	}
}

func (m progressModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case progressDoneMsg:
		m.out = msg.outcome
		return m, tea.Quit
	case progressFrameMsg:
		return m, m.watch()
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
			m.owner.requestInterrupt(m.cancel)
			return m, nil
		}
	}
	return m, nil
}

func (m progressModel) View() tea.View {
	if m.out.finished {
		return tea.NewView(m.renderFinal())
	}
	return tea.NewView(m.renderLive())
}

func (m progressModel) contentWidth() int {
	w := m.width
	if w <= 0 {
		w = DefaultWidth
	}
	if m.maxWidth > 0 && w > m.maxWidth {
		w = m.maxWidth
	}
	if w < 1 {
		w = 1
	}
	return w
}

func (m progressModel) renderLive() string {
	snap := m.handle.snapshot()
	width := m.contentWidth()
	m.bar.SetWidth(width)
	var b strings.Builder
	indicator := liveIndicator(m.cfg, snap)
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

func (m progressModel) renderFinal() string {
	snap := m.handle.snapshot()
	width := m.contentWidth()
	switch m.out.kind {
	case kindSuccess:
		text := m.cfg.success
		if text == "" {
			text = snap.title
		}
		if text == "" {
			text = progressIndicator(m.cfg, snap, false)
		}
		return m.line(RowSuccess, sanitizeTTYText(text), "", width)
	case kindCancel:
		indicator := progressIndicator(m.cfg, snap, true)
		return m.line(RowWarning, cancelLabel(snap.title), indicator, width)
	default:
		return m.line(RowError, sanitizeTTYText(snap.title), countLabel(snap.current, snap.total), width)
	}
}

func (m progressModel) line(state RowState, title, indicator string, width int) string {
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
	if cfg.hideCounter {
		return ""
	}
	return progressIndicator(cfg, snap, false)
}

// progressIndicator is the count, or a rounded percent when that mode is on.
// forceCount is used by cancellation when the live counter is hidden and
// percentage mode is not selected.
func progressIndicator(cfg *progressConfig, snap progressSnap, cancelLine bool) string {
	if cfg.percentage && (cancelLine || !cfg.hideCounter) {
		return percentLabel(snap.current, snap.total)
	}
	return countLabel(snap.current, snap.total)
}
