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
	keysHint   = "enter submit · tab complete · pgup/pgdn scroll · /help · /quit exit"
	emptyState = "no targets yet · type a username below"

	// colMinWidth is where three columns can still hold a cue, a clipped name
	// and a timer. Narrower terminals keep the one list.
	colMinWidth = 72
	colGap      = 2
)

// colNames are the three columns, in the order group returns.
var colNames = [3]string{"idle", "polling", "live"}

func (m *Model) size() (int, int) {
	if m.width <= 0 || m.height <= 0 {
		return 80, 24
	}
	return m.width, m.height
}

// hintLine shows the dropdown keys while one is open, what tab would complete
// while a command is being typed, and the key reminder otherwise.
func (m *Model) hintLine() string {
	if m.comp != nil {
		return hintStyle.Render(m.compHint())
	}
	cands := m.candidates(m.input.Value())
	if len(cands) == 0 {
		return hintStyle.Render(keysHint)
	}
	return hintStyle.Render("tab  " + strings.Join(cands, " · "))
}

// View renders the header, the target table, the activity tail, the input and
// the hint as exactly h lines.
func (m *Model) View() string {
	w, h := m.size()
	m.input.Width = max(w-3, 1)
	comp := m.compLines(w, compHeight(h))
	rows, activity, spacer := m.budget(w, h-len(comp))

	lines := make([]string, 0, h)
	lines = append(lines, cut(m.header(w), w), rule(w))
	if len(m.targets) == 0 {
		lines = append(lines, ghostStyle.Render("targets"))
		if rows > 0 {
			lines = append(lines, ghostStyle.Render(clip(emptyState, w)))
		}
	} else {
		lines = append(lines, m.tableHead(rows, w))
		lines = append(lines, m.tableBody(rows, w)...)
	}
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

// budget splits the height. The table takes what it needs up to half the screen
// and scrolls past that; the activity pane is capped at half too, and the lines
// it does not take sit between the table and the log, so the log stays pinned to
// the bottom. The empty table keeps one row for its message, out of the body.
func (m *Model) budget(w, h int) (rows, activity, spacer int) {
	body := max(h-7, 0)
	rows = min(m.tallest(w), max(h/2-1, 1))
	if len(m.targets) == 0 && h >= 8 {
		rows = max(rows, 1)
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

// tallest is how many body lines the table needs: the longest column when the
// rows are split, every row when they are not.
func (m *Model) tallest(w int) int {
	if w < colMinWidth {
		return len(m.targets)
	}
	var n [3]int
	for _, t := range m.targets {
		n[group(t)]++
	}
	return max(n[0], max(n[1], n[2]))
}

// group is the column a row belongs to: idle when nothing is capturing,
// polling while it waits for a stream, live once bytes can move.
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

// colWidth is the content width of one column. The gap is not part of it.
func colWidth(w int) int {
	return max((w-colGap*2)/3, 1)
}

// tableHead is the three column titles with their counts, plus a cue when the
// column scrolls.
func (m *Model) tableHead(rows, w int) string {
	if w < colMinWidth {
		return ghostStyle.Render(m.listTitle(rows))
	}
	colW := colWidth(w)
	parts := make([]string, 0, len(colNames))
	for g, name := range colNames {
		col := m.column(g)
		off, end := m.win(len(col), rows)
		title := fmt.Sprintf("%s %d", name, len(col))
		if off > 0 {
			title += " ▴"
		}
		if end < len(col) {
			title += " ▾"
		}
		parts = append(parts, padRight(ghostStyle.Render(title), colW))
	}
	return strings.Join(parts, strings.Repeat(" ", colGap))
}

// listTitle is the single list's title, with the visible range when it scrolls.
func (m *Model) listTitle(rows int) string {
	if rows <= 0 {
		return "targets"
	}
	off, end := m.win(len(m.targets), rows)
	if off == 0 && end == len(m.targets) {
		return "targets"
	}
	return fmt.Sprintf("targets %d-%d of %d", off+1, end, len(m.targets))
}

// column is one group's rows, in the order they were added.
func (m *Model) column(g int) []target {
	out := make([]target, 0, len(m.targets))
	for _, t := range m.targets {
		if group(t) == g {
			out = append(out, t)
		}
	}
	return out
}

// win is the visible slice [off:end) of total rows in a window of n rows, from
// the scroll offset. A column shorter than the window shows all of itself, so
// paging to the end lands on the end of every column.
func (m *Model) win(total, n int) (off, end int) {
	if n <= 0 {
		return 0, 0
	}
	off = min(m.top, max(total-n, 0))
	return off, min(off+n, total)
}

// tableBody renders the rows side by side, one column per group, or as the one
// list on a terminal too narrow to split.
func (m *Model) tableBody(n, w int) []string {
	if n <= 0 {
		return nil
	}
	if w < colMinWidth {
		return m.targetLines(n, w)
	}
	colW := colWidth(w)
	cols := [3][]string{}
	for g := range 3 {
		cols[g] = m.colLines(g, n, colW)
	}
	out := make([]string, 0, n)
	for r := 0; r < n; r++ {
		parts := make([]string, 0, len(cols))
		for _, col := range cols {
			parts = append(parts, padRight(col[r], colW))
		}
		out = append(out, strings.Join(parts, strings.Repeat(" ", colGap)))
	}
	return out
}

// colLines is one column's visible rows, padded so the caller can join the
// columns blindly.
func (m *Model) colLines(g, n, colW int) []string {
	col := m.column(g)
	off, end := m.win(len(col), n)
	out := make([]string, 0, n)
	for _, t := range col[off:end] {
		out = append(out, m.colRow(t, colW))
	}
	for len(out) < n {
		out = append(out, "")
	}
	return out
}

// colRow is the cue, the label and the timer in one column. The cue stays: the
// header cannot say auto, REC or remux. The size column is dropped for width.
func (m *Model) colRow(t target, colW int) string {
	word, style := m.phaseCell(t)
	nameW := max(colW-phaseWidth-10, 6)
	line := padRight(style.Render(clip(word, phaseWidth)), phaseWidth) + " " +
		style.Render(padRight(clip(t.label, nameW), nameW)) + " " +
		padLeft(m.timer(t), 8)
	return cut(line, colW)
}

// targetLines sizes the name column from the longest label instead of from the
// terminal, so the numbers stay next to the names on a wide window.
func (m *Model) targetLines(n, w int) []string {
	if n <= 0 {
		return nil
	}
	withSize := w >= 60
	fixed := 17
	if withSize {
		fixed = 26
	}
	nameW := min(max(m.nameNeed(), 8), max(w-fixed, 8))

	out := make([]string, 0, n)
	if len(m.targets) == 0 {
		out = append(out, ghostStyle.Render(clip(emptyState, w)))
	}
	off, end := m.win(len(m.targets), n)
	for _, t := range m.targets[off:end] {
		out = append(out, m.rowLine(t, nameW, withSize))
	}
	for len(out) < n {
		out = append(out, "")
	}
	return out
}

// nameNeed is the widest label on screen. The column is capped at 28 so one
// long url cannot push the phase and size columns off the table.
func (m *Model) nameNeed() int {
	need := 8
	for _, t := range m.targets {
		need = max(need, len([]rune(t.label)))
	}
	return min(need, 28)
}

// rowLine is the indent, label, phase, timer and size in fixed columns, so the
// table stays a table while names come and go.
func (m *Model) rowLine(t target, nameW int, withSize bool) string {
	word, style := m.phaseCell(t)
	line := "  " + padRight(clip(t.label, nameW), nameW) + " " +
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
