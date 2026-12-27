// Package tui is the interactive front end: one terminal screen with a target
// table, an activity pane and an input line. It drives the same cli.Parse and
// app.Runner as the flags path, so validation and behaviour cannot drift.
package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"tokgo/internal/app"
	"tokgo/internal/boot"
	"tokgo/internal/cli"
	"tokgo/internal/config"
	"tokgo/internal/logx"
	"tokgo/internal/telegram"
	"tokgo/internal/ui"
)

// maxLogLines bounds the retained scrollback; the view only ever shows the tail.
const maxLogLines = 2000

// autoStagger is the gap between two autostart targets, so opening the screen
// does not fire every liveness lookup from one address at once.
const autoStagger = 10 * time.Second

// defaultPoll is the poll cadence the flags default to, in seconds. The screen
// keeps the same default, so a saved file with no knob and a bare launch agree.
const defaultPoll = 15

type logLine struct {
	level string
	text  string
}

// event is one push onto the UI channel. Exactly one field is set: a console
// line, or a status for one target.
type event struct {
	line *logLine
	st   *app.Status
}

type (
	runDoneMsg struct{ err error }
	tickMsg    time.Time
)

// target is one row of the table: a username, or the single url / room id
// target keyed "".
type target struct {
	user   string
	label  string
	phase  app.Phase
	bytes  int64
	since  time.Time     // when the current phase started
	next   time.Time     // when this target's next liveness poll is due, waiting only
	active time.Duration // time spent in active phases, kept for the terminal row
	idle   bool          // saved, not part of any run
	auto   bool          // saved to start on its own when the screen opens
}

// settings is what the input commands change between runs.
type settings struct {
	once     bool
	duration int
	poll     int // seconds between liveness polls of one target
	output   string
	proxy    string
	telegram bool
}

// controller is the slice of the runner the screen needs, so tests can fake it.
type controller interface {
	Run(context.Context, []string) error
	OnStatus(func(app.Status))
	AddUser(string) error
	DropUser(string) bool
}

func defaultRunner(cfg config.Config, uploads telegram.Config) controller {
	return app.New(cfg, uploads)
}

// Model is the whole TUI state.
type Model struct {
	version string
	uploads telegram.Config
	cookies map[string]string
	in      <-chan event
	push    func(event)

	width  int
	height int
	now    time.Time

	settings settings
	section  int // selected sidebar group: idle, polling or live

	targets      []target
	byName       map[string]int
	list         []saved         // saved targets, in the order they were added
	pendingStart []string        // names waiting for their stagger window
	nextStart    time.Time       // when the next queued start is due
	userPath     string          // where list persists; "" disables saving
	settingsPath string          // where the input-line knobs persist; "" disables saving
	restarting   []string        // targets to start again once their run is gone
	compIdx      int             // cycling index into the live completion set
	top          int             // first table row on screen; the table scrolls past half a screen
	cur          int             // cursor row index into m.visible()
	marked       map[string]bool // usernames marked with space, kept across filter edits
	logs         []logLine
	started      time.Time
	ended        time.Time
	runPoll      time.Duration // the in-flight run's per-target cadence, not next-run settings
	finishing    bool
	quitAfter    bool // a quit is waiting for the run to remux and return
	result       error
	quit         bool
	cancel       context.CancelFunc
	ctx          context.Context
	users        []string

	input     textinput.Model
	search    textinput.Model
	searching bool
	history   []string
	histPos   int
	pick      *picker     // open target chooser; nil when closed
	comp      *completion // open completion dropdown; nil when closed

	makeRunner func(config.Config, telegram.Config) controller
	ctrl       controller
}

// New builds the one screen with the defaults the flags would give.
func New(version string, uploads telegram.Config, cookies map[string]string, in <-chan event) *Model {
	m := &Model{
		version:    version,
		uploads:    uploads,
		cookies:    cookies,
		in:         in,
		now:        time.Now(),
		settings:   settings{poll: defaultPoll},
		runPoll:    defaultPoll * time.Second,
		byName:     make(map[string]int),
		marked:     map[string]bool{},
		makeRunner: defaultRunner,
	}
	m.input = textinput.New()
	m.input.Prompt = "› "
	m.input.CharLimit = 400
	m.input.Width = 40
	m.input.Focus()
	m.search = textinput.New()
	m.search.Prompt = "⌕ "
	m.search.Placeholder = "search users"
	m.search.CharLimit = 64
	m.search.Width = 30
	m.search.PromptStyle = ghostStyle
	m.search.PlaceholderStyle = hintStyle
	return m
}

// Run starts the UI. It owns the log sink for the whole session so the runner's
// output lands in the view instead of corrupting it.
func Run(version string) error {
	ch := make(chan event, 512)
	push := func(ev event) {
		select {
		case ch <- ev:
		default: // a slow UI must never stall a capture or a status emitter
		}
	}
	logx.SetSink(func(level, text string) {
		push(event{line: &logLine{level: level, text: text}})
	})
	defer logx.SetSink(nil)

	if err := boot.CheckFFmpeg(""); err != nil {
		return err
	}
	cookies := boot.ReadCookies(boot.CookieFile)
	uploads, err := telegram.Load("telegram.json")
	if err != nil {
		logx.Warnf("telegram.json: %v", err)
	}

	m := New(version, uploads, cookies, ch)
	m.push = push
	m.loadSaved()
	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err = p.Run()
	m.stop()
	if errors.Is(err, tea.ErrProgramKilled) {
		return nil
	}
	return err
}

// stop aborts a run that is still in flight, so force-quitting the UI still
// ends the capture instead of orphaning it.
func (m *Model) stop() {
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
}

func (m *Model) Init() tea.Cmd { return tea.Batch(m.waitEvent(), tickCmd(), textinput.Blink) }

func (m *Model) waitEvent() tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-m.in
		if !ok {
			return nil
		}
		return ev
	}
}

func tickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.input.Width = max(msg.Width-3, 1)
		m.clampPane()
		return m, nil

	case event:
		if msg.line != nil {
			m.appendLog(*msg.line)
		}
		var cmd tea.Cmd
		if msg.st != nil {
			cmd = m.applyStatus(*msg.st)
		}
		return m, tea.Batch(m.waitEvent(), cmd)

	case tickMsg:
		m.now = time.Time(msg)
		return m, tea.Batch(tickCmd(), m.pumpStart())

	case runDoneMsg:
		m.result = msg.err
		m.ended = time.Now()
		m.ctrl = nil
		m.cancel = nil
		m.ctx = nil
		m.users = nil
		m.finishing = false
		if m.quitAfter {
			m.quit = true
			return m, tea.Quit
		}
		pending := m.restarting
		m.restarting = nil
		if len(pending) == 0 {
			return m, nil
		}
		if err := m.launch(pending); err != nil {
			m.warn(err.Error())
			return m, nil
		}
		return m, m.runCmd()

	case tea.KeyMsg:
		return m.key(msg)
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m *Model) appendLog(line logLine) {
	line.text = strings.ReplaceAll(line.text, "\n", " ")
	m.logs = append(m.logs, line)
	if len(m.logs) > maxLogLines {
		m.logs = m.logs[len(m.logs)-maxLogLines:]
	}
}

func (m *Model) key(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.pick != nil {
		return m, m.pickKey(msg)
	}
	// The open dropdown owns its keys before the global bindings and the
	// input: esc only closes it and never stops a run.
	if m.comp != nil {
		switch msg.String() {
		case "up":
			m.moveComp(-1)
			return m, nil
		case "down":
			m.moveComp(1)
			return m, nil
		case "pgup":
			m.moveComp(-compRows)
			return m, nil
		case "pgdown":
			m.moveComp(compRows)
			return m, nil
		case "enter":
			return m, m.compAccept(true)
		case "tab":
			return m, m.compAccept(false)
		case "esc", "ctrl+c":
			m.comp = nil
			return m, nil
		}
	}
	if m.searching {
		return m, m.searchKey(msg)
	}
	switch msg.String() {
	case "esc":
		if m.ctrl != nil {
			m.stopRun()
			return m, nil
		}
		m.input.SetValue("")
		m.histPos = len(m.history)
		return m, nil
	case "alt+up":
		m.recall(-1)
		return m, nil
	case "alt+down":
		m.recall(1)
		return m, nil
	case "up":
		m.moveCursor(-1)
		return m, nil
	case "down":
		m.moveCursor(1)
		return m, nil
	case "pgup":
		m.pageCursor(-1)
		return m, nil
	case "pgdown":
		m.pageCursor(1)
		return m, nil
	case "enter":
		if m.input.Value() == "" {
			return m, m.actSelection()
		}
		return m, m.submit()
	case "tab":
		m.complete()
		return m, nil
	case "ctrl+f":
		m.focusSearch()
		return m, nil
	case "left", "right":
		if m.input.Value() == "" {
			if msg.String() == "left" {
				m.moveSection(-1)
			} else {
				m.moveSection(1)
			}
			return m, nil
		}
	case "ctrl+p":
		m.comp = nil
		m.openPicker()
		return m, nil
	case " ":
		if m.input.Value() == "" {
			m.toggleMark()
			return m, nil
		}
	case "ctrl+a":
		if m.input.Value() == "" {
			m.markAll()
			return m, nil
		}
	case "ctrl+x":
		if m.input.Value() == "" {
			m.marked = map[string]bool{}
			return m, nil
		}
	case "ctrl+d":
		if m.input.Value() == "" {
			m.paneRemove()
			return m, nil
		}
	case "ctrl+g":
		if m.input.Value() == "" {
			m.paneAuto()
			return m, nil
		}
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.compIdx = 0
	m.refreshComp()
	return m, cmd
}

func (m *Model) submit() tea.Cmd {
	m.comp = nil
	line := strings.TrimSpace(m.input.Value())
	if line == "" {
		return nil
	}
	if !strings.HasPrefix(line, "/cookies ") {
		m.history = append(m.history, line)
		m.histPos = len(m.history)
	}
	m.input.SetValue("")
	if strings.HasPrefix(line, "/") {
		return m.command(line)
	}
	return m.startUsers(splitTargets(line))
}

func (m *Model) recall(delta int) {
	m.comp = nil
	if len(m.history) == 0 {
		return
	}
	next := min(max(m.histPos+delta, 0), len(m.history))
	m.histPos = next
	if next == len(m.history) {
		m.input.SetValue("")
		return
	}
	m.input.SetValue(m.history[next])
}

// panePage is one page of user rows: what the budget gives the pane, at least
// one row.
func (m *Model) panePage() int {
	w, h := m.size()
	rows, _, _ := m.budget(w, h)
	return max(rows, 1)
}

// moveCursor steps the pane cursor one row, clamped to the visible rows, and
// pulls the window over it.
func (m *Model) moveCursor(delta int) {
	rows := m.visible()
	m.cur = min(max(m.cur+delta, 0), max(len(rows)-1, 0))
	m.keepVisible()
}

// pageCursor moves the cursor and the visible window one pane page, both
// clamped, with the cursor kept visible.
func (m *Model) pageCursor(dir int) {
	rows := m.visible()
	page := m.panePage()
	m.cur = min(max(m.cur+dir*page, 0), max(len(rows)-1, 0))
	m.top = min(max(m.top+dir*page, 0), max(len(rows)-page, 0))
	m.keepVisible()
}

// keepVisible pulls the window over the cursor after either one moved, then
// clamps the window to the row set.
func (m *Model) keepVisible() {
	rows := m.visible()
	page := m.panePage()
	if m.cur < m.top {
		m.top = m.cur
	} else if m.cur >= m.top+page {
		m.top = m.cur - page + 1
	}
	m.top = min(max(m.top, 0), max(len(rows)-page, 0))
}

// clampPane keeps the cursor and the window legal after rows appeared, vanished
// or the frame changed.
func (m *Model) clampPane() {
	rows := m.visible()
	m.cur = min(max(m.cur, 0), max(len(rows)-1, 0))
	m.keepVisible()
}

// paneSelection is the action set: the marks when there are any, otherwise the
// row under the cursor. Marked names come back in saved-list order, then any
// marked name only the run holds, in target order. A row without a username
// yields none.
func (m *Model) paneSelection() []string {
	if len(m.marked) > 0 {
		out := make([]string, 0, len(m.marked))
		for _, s := range m.list {
			if m.marked[s.user] {
				out = append(out, s.user)
			}
		}
		for _, t := range m.targets {
			if t.user != "" && m.marked[t.user] && m.findSaved(t.user) < 0 {
				out = append(out, t.user)
			}
		}
		return out
	}
	rows := m.visible()
	if m.cur < 0 || m.cur >= len(rows) || rows[m.cur].user == "" {
		return nil
	}
	return []string{rows[m.cur].user}
}

// actSelection starts the pane selection, the marks when there are any and the
// cursor row otherwise. The marks clear once the names are on their way.
func (m *Model) actSelection() tea.Cmd {
	names := m.paneSelection()
	if len(names) == 0 {
		m.warn("nothing selected")
		return nil
	}
	cmd := m.startUsers(names)
	m.marked = map[string]bool{}
	return cmd
}

// toggleMark flips the mark on the cursor row and steps to the next row, the
// picker's space semantics. A row without a username is only warned about.
func (m *Model) toggleMark() {
	rows := m.visible()
	if len(rows) == 0 {
		return
	}
	i := min(max(m.cur, 0), len(rows)-1)
	user := rows[i].user
	if user == "" {
		m.warn("only usernames can be selected")
		return
	}
	if m.marked[user] {
		delete(m.marked, user)
	} else {
		m.marked[user] = true
	}
	m.moveCursor(1)
}

// markAll marks every visible row that has a username.
func (m *Model) markAll() {
	for _, t := range m.visible() {
		if t.user != "" {
			m.marked[t.user] = true
		}
	}
}

// paneRemove deletes the pane selection from the saved list, marks included,
// and keeps the screen open so the rest can go too.
func (m *Model) paneRemove() {
	names := m.paneSelection()
	if len(names) == 0 {
		m.warn("nothing selected")
		return
	}
	for _, name := range names {
		m.remove(name)
		delete(m.marked, name)
	}
	m.clampPane()
}

// paneAuto flips the autostart group membership of the pane selection without
// starting it, mirroring the picker's ctrl+g. applyAutostart only starts on the
// command path.
func (m *Model) paneAuto() {
	names := m.paneSelection()
	if len(names) == 0 {
		m.warn("nothing selected")
		return
	}
	for _, name := range names {
		if i := m.findSaved(name); i >= 0 && m.list[i].auto {
			m.applyAutostart(name+" off", false)
			continue
		}
		m.applyAutostart(name, false)
	}
	m.clampPane()
}

// focusSearch moves typing from the command line to the search bar.
func (m *Model) focusSearch() {
	m.comp = nil
	m.searching = true
	m.search.Focus()
	m.input.Blur()
}

// leaveSearch hands typing back to the command line, optionally clearing the
// query and returning the list to the top.
func (m *Model) leaveSearch(clear bool) {
	m.searching = false
	if clear {
		m.search.SetValue("")
		m.cur, m.top = 0, 0
	}
	m.search.Blur()
	m.input.Focus()
}

// moveSection selects another sidebar group and resets the list window.
func (m *Model) moveSection(delta int) {
	m.section = min(max(m.section+delta, 0), len(groupNames)-1)
	m.cur, m.top = 0, 0
}

// switchSection wraps around the sidebar groups from the search bar, resetting
// the list window like any other section change.
func (m *Model) switchSection(delta int) {
	m.section = ((m.section+delta)%len(groupNames) + len(groupNames)) % len(groupNames)
	m.cur, m.top = 0, 0
}

// searchKey owns keys while the search bar is focused.
func (m *Model) searchKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "ctrl+f", "enter":
		m.leaveSearch(false)
		return nil
	case "esc", "ctrl+c":
		m.leaveSearch(true)
		return nil
	case "up":
		m.moveCursor(-1)
		return nil
	case "down":
		m.moveCursor(1)
		return nil
	case "pgup":
		m.pageCursor(-1)
		return nil
	case "pgdown":
		m.pageCursor(1)
		return nil
	case "tab":
		m.switchSection(1)
		return nil
	case "shift+tab":
		m.switchSection(-1)
		return nil
	}
	var cmd tea.Cmd
	m.search, cmd = m.search.Update(msg)
	m.cur, m.top = 0, 0
	return cmd
}

func (m *Model) stopRun() {
	if m.ctrl == nil {
		return
	}
	m.finishing = true
	m.restarting = nil
	m.pendingStart = nil
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
}

// launch validates the names through the CLI and installs the run's runner. It
// returns only setup errors; the caller returns runCmd so the blocking Run
// executes as a tea.Cmd and reports back through runDoneMsg.
func (m *Model) launch(names []string) error {
	parsed, err := cli.Parse(m.argv(names))
	if err != nil {
		return err
	}
	cfg := parsed.Config
	cfg.Cookies = m.cookies
	if cfg.OutputDir != "" {
		if err := os.MkdirAll(cfg.OutputDir, 0o755); err != nil {
			return err
		}
	}

	now := m.now
	if now.IsZero() {
		now = time.Now()
	}
	ctx, cancel := context.WithCancel(context.Background())
	runner := m.makeRunner(cfg, m.uploads)
	m.ctrl = runner
	m.cancel = cancel
	m.ctx = ctx
	m.users = parsed.Users
	m.started = now
	m.now = now
	m.runPoll = cfg.PollInterval
	if m.runPoll <= 0 {
		// An unset tick falls back to the default, so the row countdown and the
		// header agree with the runner instead of reading zero seconds.
		m.runPoll = defaultPoll * time.Second
	}
	m.ended = time.Time{}
	m.finishing = false
	m.result = nil
	m.seed(cfg, parsed.Users, now)
	runner.OnStatus(func(s app.Status) {
		if m.push != nil {
			m.push(event{st: &s})
		}
	})
	return nil
}

func (m *Model) runCmd() tea.Cmd {
	ctrl, ctx, users := m.ctrl, m.ctx, m.users
	return func() tea.Msg {
		return runDoneMsg{ctrl.Run(ctx, users)}
	}
}

// startUsers starts a run when idle and adds to the live one otherwise. Both
// paths remember the names first, so what the screen shows is what it saves.
// A manual start also takes the name out of the boot queue.
func (m *Model) startUsers(names []string) tea.Cmd {
	if len(names) == 0 {
		return nil
	}
	m.forgetStart(names...)
	m.remember(names)
	if m.ctrl != nil {
		m.addToRun(names)
		return nil
	}
	if err := m.launch(names); err != nil {
		m.warn(err.Error())
		return nil
	}
	return m.runCmd()
}

func (m *Model) addToRun(names []string) {
	for _, name := range names {
		if err := m.ctrl.AddUser(name); err != nil && !errors.Is(err, app.ErrUserRunning) {
			m.warn(err.Error())
		}
	}
}

// loadSaved reads the target list and the input-line settings, so the screen
// opens on what the last session saved. The autostart group joins the queue
// here, with the first one already due.
func (m *Model) loadSaved() {
	m.userPath = targetFile()
	m.settingsPath = settingsFile()
	m.list = loadTargets(m.userPath)
	m.settings = m.savedSettings()
	m.pendingStart = m.autoNames()
	m.nextStart = m.now
	m.syncRows()
}

// savedNames is the whole list, in the order the file holds it.
func (m *Model) savedNames() []string {
	out := make([]string, 0, len(m.list))
	for _, s := range m.list {
		out = append(out, s.user)
	}
	return out
}

// autoNames is the autostart group: the names that start when the screen opens.
func (m *Model) autoNames() []string {
	var out []string
	for _, s := range m.list {
		if s.auto {
			out = append(out, s.user)
		}
	}
	return out
}

// findSaved is the index of a name in the list, or -1.
func (m *Model) findSaved(user string) int {
	return slices.IndexFunc(m.list, func(s saved) bool { return s.user == user })
}

// writeList saves the list, warning instead of failing when the disk says no.
func (m *Model) writeList() {
	if err := saveTargets(m.userPath, m.list); err != nil {
		m.warn("cannot save the target list: " + err.Error())
	}
}

// savedSettings is the stored knobs with the limits the flags enforce applied,
// so a hand-edited file cannot make a launch fail.
func (m *Model) savedSettings() settings {
	out := settings{poll: defaultPoll}
	saved, err := readSettings(m.settingsPath)
	if err != nil {
		m.warn("settings.json: " + err.Error())
		return out
	}
	out.once = saved.Once
	out.duration = saved.Duration
	// A file written by 0.2.x holds minutes in Interval; anything newer holds
	// seconds in PollSeconds, which wins so a stale legacy key cannot override.
	switch {
	case saved.PollSeconds > 0:
		out.poll = saved.PollSeconds
	case saved.Interval > 0:
		out.poll = saved.Interval * 60
	}
	out.output = saved.Output
	out.proxy = saved.Proxy
	out.telegram = saved.Telegram
	if out.poll < 1 {
		out.poll = defaultPoll
	}
	if out.duration < 0 {
		out.duration = 0
	}
	return out
}

// saveSettings writes the knobs back after a command changes them.
func (m *Model) saveSettings() {
	err := writeSettings(m.settingsPath, storedSettings{
		Once:        m.settings.once,
		Duration:    m.settings.duration,
		PollSeconds: m.settings.poll,
		Output:      m.settings.output,
		Proxy:       m.settings.proxy,
		Telegram:    m.settings.telegram,
	})
	if err != nil {
		m.warn("cannot save the settings: " + err.Error())
	}
}

// syncRows gives every saved name a row. Rows already on screen, running or
// terminal, are left alone.
func (m *Model) syncRows() {
	now := m.now
	if now.IsZero() {
		now = time.Now()
	}
	for _, s := range m.list {
		if _, ok := m.byName[s.user]; ok {
			continue
		}
		m.targets = append(m.targets, target{user: s.user, label: statusLabel(s.user), idle: true, auto: s.auto, since: now})
		m.byName[s.user] = len(m.targets) - 1
	}
}

// remember appends unseen usernames to the saved list and writes it back. A url
// or a room id cannot be saved: they only ever run once.
func (m *Model) remember(names []string) {
	added := false
	for _, name := range names {
		if isRoomID(name) || strings.Contains(name, "tiktok.com") {
			m.warn("only usernames are saved · " + name + " runs once")
			continue
		}
		if !isUsername(name) {
			m.warn("not a username · " + name)
			continue
		}
		if m.findSaved(name) >= 0 {
			continue
		}
		m.list = append(m.list, saved{user: name})
		added = true
	}
	if !added {
		return
	}
	m.writeList()
	m.syncRows()
}

// restart stops one target and starts it again once its recording is gone. The
// terminal status only arrives after the remux, so the two never overlap.
func (m *Model) restart(raw string) tea.Cmd {
	user := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if user == "" {
		m.warn("restart needs a username")
		return nil
	}
	m.remember([]string{user})
	if m.ctrl == nil {
		return m.startUsers([]string{user})
	}
	if !m.ctrl.DropUser(user) {
		m.addToRun([]string{user})
		return nil
	}
	m.restarting = append(m.restarting, user)
	m.appendLog(logLine{level: "START", text: "restarting @" + user})
	return nil
}

// remove takes a target off the saved list, and stops it when it is still
// recording: a name you removed should not keep writing files.
func (m *Model) remove(raw string) {
	user := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if user == "" {
		m.warn("remove needs a username")
		return
	}
	i := m.findSaved(user)
	if i < 0 {
		m.warn("@" + user + " is not saved")
		return
	}
	m.list = slices.Delete(m.list, i, i+1)
	delete(m.marked, user)
	m.writeList()
	m.forgetRestart(user)
	m.forgetStart(user)
	// A target the run still holds keeps its row until the terminal status, so
	// the stopped capture stays visible with its size.
	if !(m.ctrl != nil && m.ctrl.DropUser(user)) {
		m.dropRow(user)
	}
	m.appendLog(logLine{level: "INFO", text: "removed @" + user})
}

// dropRow takes one row out of the table and closes the gap it leaves.
func (m *Model) dropRow(user string) {
	i, ok := m.byName[user]
	if !ok {
		return
	}
	m.targets = slices.Delete(m.targets, i, i+1)
	m.byName = make(map[string]int, len(m.targets))
	for j, t := range m.targets {
		m.byName[t.user] = j
	}
	m.clampPane()
}

// showConfig prints what the next run would use. The live run keeps the values
// it started with, so it says so rather than pretending they changed.
func (m *Model) showConfig() {
	mode := fmt.Sprintf("wait for live, poll %s", ui.Duration(time.Duration(m.settings.poll)*time.Second))
	if m.settings.once {
		mode = "record once"
	}
	duration := "no cap"
	if m.settings.duration > 0 {
		duration = fmt.Sprintf("%d min", m.settings.duration)
	}
	proxy := m.settings.proxy
	if proxy == "" {
		proxy = "none"
	}
	telegram := "off"
	if m.settings.telegram {
		telegram = "on"
	}
	rows := [][2]string{
		{"mode", mode},
		{"duration", duration},
		{"output", m.outputDir()},
		{"proxy", proxy},
		{"telegram", telegram},
		{"cookies", cli.CookieLine(m.cookies)},
		{"targets", fmt.Sprintf("%d saved · %d autostart · %s", len(m.list), len(m.autoNames()), m.userPath)},
	}
	for _, row := range rows {
		value := row[1]
		if value == "" {
			value = "not saved"
		}
		m.appendLog(logLine{level: "INFO", text: padRight(row[0], 10) + " " + value})
	}
	if m.ctrl != nil {
		m.appendLog(logLine{level: "INFO", text: "a run is in flight · changes apply to the next run"})
	}
}

// pumpStart starts one queued target per stagger window. The queue serves the
// autostart group and /start all alike, and it is independent of a run's
// lifetime, so a /once run that ends hands the next name its turn instead of
// dropping it.
func (m *Model) pumpStart() tea.Cmd {
	if len(m.pendingStart) == 0 || m.now.Before(m.nextStart) {
		return nil
	}
	user := m.pendingStart[0]
	m.pendingStart = m.pendingStart[1:]
	m.nextStart = m.now.Add(autoStagger)
	m.appendLog(logLine{level: "INFO", text: fmt.Sprintf("starting @%s · %d queued", user, len(m.pendingStart))})
	return m.startUsers([]string{user})
}

// applyAutostart parses /autostart. An empty argument lists the groups, off
// clears the mark without stopping a running target, and on marks the target.
// start makes the on path start monitoring now; the picker marks without it.
func (m *Model) applyAutostart(raw string, start bool) tea.Cmd {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if len(fields) == 0 {
		m.showGroups()
		return nil
	}
	user := fields[0]
	on := true
	switch strings.ToLower(strings.Join(fields[1:], " ")) {
	case "", "on":
	case "off":
		on = false
	default:
		m.warn("autostart takes a username, then on or off")
		return nil
	}
	if !isUsername(user) {
		m.warn("not a username · " + user)
		return nil
	}
	m.markAutostart(user, on)
	if !on {
		m.forgetStart(user)
		m.appendLog(logLine{level: "INFO", text: "autostart @" + user + " off"})
		return nil
	}
	if !start {
		m.appendLog(logLine{level: "INFO", text: "autostart @" + user + " · starts with the next tokgo tui"})
		return nil
	}
	m.appendLog(logLine{level: "INFO", text: "autostart @" + user + " · starting"})
	return m.startUsers([]string{user})
}

// markAutostart writes one target's membership in the autostart group, adding
// it to the saved list when unseen and keeping the visible row in step.
func (m *Model) markAutostart(user string, on bool) {
	i := m.findSaved(user)
	if i < 0 {
		m.list = append(m.list, saved{user: user, auto: on})
		i = len(m.list) - 1
		m.syncRows()
	} else {
		m.list[i].auto = on
	}
	if r, ok := m.byName[user]; ok {
		m.targets[r].auto = on
	}
	m.writeList()
}

// showGroups prints the two halves of the saved list, so membership is visible
// without opening the file.
func (m *Model) showGroups() {
	if len(m.list) == 0 {
		m.warn("no saved targets · /add <name>")
		return
	}
	auto := m.autoNames()
	var manual []string
	for _, s := range m.list {
		if !s.auto {
			manual = append(manual, s.user)
		}
	}
	m.appendLog(logLine{level: "INFO", text: fmt.Sprintf("autostart %d · %s", len(auto), nameList(auto))})
	m.appendLog(logLine{level: "INFO", text: fmt.Sprintf("manual    %d · %s", len(manual), nameList(manual))})
}

// nameList renders names for one log line, or none.
func nameList(users []string) string {
	if len(users) == 0 {
		return "none"
	}
	out := make([]string, 0, len(users))
	for _, user := range users {
		out = append(out, "@"+user)
	}
	return strings.Join(out, " ")
}

// outputDir is the directory recordings land in, defaulting to the working
// directory the way the flags do.
func (m *Model) outputDir() string {
	if m.settings.output != "" {
		return m.settings.output
	}
	if wd, err := os.Getwd(); err == nil {
		return wd + " (default)"
	}
	return "the current directory"
}

// setCookies stores the TikTok login cookie and writes it back for the next
// launch. The value itself never reaches the activity pane.
func (m *Model) setCookies(raw string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		if set := m.cookies["sessionid_ss"]; set != "" {
			m.appendLog(logLine{level: "INFO", text: "sessionid_ss " + maskSecret(set)})
			return
		}
		m.warn("no sessionid_ss set · /cookies <value>")
		return
	}
	if m.cookies == nil {
		m.cookies = map[string]string{}
	}
	m.cookies["sessionid_ss"] = value
	if err := boot.SaveCookies(boot.CookieFile, m.cookies); err != nil {
		m.warn("cannot write cookies.json: " + err.Error())
	} else {
		m.appendLog(logLine{level: "INFO", text: "sessionid_ss " + maskSecret(value) + " saved to cookies.json"})
	}
	m.nextRun("cookies")
}

// maskSecret keeps a credential out of the activity pane. The last four bytes
// are enough to tell two values apart.
func maskSecret(v string) string {
	if len(v) > 4 {
		return "••••" + v[len(v)-4:]
	}
	return "••••"
}

func (m *Model) warn(text string) {
	m.appendLog(logLine{level: "WARN", text: text})
}

// command is one input-line command: what the help prints, and what tab
// completes.
type command struct {
	name string
	args string // argument hint; "" when the command takes none
	help string
}

var commands = []command{
	{"add", "<name,...>", "save names to the list, and add them to a live run"},
	{"autostart", "<name> [off]", "start this target now and when tokgo tui opens, off to stop that"},
	{"start", "<name|all>", "start one saved target, or every saved target 10s apart"},
	{"pick", "", "choose saved targets in a popup, space marks · enter starts"},
	{"restart", "<name>", "stop one target, let it remux, then start it again"},
	{"remove", "<name>", "take one target off the saved list"},
	{"drop", "<name>", "stop one target, keep it in the list"},
	{"config", "", "show the settings the next run will use"},
	{"cookies", "<sessionid_ss>", "set the TikTok login cookie, saved to cookies.json"},
	{"once", "", "record one session per target"},
	{"wait", "", "wait for the next stream (default)"},
	{"duration", "<min>", "cap each session in minutes, 0 = no cap"},
	{"interval", "<sec>", "seconds between liveness polls, minimum 1"},
	{"output", "<dir>", "output directory"},
	{"proxy", "<url>", "proxy for lookups, alone clears it"},
	{"telegram", "on|off", "upload each recording when it is written"},
	{"stop", "<name|all>", "stop one target, or the whole run and remux what was captured"},
	{"quit", "", "stop the run, finish its remux, then exit"},
	{"help", "", "show this list"},
}

// candidates lists whole replacement lines for tab: the command names while the
// first word is typed, then the argument of the command that is spelled out.
func (m *Model) candidates(value string) []string {
	if !strings.HasPrefix(value, "/") {
		return nil
	}
	name, arg, hasArg := strings.Cut(value, " ")
	if !hasArg {
		var out []string
		typed := strings.TrimPrefix(value, "/")
		for _, c := range commands {
			if strings.HasPrefix(c.name, typed) {
				out = append(out, "/"+c.name)
			}
		}
		return out
	}
	if strings.ContainsAny(arg, " ,") {
		return nil
	}
	var out []string
	for _, v := range m.argValues(strings.TrimPrefix(name, "/")) {
		if strings.HasPrefix(v, arg) {
			out = append(out, name+" "+v)
		}
	}
	return out
}

// usernames is the completion pool: the saved list in order, then whatever the
// run holds that the list does not.
func (m *Model) usernames() []string {
	out := m.savedNames()
	for _, t := range m.targets {
		if t.user == "" || slices.Contains(out, t.user) {
			continue
		}
		out = append(out, t.user)
	}
	return out
}

// complete fills the longest shared prefix, then cycles the candidates on each
// further tab. A bare command gets a trailing space so the next word is clean.
func (m *Model) complete() {
	cands := m.candidates(m.input.Value())
	if len(cands) == 0 {
		return
	}
	value := cands[0]
	for _, cand := range cands[1:] {
		value = commonPrefix(value, cand)
	}
	if len(value) > len(m.input.Value()) {
		m.compIdx = 0
	} else {
		value = cands[m.compIdx%len(cands)]
		m.compIdx++
	}
	if !strings.Contains(value, " ") {
		value += " "
	}
	m.input.SetValue(value)
	m.input.CursorEnd()
}

func commonPrefix(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	return a[:i]
}

func (m *Model) command(line string) tea.Cmd {
	name, rest, _ := strings.Cut(strings.TrimPrefix(line, "/"), " ")
	rest = strings.TrimSpace(rest)
	switch name {
	case "add":
		names := splitTargets(rest)
		if len(names) == 0 {
			m.warn("add needs a username")
			break
		}
		m.remember(names)
		if m.ctrl != nil {
			m.addToRun(names)
		}
	case "autostart":
		return m.applyAutostart(rest, true)
	case "pick":
		m.openPicker()
	case "start":
		if rest == "" {
			m.warn("start needs a username or all")
			break
		}
		if rest != "all" {
			return m.startUsers(splitTargets(rest))
		}
		names := m.savedNames()
		if len(names) == 0 {
			m.warn("no saved targets · /add <name>")
			break
		}
		// /start all has the last word on the queue, so the list order wins over
		// whatever the boot stagger had left.
		m.pendingStart = names
		m.nextStart = m.now
		return m.pumpStart()
	case "restart":
		return m.restart(rest)
	case "remove":
		m.remove(rest)
	case "config":
		m.showConfig()
	case "cookies":
		m.setCookies(rest)
	case "once":
		m.settings.once = true
		m.saveSettings()
		m.nextRun("once")
	case "wait":
		m.settings.once = false
		m.saveSettings()
		m.nextRun("wait")
	case "duration":
		m.applySetting("-duration", rest, "duration", func(cfg config.Config) {
			m.settings.duration = cfg.Duration
		})
	case "interval":
		m.applySetting("-poll_interval", rest, "interval", func(cfg config.Config) {
			m.settings.poll = int(cfg.PollInterval / time.Second)
		})
	case "output":
		m.applySetting("-output", rest, "", func(cfg config.Config) {
			m.settings.output = cfg.OutputDir
		})
	case "proxy":
		m.applySetting("-proxy", rest, "", func(cfg config.Config) {
			m.settings.proxy = cfg.Proxy
		})
	case "telegram":
		m.setTelegram(rest)
	case "drop":
		m.drop(rest)
	case "stop":
		m.stopCommand(rest)
	case "quit":
		// A run still has a remux to finish, so the first quit stops it and
		// waits; a second one leaves without it.
		if m.ctrl != nil && !m.quitAfter {
			m.stopRun()
			m.quitAfter = true
			m.appendLog(logLine{level: "STOP", text: "quitting · finishing remux"})
			return nil
		}
		m.stop()
		m.quit = true
		return tea.Quit
	case "help":
		for _, c := range commands {
			m.appendLog(logLine{level: "INFO", text: padRight("/"+c.name+" "+c.args, 18) + " " + c.help})
		}
	default:
		m.warn("unknown command /" + name)
	}
	return nil
}

func (m *Model) applySetting(flag, raw, label string, set func(config.Config)) {
	cfg, err := m.check(flag, raw)
	if err != nil {
		m.warn(err.Error())
		return
	}
	set(cfg)
	m.saveSettings()
	if label != "" {
		m.nextRun(label)
	}
}

func (m *Model) nextRun(label string) {
	if m.ctrl != nil {
		m.warn(label + " applies to the next run")
	}
}

func (m *Model) setTelegram(raw string) {
	switch strings.ToLower(raw) {
	case "on":
		m.settings.telegram = true
	case "off":
		m.settings.telegram = false
	default:
		m.warn("telegram takes on or off")
		return
	}
	m.saveSettings()
}

// drop stops one target and leaves it in the list. A target still waiting for
// its stagger window is cancelled instead, so a queued name cannot start after
// a stop.
func (m *Model) drop(raw string) {
	user := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if user == "" {
		m.warn("drop needs a username")
		return
	}
	m.forgetRestart(user)
	queued := slices.Contains(m.pendingStart, user)
	m.forgetStart(user)
	if m.ctrl != nil {
		m.ctrl.DropUser(user)
		return
	}
	if !queued {
		m.warn(app.ErrNotRunning.Error())
		return
	}
	m.appendLog(logLine{level: "STOP", text: "stopped @" + user + " · not started"})
}

// stopCommand stops one target with its name, or the whole run with all, a
// bare command or nothing typed at all.
func (m *Model) stopCommand(raw string) {
	name := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if name != "" && name != "all" {
		m.drop(name)
		return
	}
	if m.ctrl == nil {
		m.warn(app.ErrNotRunning.Error())
		return
	}
	m.stopRun()
}

// check runs the candidate settings through the CLI with a placeholder target,
// so a command accepts exactly what the flags accept.
func (m *Model) check(flag, raw string) (config.Config, error) {
	args := withFlag(m.argv([]string{"placeholder"}), flag, raw)
	parsed, err := cli.Parse(args)
	return parsed.Config, err
}

func withFlag(args []string, flag, raw string) []string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] != flag {
			continue
		}
		out := append([]string(nil), args[:i+1]...)
		out = append(out, raw)
		return append(out, args[i+2:]...)
	}
	return append(args, flag, raw)
}

// seed lists the targets the settings promised before any status arrives, so
// the screen never opens empty: the url or room id of this run, the saved names
// still idle, then the names this run holds.
func (m *Model) seed(cfg config.Config, users []string, now time.Time) {
	m.targets = nil
	m.byName = make(map[string]int, len(m.list)+len(users)+1)
	add := func(row target) {
		m.byName[row.user] = len(m.targets)
		m.targets = append(m.targets, row)
	}
	switch {
	case cfg.URL != "":
		add(target{label: cfg.URL, since: now})
	case cfg.RoomID != "":
		add(target{label: "room " + cfg.RoomID, since: now})
	}
	for _, s := range m.list {
		if _, ok := m.byName[s.user]; ok {
			continue
		}
		add(target{user: s.user, label: statusLabel(s.user), idle: true, auto: s.auto, since: now})
	}
	for _, user := range users {
		i, ok := m.byName[user]
		if !ok {
			add(target{user: user, label: statusLabel(user), phase: app.PhaseQueued, since: now})
			continue
		}
		t := &m.targets[i]
		t.idle = false
		t.phase = app.PhaseQueued
		t.bytes = 0
		t.active = 0
		t.since = now
	}
}

// applyStatus merges one status into the rows. An unknown user becomes a row,
// so a target added mid-run shows up without a separate list. A terminal status
// is also the moment a restarted target is handed back to the runner.
func (m *Model) applyStatus(s app.Status) tea.Cmd {
	now := m.now
	if now.IsZero() {
		now = time.Now()
	}
	i, ok := m.byName[s.User]
	if !ok {
		m.targets = append(m.targets, target{user: s.User, label: statusLabel(s.User), since: now})
		i = len(m.targets) - 1
		m.byName[s.User] = i
	}
	t := &m.targets[i]
	t.idle = false
	// Only a waiting panel has a due time; every other phase clears it, so a row
	// that went live or ended cannot keep an old countdown.
	if s.Phase == app.PhaseWaiting {
		t.next = s.Next
	} else {
		t.next = time.Time{}
	}
	// A poll cycle announces waiting again after every failed check, so a repeat
	// of the same phase restarts the countdown instead of leaving it at zero.
	if t.phase != s.Phase || s.Phase == app.PhaseWaiting {
		if t.phase.Active() {
			t.active += now.Sub(t.since)
		}
		t.phase = s.Phase
		t.since = now
		if s.Phase == app.PhaseRecording {
			t.bytes = 0
		}
	}
	if s.Bytes > 0 {
		t.bytes = s.Bytes
	}
	m.clampPane()
	m.resume(s.User, s.Phase)
	return nil
}

// forgetRestart drops a queued restart, so a later drop wins over an earlier
// restart.
func (m *Model) forgetRestart(user string) {
	if i := slices.Index(m.restarting, user); i >= 0 {
		m.restarting = slices.Delete(m.restarting, i, i+1)
	}
}

// forgetStart drops names from the stagger queue, so a manual start or a drop
// is the last word on whether they run.
func (m *Model) forgetStart(users ...string) {
	for _, user := range users {
		if i := slices.Index(m.pendingStart, user); i >= 0 {
			m.pendingStart = slices.Delete(m.pendingStart, i, i+1)
		}
	}
}

// resume hands a restarting target back to the live run. A run that is already
// gone keeps the name queued for runDoneMsg, which launches the next one.
func (m *Model) resume(user string, phase app.Phase) {
	if !phase.Terminal() || m.ctrl == nil {
		return
	}
	i := slices.Index(m.restarting, user)
	if i < 0 {
		return
	}
	switch err := m.ctrl.AddUser(user); {
	case err == nil:
		m.restarting = slices.Delete(m.restarting, i, i+1)
	case errors.Is(err, app.ErrNotRunning):
		return
	default:
		m.restarting = slices.Delete(m.restarting, i, i+1)
		m.warn(err.Error())
	}
}

func statusLabel(user string) string {
	if user == "" {
		return "stream"
	}
	return "@" + user
}

// argv renders the settings plus the names into the exact flags the CLI takes.
func (m *Model) argv(names []string) []string {
	var args []string
	if m.settings.once {
		args = append(args, "-once")
	}
	switch {
	case len(names) > 1:
		args = append(args, "-user", strings.Join(names, ","))
	case len(names) == 1 && isRoomID(names[0]):
		args = append(args, "-room_id", names[0])
	case len(names) == 1 && strings.Contains(names[0], "tiktok.com"):
		args = append(args, "-url", names[0])
	case len(names) == 1:
		args = append(args, "-user", names[0])
	}
	args = append(args, "-duration", strconv.Itoa(m.settings.duration))
	if m.settings.poll != defaultPoll {
		args = append(args, "-poll_interval", strconv.Itoa(m.settings.poll))
	}
	if m.settings.output != "" {
		args = append(args, "-output", m.settings.output)
	}
	if m.settings.proxy != "" {
		args = append(args, "-proxy", m.settings.proxy)
	}
	if m.settings.telegram {
		args = append(args, "-telegram")
	}
	return args
}

// splitTargets accepts the input line's commas and spaces, and drops the @ the
// runner does not want.
func splitTargets(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	})
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		field = strings.TrimPrefix(field, "@")
		if field != "" {
			out = append(out, field)
		}
	}
	return out
}

func isRoomID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// isUsername accepts what TikTok allows in a handle: 2 to 24 letters, digits,
// underscores and periods. Room ids and urls are refused before it is asked.
func isUsername(s string) bool {
	if len(s) < 2 || len(s) > 24 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}
