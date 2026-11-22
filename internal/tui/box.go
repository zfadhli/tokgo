package tui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// popupSize is a popup's outer width and height in a frame w by h: the width
// rule the picker has always had, and the height the caller asked for clamped
// to the frame it has to fit in.
func popupSize(w, want, h int) (pw, ph int) {
	pw = min(max(w-10, 28), 76)
	if w < 36 {
		pw = max(w-2, 12)
	}
	pw = min(pw, w)
	return pw, min(want, h)
}

// boxRender is the bordered box: the content lines, padded inside the border so
// every line reaches the popup width.
func boxRender(inner []string, pw int) []string {
	// lipgloss Width is the block: padding sits inside it, the border outside.
	box := boxStyle.Width(pw - 2).Render(strings.Join(inner, "\n"))
	return strings.Split(box, "\n")
}

// splice draws box lines over the finished frame at left, top. Every frame line
// is padded first, so a short line cannot shorten the popup row it sits beside,
// and the result is always the frame's own height.
func splice(base []string, w, h, left, top, pw int, lines []string) []string {
	out := make([]string, h)
	for i := range out {
		if i < len(base) {
			out[i] = padRight(base[i], w)
		} else {
			out[i] = strings.Repeat(" ", max(w, 0))
		}
	}
	for i, line := range lines {
		if y := top + i; y >= 0 && y < h {
			out[y] = ansi.Cut(out[y], 0, left) + padRight(line, pw) + ansi.Cut(out[y], left+pw, 0)
		}
	}
	return out
}

// overlay draws whichever popup is open over the finished frame.
func (m *Model) overlay(base []string, w, h int) []string {
	switch {
	case m.queue != nil:
		return m.queueOverlay(base, w, h)
	case m.pick != nil:
		return m.pickOverlay(base, w, h)
	}
	return base
}
