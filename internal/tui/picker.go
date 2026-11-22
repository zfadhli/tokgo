package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"tokgo/internal/ui"
)

// picker is the target chooser. It owns the keyboard while it is open.
type picker struct {
	filter textinput.Model // the substring filter typed by the user
	cur    int             // cursor index into the filtered rows
	top    int             // first visible row in the popup body
	marked map[string]bool // usernames marked with space, kept across filter edits
}

// openPicker puts the chooser over the finished frame. Opening it twice is a
// no-op, so a stray ctrl+p cannot wipe the marks.
func (m *Model) openPicker() {
	if m.pick != nil {
		return
	}
	p := &picker{marked: map[string]bool{}}
	p.filter = textinput.New()
	p.filter.Prompt = "filter › "
	p.filter.CharLimit = 40
	p.filter.Focus()
	m.pick = p
}

func (m *Model) closePicker() { m.pick = nil }

// picked is the row set the cursor walks: the saved names the filter matches,
// in list order. An empty filter matches everything.
func (m *Model) picked() []string {
	if m.pick == nil {
		return nil
	}
	filter := strings.ToLower(m.pick.filter.Value())
	out := make([]string, 0, len(m.list))
	for _, s := range m.list {
		if filter == "" || strings.Contains(strings.ToLower(s.user), filter) {
			out = append(out, s.user)
		}
	}
	return out
}

// selection is the action set: the marks when there are any, otherwise the row
// under the cursor. Names come back in list order, never filter order.
func (m *Model) selection() []string {
	if m.pick == nil {
		return nil
	}
	if len(m.pick.marked) > 0 {
		out := make([]string, 0, len(m.pick.marked))
		for _, s := range m.list {
			if m.pick.marked[s.user] {
				out = append(out, s.user)
			}
		}
		return out
	}
	rows := m.picked()
	if len(rows) == 0 {
		return nil
	}
	return []string{rows[min(max(m.pick.cur, 0), len(rows)-1)]}
}

// pickAct starts the selection and closes the popup. A live run gets the names
// added, the same as a bare entry.
func (m *Model) pickAct() tea.Cmd {
	names := m.selection()
	if len(names) == 0 {
		m.warn("nothing selected")
		return nil
	}
	m.closePicker()
	return m.startUsers(names)
}

// pickRemove deletes the selection from the saved list, marks included, and
// keeps the popup open so the rest can go too.
func (m *Model) pickRemove() {
	names := m.selection()
	if len(names) == 0 {
		m.warn("nothing selected")
		return
	}
	for _, name := range names {
		m.remove(name)
		delete(m.pick.marked, name)
	}
	m.clampPick()
}

// pickAuto flips the autostart group membership of the selection. setAutostart
// only ever takes an explicit state, so off is passed for a name already in.
func (m *Model) pickAuto() {
	names := m.selection()
	if len(names) == 0 {
		m.warn("nothing selected")
		return
	}
	for _, name := range names {
		if i := m.findSaved(name); i >= 0 && m.list[i].auto {
			m.setAutostart(name + " off")
			continue
		}
		m.setAutostart(name)
	}
	m.clampPick()
}

// clampPick keeps the cursor on a row after the filtered set shrank.
func (m *Model) clampPick() {
	if m.pick == nil {
		return
	}
	m.pick.cur = min(max(m.pick.cur, 0), max(len(m.picked())-1, 0))
}

// pickKey owns every key while the popup is open. Nothing falls through to the
// table, the history or stop-the-run.
func (m *Model) pickKey(msg tea.KeyMsg) tea.Cmd {
	p := m.pick
	rows := m.picked()
	last := max(len(rows)-1, 0)
	page := m.pickBody()

	switch msg.String() {
	case "esc", "ctrl+c":
		m.closePicker()
	case "enter":
		return m.pickAct()
	case "up":
		p.cur = max(p.cur-1, 0)
	case "down":
		p.cur = min(p.cur+1, last)
	case "pgup":
		p.cur = max(p.cur-page, 0)
	case "pgdown":
		p.cur = min(p.cur+page, last)
	case "home":
		p.cur = 0
	case "end":
		p.cur = last
	case " ":
		if len(rows) == 0 {
			break
		}
		i := min(max(p.cur, 0), last)
		if p.marked[rows[i]] {
			delete(p.marked, rows[i])
		} else {
			p.marked[rows[i]] = true
		}
		p.cur = min(i+1, last)
	case "ctrl+a":
		for _, name := range rows {
			p.marked[name] = true
		}
	case "ctrl+x":
		p.marked = map[string]bool{}
	case "ctrl+d":
		m.pickRemove()
	case "ctrl+g":
		m.pickAuto()
	case "tab":
		// Tab is the input line's completion key, so it must not reach the filter
		// as a literal tab and reset the cursor under the user.
	default:
		var cmd tea.Cmd
		p.filter, cmd = p.filter.Update(msg)
		p.cur, p.top = 0, 0
		return cmd
	}
	return nil
}

// pickBody is the popup body height at h lines: every row up to the room the
// frame leaves, at least three.
func (m *Model) pickBody() int {
	_, h := m.size()
	ih := min(max(len(m.picked()), 1), max(h-7, 3))
	if ih+6 > h {
		ih = max(h-6, 0)
	}
	return ih
}

// overlay draws the picker over the finished frame, centred.
func (m *Model) overlay(base []string, w, h int) []string {
	if m.pick == nil || h <= 0 {
		return base
	}
	out := make([]string, h)
	for i := range out {
		if i < len(base) {
			out[i] = padRight(base[i], w)
		} else {
			out[i] = strings.Repeat(" ", max(w, 0))
		}
	}

	pw := min(max(w-10, 28), 76)
	if w < 36 {
		pw = max(w-2, 12)
	}
	pw = min(pw, w)
	if pw < 4 {
		return out
	}
	ih := m.pickBody()
	ph := min(ih+6, h)
	left := max((w-pw)/2, 0)
	top := max((h-ph)/2, 0)

	rows := m.picked()
	if ih > 0 {
		if p := m.pick; p.cur < p.top {
			p.top = p.cur
		} else if p.cur >= p.top+ih {
			p.top = p.cur - ih + 1
		}
		m.pick.top = min(max(m.pick.top, 0), max(len(rows)-ih, 0))
	}

	cw := pw - 4
	m.pick.filter.Width = max(cw-10, 1)
	inner := []string{
		cut(m.pickHead(len(rows)), cw),
		cut(rule(cw), cw),
	}
	for i := range ih {
		if len(rows) == 0 {
			if i == 0 {
				inner = append(inner, cut(m.pickEmpty(), cw))
			} else {
				inner = append(inner, "")
			}
			continue
		}
		if row := m.pick.top + i; row < len(rows) {
			inner = append(inner, m.pickRow(rows[row], cw, row == m.pick.cur))
		} else {
			inner = append(inner, "")
		}
	}
	inner = append(inner,
		cut(m.pick.filter.View(), cw),
		cut(hintStyle.Render("space mark · enter start · ctrl+d remove · ctrl+g auto · esc close"), cw),
	)
	if room := max(ph-2, 0); len(inner) > room {
		inner = inner[:room]
	}

	// lipgloss Width is the block: padding sits inside it, the border outside.
	box := boxStyle.Width(pw - 2).Render(strings.Join(inner, "\n"))
	lines := strings.Split(box, "\n")
	for i, line := range lines {
		if y := top + i; y < h {
			out[y] = ansi.Cut(out[y], 0, left) + padRight(line, pw) + ansi.Cut(out[y], left+pw, 0)
		}
	}
	return out
}

// pickHead is the popup title: the filtered count, the marks, the filter, and a
// cue for each direction the body scrolls.
func (m *Model) pickHead(n int) string {
	head := titleStyle.Render("targets") + fmt.Sprintf(" %d · %d marked", n, len(m.pick.marked))
	if v := m.pick.filter.Value(); v != "" {
		head += ghostStyle.Render(fmt.Sprintf(" · filter %q", v))
	}
	if m.pick.top > 0 {
		head += hintStyle.Render(" ▴")
	}
	if m.pick.top+m.pickBody() < n {
		head += hintStyle.Render(" ▾")
	}
	return head
}

// pickEmpty is the one body line an empty row set gets.
func (m *Model) pickEmpty() string {
	if len(m.list) == 0 {
		return ghostStyle.Render("no saved targets · add one below")
	}
	return ghostStyle.Render("no match")
}

// pickRow is the mark, the name and, when the table holds the name, its cue and
// its size on the right. The cursor row is reversed across the full width, so
// the row space and enter act on is never in doubt.
func (m *Model) pickRow(name string, cw int, at bool) string {
	mark := "[ ]"
	if m.pick.marked[name] {
		mark = okStyle.Render("[x]")
	}
	left := mark + " @" + name
	line := cut(left, cw)
	if i, ok := m.byName[name]; ok {
		word, style := m.phaseCell(m.targets[i])
		right := style.Render(word)
		if size := m.targets[i].bytes; size > 0 {
			right += " " + ui.Bytes(size)
		}
		gap := max(cw-lipgloss.Width(left)-lipgloss.Width(right), 2)
		line = cut(left+strings.Repeat(" ", gap)+right, cw)
	}
	if at {
		return cursorStyle.Render(padRight(line, cw))
	}
	return line
}
