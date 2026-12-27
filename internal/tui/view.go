package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"tokgo/internal/app"
	"tokgo/internal/ui"
)

var (
	accent  = lipgloss.AdaptiveColor{Light: "#d7083a", Dark: "#fe2c55"}
	cyan    = lipgloss.AdaptiveColor{Light: "#0b7f7f", Dark: "#25f4ee"}
	dimCol  = lipgloss.AdaptiveColor{Light: "#8a8f98", Dark: "#6b7280"}
	okCol   = lipgloss.AdaptiveColor{Light: "#0f7b3f", Dark: "#3ddc84"}
	badCol  = lipgloss.AdaptiveColor{Light: "#b3261e", Dark: "#ff6b6b"}
	warnCol = lipgloss.AdaptiveColor{Light: "#8a6100", Dark: "#ffd166"}

	titleStyle  = lipgloss.NewStyle().Foreground(accent).Bold(true)
	versionSty  = lipgloss.NewStyle().Foreground(dimCol)
	ruleStyle   = lipgloss.NewStyle().Foreground(dimCol)
	ghostStyle  = lipgloss.NewStyle().Foreground(dimCol)
	cyanStyle   = lipgloss.NewStyle().Foreground(cyan).Bold(true)
	lookupStyle = lipgloss.NewStyle().Foreground(cyan)
	recStyle    = lipgloss.NewStyle().Foreground(accent).Bold(true)
	warnStyle   = lipgloss.NewStyle().Foreground(warnCol)
	okStyle     = lipgloss.NewStyle().Foreground(okCol).Bold(true)
	badStyle    = lipgloss.NewStyle().Foreground(badCol).Bold(true)
	hintStyle   = lipgloss.NewStyle().Foreground(dimCol)
	boxStyle    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(accent).Padding(0, 1)
	cursorStyle = lipgloss.NewStyle().Reverse(true)
)

const (
	// phaseWidth is the phase column. The words are cue words, not Phase.String().
	phaseWidth = 6
	keysHint   = "enter submit · tab complete · pgup/pgdn page · ctrl+f search · /help · /quit exit"
	selectHint = "↑↓ select · space mark · enter start · ctrl+d remove · ctrl+g auto · alt+up/down history · /quit exit"
	searchHint = "up/down move · pgup/pgdn page · tab/shift+tab group · enter done · esc clear"
	emptyState = "no targets yet · type a username below"
)

// groupNames are the sidebar sections, in the order group returns.
var groupNames = [3]string{"idle", "polling", "live"}

func (m *Model) size() (int, int) {
	if m.width <= 0 || m.height <= 0 {
		return 80, 24
	}
	return m.width, m.height
}

// hintLine shows the dropdown keys while one is open, what tab would complete
// while a command is being typed, and the key reminder otherwise.
func (m *Model) hintLine() string {
	if m.searching {
		return hintStyle.Render(searchHint)
	}
	if m.comp != nil {
		return hintStyle.Render(m.compHint())
	}
	cands := m.candidates(m.input.Value())
	if len(cands) == 0 {
		if m.input.Value() == "" {
			return hintStyle.Render(selectHint)
		}
		return hintStyle.Render(keysHint)
	}
	return hintStyle.Render("tab  " + strings.Join(cands, " · "))
}

// View renders the header, the sidebar and user pane, the activity tail, the
// input and the hint as exactly h lines.
func (m *Model) View() string {
	w, h := m.size()
	m.input.Width = max(w-3, 1)
	comp := m.compLines(w, compHeight(h))
	rows, activity, spacer := m.budget(w, h-len(comp))

	lines := make([]string, 0, h)
	lines = append(lines, cut(m.header(w), w), rule(w))
	lines = append(lines, m.mainPane(rows+1, w)...)
	lines = append(lines, make([]string, spacer)...)
	lines = append(lines, ghostStyle.Render("activity"))
	lines = append(lines, m.logTail(activity, w)...)
	lines = append(lines, rule(w), cut(m.input.View(), w))
	lines = append(lines, comp...)
	lines = append(lines, cut(m.hintLine(), w))
	for i := range lines {
		lines[i] = cut(lines[i], w)
	}

	// At least the bottom lines survive a terminal too short for the skeleton.
	if len(lines) > h {
		lines = lines[len(lines)-h:]
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	lines = m.overlay(lines, w, h)
	return strings.Join(lines, "\n")
}

// budget splits the height. The list takes what it needs up to half the screen
// and scrolls past that; the activity pane is capped at half too, and the lines
// it does not take sit between the list and the log, so the log stays pinned to
// the bottom. An empty list keeps one row for its message, and the sidebar keeps
// room for all three sections.
func (m *Model) budget(_ int, h int) (rows, activity, spacer int) {
	body := max(h-7, 0)
	n := len(m.visible())
	rows = min(n, max(h/2-1, 1))
	if n == 0 && h >= 8 {
		rows = max(rows, 1)
	}
	if h >= 9 {
		rows = max(rows, len(groupNames)-1)
	}
	rows = min(rows, body)
	activity = min(max(body-rows, 0), max(h/2-1, 0))
	spacer = max(body-rows-activity, 0)
	return rows, activity, spacer
}

func (m *Model) header(w int) string {
	left := titleStyle.Render("tokgo") + versionSty.Render(" "+m.version+" · monitor")
	right := m.headerRight(w)
	gap := w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

func (m *Model) headerRight(w int) string {
	if m.ctrl != nil {
		recording, waiting := 0, 0
		for _, t := range m.targets {
			if t.phase == app.PhaseRecording {
				recording++
			}
			if t.phase == app.PhaseWaiting {
				waiting++
			}
		}
		dot := hintStyle.Render("●")
		if recording > 0 {
			dot = cyanStyle.Render("●")
		}
		lead := ""
		if m.finishing {
			lead = warnStyle.Render("stopping") + hintStyle.Render(" · ")
		}
		// The cadence only earns its width while rows wait for a check; with
		// nothing waiting the line stays what it always was.
		cadence := ui.Duration(m.runPoll)
		clock := ui.Clock(m.clock())
		summary := fmt.Sprintf("%d recording · %d targets", recording, len(m.targets))
		if waiting > 0 {
			summary += fmt.Sprintf(" · poll %s · %d waiting", cadence, waiting)
		}
		summary += " · " + clock
		if w < 64 {
			summary = fmt.Sprintf("%d/%d", recording, len(m.targets))
			if waiting > 0 {
				summary += fmt.Sprintf(" · %s · %d", cadence, waiting)
			}
			summary += " · " + clock
		}
		return lead + dot + " " + hintStyle.Render(summary)
	}
	if !m.ended.IsZero() {
		return m.outcome()
	}
	if len(m.list) > 0 {
		if n := len(m.autoNames()); n > 0 {
			return hintStyle.Render(fmt.Sprintf("idle · %d saved · %d auto", len(m.list), n))
		}
		return hintStyle.Render(fmt.Sprintf("idle · %d saved", len(m.list)))
	}
	return hintStyle.Render("idle · " + ui.Clock(0))
}

// clock is the run clock, frozen once the run returned.
func (m *Model) clock() time.Duration {
	if m.started.IsZero() {
		return 0
	}
	end := m.now
	if !m.ended.IsZero() {
		end = m.ended
	}
	if end.Before(m.started) {
		return 0
	}
	return end.Sub(m.started)
}

func (m *Model) outcome() string {
	clock := hintStyle.Render(" · " + ui.Clock(m.clock()))
	switch {
	case errors.Is(m.result, context.Canceled), m.finishing:
		return warnStyle.Render("stopped") + clock
	case m.result != nil:
		return badStyle.Render("failed") + clock
	default:
		return okStyle.Render("finished") + clock
	}
}

func rule(w int) string {
	return ruleStyle.Render(strings.Repeat("─", max(w, 1)))
}

// group is the sidebar section a row belongs to: idle when nothing is
// capturing, polling while it waits for a stream, live once bytes can move.
func group(t target) int {
	if t.idle {
		return 0
	}
	switch t.phase {
	case app.PhaseQueued, app.PhaseResolving, app.PhaseWaiting:
		return 1
	}
	if t.phase.Active() {
		return 2
	}
	return 0 // done, stopped and failed are back at rest
}

// groupCount is the unfiltered count of one sidebar section.
func (m *Model) groupCount(g int) int {
	n := 0
	for _, t := range m.targets {
		if group(t) == g {
			n++
		}
	}
	return n
}

// visible is the selected section's rows filtered by the search bar. A blank
// query keeps the order the rows were added in.
func (m *Model) visible() []target {
	rows := make([]target, 0, len(m.targets))
	for _, t := range m.targets {
		if group(t) == m.section {
			rows = append(rows, t)
		}
	}
	return fuzzyFilter(rows, m.search.Value(), func(t target) string { return t.label })
}

// sideWidth is the sidebar's share of the width: a fixed strip from 12 to 18
// columns, shrinking on terminals narrower than the strip can hold.
func sideWidth(w int) int {
	side := min(max(w/5, 12), 18)
	if w < 20 {
		side = max(w/2, 4)
	}
	return max(min(side, w-3), 1)
}

// win is the visible slice [off:end) of total rows in a window of n rows, from
// the scroll offset; a list shorter than the window shows all of itself.
func (m *Model) win(total, n int) (off, end int) {
	if n <= 0 {
		return 0, 0
	}
	off = min(m.top, max(total-n, 0))
	return off, min(off+n, total)
}

// mainPane renders the sidebar and the right pane as n full-width lines: the
// search bar on the first line, then the visible users.
func (m *Model) mainPane(n, w int) []string {
	if n <= 0 {
		return nil
	}
	m.clampPane()
	sideW := sideWidth(w)
	rightW := max(w-sideW-3, 1)
	rows := m.visible()
	off, end := m.win(len(rows), n-1)
	right := make([]string, n)
	right[0] = m.searchLine(rightW, off, end, len(rows))

	withSize := rightW >= 60
	nameW := nameWidth(rows, rightW, withSize)
	for i := 1; i < n; i++ {
		switch {
		case len(rows) > 0 && off+i-1 < end:
			line := m.rowLine(rows[off+i-1], nameW, withSize)
			if off+i-1 == m.cur {
				right[i] = cursorStyle.Render(padRight(line, rightW))
			} else {
				right[i] = cut(line, rightW)
			}
		case len(rows) == 0 && i == 1:
			right[i] = cut(ghostStyle.Render(m.emptyRows()), rightW)
		}
	}

	out := make([]string, 0, n)
	for i := range n {
		line := padRight(m.sideEntry(i), sideW) + " │ " + padRight(right[i], rightW)
		out = append(out, cut(line, w))
	}
	return out
}

// sideEntry is one sidebar line: the three groups with their totals, marked on
// the selected one, then blank lines.
func (m *Model) sideEntry(i int) string {
	if i < 0 || i >= len(groupNames) {
		return ""
	}
	label := fmt.Sprintf("%s %d", groupNames[i], m.groupCount(i))
	if i == m.section {
		return titleStyle.Render("▸ " + label)
	}
	return ghostStyle.Render("  " + label)
}

// emptyRows is the message the right pane shows when the selected section has
// no rows matching the search.
func (m *Model) emptyRows() string {
	if len(m.targets) == 0 {
		return emptyState
	}
	if strings.TrimSpace(m.search.Value()) != "" {
		return "no match"
	}
	return "no " + groupNames[m.section] + " targets"
}

// searchLine draws the search input and the right-aligned visible range. It
// picks a compact range when the full one would squeeze the search field.
func (m *Model) searchLine(w, off, end, total int) string {
	label := ""
	if total > 0 {
		minField := min(lipgloss.Width(m.search.Prompt)+lipgloss.Width(m.search.Placeholder), max(w/2, 6))
		cands := rangeLabels(off, end, total)
		for _, c := range cands {
			if w-lipgloss.Width(c)-1 >= minField {
				label = c
				break
			}
		}
		if label == "" && len(cands) > 0 {
			if c := cands[len(cands)-1]; w-lipgloss.Width(c)-1 >= 4 {
				label = c
			}
		}
	}
	fieldW := w
	if label != "" {
		fieldW = max(w-lipgloss.Width(label)-1, 1)
	}
	m.search.Width = max(fieldW-lipgloss.Width(m.search.Prompt), 1)
	field := padRight(cut(m.search.View(), fieldW), fieldW)
	if label == "" {
		return cut(field, w)
	}
	return field + " " + hintStyle.Render(padLeft(label, max(w-fieldW-1, 1)))
}

// rangeLabels orders the visible-range spellings from full to compact, with
// scroll arrows first so they survive while there is room.
func rangeLabels(off, end, total int) []string {
	if total <= 0 {
		return nil
	}
	var bases []string
	if off == 0 && end == total {
		bases = []string{fmt.Sprintf("%d", total)}
	} else {
		bases = []string{
			fmt.Sprintf("%d-%d of %d", off+1, end, total),
			fmt.Sprintf("%d-%d/%d", off+1, end, total),
		}
	}
	out := make([]string, 0, len(bases)+1)
	for _, b := range bases {
		cue := b
		if off > 0 {
			cue = "▴ " + cue
		}
		if end < total {
			cue += " ▾"
		}
		if cue != b {
			out = append(out, cue)
		}
		out = append(out, b)
	}
	if off > 0 || end < total {
		out = append(out, fmt.Sprintf("%d/%d", end, total))
	}
	return out
}

// nameWidth sizes the name column from the visible labels and the terminal,
// capped at 28.
func nameWidth(rows []target, w int, withSize bool) int {
	need := 8
	for _, t := range rows {
		need = max(need, len([]rune(t.label)))
	}
	fixed := 19
	if withSize {
		fixed = 28
	}
	return min(min(need, 28), max(w-fixed, 8))
}

// rowLine is the mark column, label, phase, timer and size in fixed columns, so
// the list stays aligned while names come and go. Marked rows carry the picker's
// stamp; unmarked rows get the same four columns blank.
func (m *Model) rowLine(t target, nameW int, withSize bool) string {
	word, style := m.phaseCell(t)
	mark := "    "
	if t.user != "" && m.marked[t.user] {
		mark = okStyle.Render("[x]") + " "
	}
	line := mark + padRight(clip(t.label, nameW), nameW) + " " +
		padRight(style.Render(word), phaseWidth) + " " +
		padLeft(m.timer(t), 7)
	if withSize {
		size := ""
		if t.bytes > 0 {
			size = ui.Bytes(t.bytes)
		}
		line += " " + padLeft(size, 8)
	}
	return line
}

// phaseCell gives the short cue word and its colour. A run being cancelled
// reads stop on every row that has not reached a terminal phase yet.
func (m *Model) phaseCell(t target) (string, lipgloss.Style) {
	if t.idle {
		if t.auto {
			return "auto", lookupStyle
		}
		return "idle", ghostStyle
	}
	if m.finishing && t.phase.Active() {
		return "stop", warnStyle
	}
	switch t.phase {
	case app.PhaseResolving:
		return "lookup", lookupStyle
	case app.PhaseWaiting:
		return "wait", ghostStyle
	case app.PhaseLive:
		return "live", cyanStyle
	case app.PhaseRecording:
		return "REC", recStyle
	case app.PhaseConverting:
		return "remux", warnStyle
	case app.PhaseDone:
		return "done", okStyle
	case app.PhaseStopped:
		return "stop", warnStyle
	case app.PhaseFailed:
		return "fail", badStyle
	default:
		return "queue", ghostStyle
	}
}

// timer counts the current phase, the poll countdown while waiting, and the
// total active time once the target is terminal. The terminal row keeps the
// total rather than the last phase, so a recording that ended in a one second
// remux still reads as its real length.
func (m *Model) timer(t target) string {
	now := m.now
	if now.IsZero() {
		now = time.Now()
	}
	switch {
	case t.idle:
		return ""
	case t.phase == app.PhaseWaiting:
		// The runner names this target's own due time before every poll, so the
		// row counts to its own due time; with no due time yet, the run tick
		// from the moment the wait began is the best guess.
		left := m.runPoll
		if t.next.IsZero() {
			left -= now.Sub(t.since)
		} else {
			left = t.next.Sub(now)
		}
		if left < 0 {
			left = 0
		}
		return "-" + ui.Clock(left)
	case t.phase == app.PhaseDone, t.phase == app.PhaseStopped, t.phase == app.PhaseFailed:
		return ui.Clock(t.active)
	default:
		return ui.Clock(now.Sub(t.since))
	}
}

// logTail renders the newest n lines at the bottom of the pane.
func (m *Model) logTail(n, width int) []string {
	if n < 1 {
		return nil
	}
	tail := m.logs
	if len(tail) > n {
		tail = tail[len(tail)-n:]
	}
	out := make([]string, 0, n)
	for len(out) < n-len(tail) {
		out = append(out, "")
	}
	for _, line := range tail {
		marker, style := markers(line.level)
		prefix := "  " + style.Render(marker) + " "
		out = append(out, cut(prefix+clip(line.text, max(width-lipgloss.Width(prefix), 1)), width))
	}
	return out[:n]
}

func markers(level string) (string, lipgloss.Style) {
	switch level {
	case "START":
		return "▶", lookupStyle
	case "STOP":
		return "■", warnStyle
	case "DONE":
		return "✓", lipgloss.NewStyle().Foreground(okCol)
	case "WARN":
		return "!", warnStyle
	case "ERROR":
		return "!", badStyle
	case "DEBUG":
		return "·", ghostStyle
	default:
		return "•", lookupStyle
	}
}

// cut trims a rendered line to the terminal width. It is the last resort before
// the line reaches the screen.
func cut(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	return lipgloss.NewStyle().MaxWidth(w).Render(s)
}

// clip shortens plain text with an ellipsis, for the fixed table columns.
func clip(s string, n int) string {
	r := []rune(s)
	if n <= 0 {
		return ""
	}
	if len(r) <= n {
		return s
	}
	if n == 1 {
		return "…"
	}
	return string(r[:n-1]) + "…"
}

func padRight(s string, n int) string {
	if d := n - lipgloss.Width(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

func padLeft(s string, n int) string {
	if d := n - lipgloss.Width(s); d > 0 {
		return strings.Repeat(" ", d) + s
	}
	return s
}
