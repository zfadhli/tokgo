package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"tokgo/internal/app"
	"tokgo/internal/ui"
)

// queue is the poll queue popup: every target waiting for its next check, in
// the order the pool will reach them.
type queue struct {
	top int // first visible row, for a run too long to fit
}

// openQueue puts the poll queue over the finished frame. The popup reads the
// pool, so with no run in flight there is no schedule to show.
func (m *Model) openQueue() {
	if m.ctrl == nil {
		m.warn("no run in flight")
		return
	}
	if m.queue != nil {
		return
	}
	m.queue = &queue{}
}

func (m *Model) closeQueue() { m.queue = nil }

// queued is the targets the pool still has to check, in the order it will reach
// them. A target never polled yet is due as soon as the pool hands it a turn,
// so a zero due time sorts ahead of every real one.
func (m *Model) queued() []target {
	out := make([]target, 0, len(m.targets))
	for _, t := range m.targets {
		switch t.phase {
		case app.PhaseQueued, app.PhaseResolving, app.PhaseWaiting:
			out = append(out, t)
		}
	}
	slices.SortStableFunc(out, func(a, b target) int {
		switch {
		case a.next.IsZero() && b.next.IsZero():
		case a.next.IsZero():
			return -1
		case b.next.IsZero():
			return 1
		default:
			if c := a.next.Compare(b.next); c != 0 {
				return c
			}
		}
		return strings.Compare(a.label, b.label)
	})
	return out
}

// queueKey owns every key while the popup is open. There is no filter to type
// into, so anything unbound is ignored rather than reaching the input line.
func (m *Model) queueKey(msg tea.KeyMsg) tea.Cmd {
	q := m.queue
	if q == nil {
		return nil
	}
	page := max(m.queueBody(), 1)
	last := max(len(m.queued())-1, 0)
	switch msg.String() {
	case "esc", "ctrl+c":
		m.closeQueue()
	case "up":
		q.top = max(q.top-1, 0)
	case "down":
		q.top = min(q.top+1, last)
	case "pgup":
		q.top = max(q.top-page, 0)
	case "pgdown":
		q.top = min(q.top+page, last)
	case "home":
		q.top = 0
	case "end":
		q.top = last
	}
	// No cursor to keep on screen here, so the window itself is clamped: a page
	// past the end lands on the end, and a page back from there returns at once.
	q.top = min(max(q.top, 0), max(len(m.queued())-page, 0))
	return nil
}

// queueBody is the popup body height at h lines: every row up to the room the
// frame leaves, at least three.
func (m *Model) queueBody() int {
	_, h := m.size()
	ih := min(max(len(m.queued()), 1), max(h-7, 3))
	if ih+6 > h {
		ih = max(h-6, 0)
	}
	return ih
}

// queueOverlay draws the poll queue over the finished frame, centred.
func (m *Model) queueOverlay(base []string, w, h int) []string {
	if m.queue == nil || h <= 0 {
		return base
	}
	rows := m.queued()
	ih := m.queueBody()
	pw, ph := popupSize(w, ih+6, h)
	if pw < 4 {
		return base
	}
	left := max((w-pw)/2, 0)
	top := max((h-ph)/2, 0)
	m.queue.top = min(max(m.queue.top, 0), max(len(rows)-ih, 0))

	cw := pw - 4
	inner := []string{
		cut(m.queueHead(len(rows)), cw),
		cut(rule(cw), cw),
	}
	for i := range ih {
		switch {
		case len(rows) == 0 && i == 0:
			inner = append(inner, cut(m.queueEmpty(), cw))
		case len(rows) == 0 && i == 1 && m.recording() > 0:
			inner = append(inner, cut(ghostStyle.Render(fmt.Sprintf("%d recording", m.recording())), cw))
		case len(rows) == 0:
			inner = append(inner, "")
		case m.queue.top+i < len(rows):
			inner = append(inner, m.queueRow(rows[m.queue.top+i], cw))
		default:
			inner = append(inner, "")
		}
	}
	inner = append(inner, cut(m.queueHint(len(rows), ih), cw))
	if room := max(ph-2, 0); len(inner) > room {
		inner = inner[:room]
	}
	return splice(base, w, h, left, top, pw, boxRender(inner, pw))
}

// queueHead is the popup title: the queue length, the pool cadence, how many
// targets are recording meanwhile, and a cue for each way the body scrolls.
func (m *Model) queueHead(n int) string {
	head := titleStyle.Render("queue") + fmt.Sprintf(" %d · poll %s", n, ui.Duration(m.runPoll))
	if rec := m.recording(); rec > 0 {
		head += fmt.Sprintf(" · %d recording", rec)
	}
	if m.queue.top > 0 {
		head += hintStyle.Render(" ▴")
	}
	if m.queue.top+m.queueBody() < n {
		head += hintStyle.Render(" ▾")
	}
	return head
}

// recording is how many targets are capturing right now, the count the header
// shows and the popup repeats while the pool waits on the rest.
func (m *Model) recording() int {
	n := 0
	for _, t := range m.targets {
		if t.phase == app.PhaseRecording {
			n++
		}
	}
	return n
}

// queueEmpty is the one body line an empty queue gets.
func (m *Model) queueEmpty() string {
	if m.ctrl == nil {
		return ghostStyle.Render("no run in flight")
	}
	return ghostStyle.Render("nothing queued")
}

// queueHint is the popup's key line, shorter when the body does not scroll.
func (m *Model) queueHint(n, ih int) string {
	hint := "esc close"
	if n > ih {
		hint += " · pgup/pgdn scroll"
	}
	return hintStyle.Render(hint)
}

// queueRow is the cue, the label and, on the right, the gap to the check and
// the clock it lands on. The label gives way first: on a narrow popup the clock
// is dropped rather than clipped, because a cut clock reads as a wrong time.
func (m *Model) queueRow(t target, cw int) string {
	word, style := m.phaseCell(t)
	gapTime, clock := m.queueWhen(t)
	right := gapTime
	if clock != "" {
		right = gapTime + " " + clock
	}
	nameW := cw - phaseWidth - 1 - lipgloss.Width(right) - 1
	if nameW < 12 && clock != "" {
		right = gapTime
		nameW = cw - phaseWidth - 1 - lipgloss.Width(right) - 1
	}
	nameW = max(nameW, 6)
	left := padRight(style.Render(clip(word, phaseWidth)), phaseWidth) + " " +
		padRight(clip(t.label, nameW), nameW)
	space := max(cw-lipgloss.Width(left)-lipgloss.Width(right), 1)
	return cut(left+strings.Repeat(" ", space)+right, cw)
}

// queueWhen is the time of the next check: how long the target still waits, and
// the wall clock the pool gets to it. A target with no due time yet is due at
// once, and one whose turn already passed reads due instead of a negative. The
// clock is empty when there is no due time to name.
func (m *Model) queueWhen(t target) (gap, clock string) {
	if t.next.IsZero() {
		return ghostStyle.Render("due"), ""
	}
	now := m.now
	if now.IsZero() {
		now = time.Now()
	}
	gap = ghostStyle.Render("due")
	if t.next.After(now) {
		gap = ghostStyle.Render("in " + ui.Duration(t.next.Sub(now)))
	}
	return gap, ghostStyle.Render(t.next.Local().Format("15:04:05"))
}
