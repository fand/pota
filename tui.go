package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type rowKind int

const (
	rowHost rowKind = iota
	rowProfile
	rowPort
	rowInfo
)

type row struct {
	kind    rowKind
	host    string
	profile string
	ports   []int // profile: its ports; port: the one port
	text    string
}

// portState is "up", "reconnecting", or "" when the host does not want it.
func portState(hs HostStatus, port int) string {
	for _, p := range hs.Ports {
		if p.Port == port {
			return p.State
		}
	}
	return ""
}

// otherHolder returns another host that wants the port, if any.
func otherHolder(hosts []HostStatus, host string, port int) string {
	for _, hs := range hosts {
		if hs.Name != host && portState(hs, port) != "" {
			return hs.Name
		}
	}
	return ""
}

func findHost(hosts []HostStatus, name string) HostStatus {
	for _, hs := range hosts {
		if hs.Name == name {
			return hs
		}
	}
	return HostStatus{Name: name}
}

// buildRows makes the tree: each host, its profiles, their ports.
func buildRows(cfg *Config, hosts []HostStatus) []row {
	var rows []row
	for _, h := range cfg.Hosts {
		hs := findHost(hosts, h.Name)
		rows = append(rows, row{kind: rowHost, host: h.Name, text: hostLabel(hs)})
		if len(h.Profiles) == 0 {
			rows = append(rows, row{kind: rowInfo, host: h.Name, text: "  " + dimSt.Render("no profiles")})
		}
		for _, p := range h.Profiles {
			rows = append(rows, row{kind: rowProfile, host: h.Name, profile: p.Name, ports: p.Ports,
				text: "  " + profileBox(hs, p.Ports) + " " + boldSt.Render(p.Name)})
			for _, port := range p.Ports {
				rows = append(rows, row{kind: rowPort, host: h.Name, profile: p.Name, ports: []int{port},
					text: "      " + portLabel(hosts, hs, port)})
			}
		}
	}
	return rows
}

func hostLabel(hs HostStatus) string {
	switch {
	case hs.Connected:
		return okSt.Render("●") + " " + boldSt.Render(hs.Name)
	case len(hs.Ports) > 0:
		return warnSt.Render("◌") + " " + boldSt.Render(hs.Name) + "  " + warnSt.Render("reconnecting")
	default:
		return dimSt.Render("○") + " " + boldSt.Render(hs.Name)
	}
}

func profileBox(hs HostStatus, ports []int) string {
	on := 0
	for _, p := range ports {
		if portState(hs, p) != "" {
			on++
		}
	}
	switch {
	case on > 0 && on == len(ports):
		return okSt.Render("[x]")
	case on > 0:
		return warnSt.Render("[-]")
	default:
		return "[ ]"
	}
}

func portLabel(hosts []HostStatus, hs HostStatus, port int) string {
	p := strconv.Itoa(port)
	switch portState(hs, port) {
	case PortUp:
		return okSt.Render("[x] " + p)
	case PortReconnecting:
		return warnSt.Render("[~] " + p + " (reconnecting)")
	}
	label := "[ ] " + p
	if other := otherHolder(hosts, hs.Name, port); other != "" {
		label += " " + warnSt.Render("(on "+other+")")
	}
	return label
}

// toggleAction decides what space does on a row. A partly on profile turns
// fully on; a fully on one turns off. A wanted port counts as on, so a
// toggle can stop a reconnect. ok is false for rows without ports.
func toggleAction(r row, hs HostStatus) (turnOn bool, ports []int, ok bool) {
	if r.kind != rowProfile && r.kind != rowPort {
		return false, nil, false
	}
	for _, p := range r.ports {
		if portState(hs, p) == "" {
			return true, r.ports, true
		}
	}
	return false, r.ports, true
}

// ─── bubbletea ──────────────────────────────────────────────────────────────

type statusMsg []HostStatus
type tickMsg struct{}
type doneMsg struct{ err error }

type model struct {
	a      *app
	cfg    *Config
	hosts  []HostStatus
	rows   []row  // the whole tree; visible() picks what is shown
	cursor int    // index into visible()
	offset int    // first visible row on screen
	height int    // terminal height, 0 until known
	width  int    // terminal width, 0 until known
	msg    string // last error

	view    viewMode
	tab     int // current host in tab and column view
	colLeft int // first column on screen in column view
}

type viewMode int

const (
	viewTree    viewMode = iota // all hosts in one tree
	viewTabs                    // one host at a time
	viewColumns                 // one column per host
)

var viewNames = map[viewMode]string{viewTree: "tree", viewTabs: "tab", viewColumns: "column"}

// perHost is true when the cursor moves within one host (tabs, columns).
func (m model) perHost() bool {
	return m.view != viewTree && len(m.cfg.Hosts) > 0
}

// hostRows returns a host's rows without the host row (the tab bar or the
// column header shows it).
func (m model) hostRows(host string) []row {
	var out []row
	for _, r := range m.rows {
		if r.host == host && r.kind != rowHost {
			r.text = strings.TrimPrefix(r.text, "  ")
			out = append(out, r)
		}
	}
	return out
}

// visible returns the rows the cursor moves over: the whole tree, or the
// current host's rows.
func (m model) visible() []row {
	if !m.perHost() {
		return m.rows
	}
	return m.hostRows(m.cfg.Hosts[m.tab].Name)
}

// bodyHeight is the number of rows that fit between tab bar and footer.
func (m model) bodyHeight() int {
	if m.height == 0 {
		return 1 << 30
	}
	// footer (help, error) and box borders
	h := m.height - 4
	switch m.view {
	case viewTabs:
		h-- // tab bar
	case viewColumns:
		h -= 2 // column header, blank line
	}
	return max(h, 1)
}

// clamp keeps the cursor on a row and on screen.
func (m model) clamp() model {
	n := len(m.visible())
	m.cursor = min(m.cursor, n-1)
	m.cursor = max(m.cursor, 0)
	h := m.bodyHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	m.offset = max(min(m.offset, n-h), 0)

	// keep the current column on screen
	_, k := m.colLayout()
	if m.tab < m.colLeft {
		m.colLeft = m.tab
	}
	if m.tab >= m.colLeft+k {
		m.colLeft = m.tab - k + 1
	}
	m.colLeft = max(min(m.colLeft, len(m.cfg.Hosts)-k), 0)
	return m
}

// currentHost is the host the d key acts on.
func (m model) currentHost() string {
	if m.perHost() {
		return m.cfg.Hosts[m.tab].Name
	}
	if rows := m.visible(); len(rows) > 0 {
		return rows[m.cursor].host
	}
	return ""
}

func (m model) switchTab(d int) model {
	if n := len(m.cfg.Hosts); n > 0 {
		m.tab = (m.tab + d + n) % n
	}
	// side by side, stay on the same line; a new tab starts at the top
	if m.view != viewColumns {
		m.cursor, m.offset = 0, 0
	}
	return m
}

// runTUI shows the tree until the user quits.
func (a *app) runTUI(cfg *Config) error {
	// The TUI owns the terminal; helpers must not print.
	quiet := *a
	quiet.out = io.Discard
	quiet.wait = 0

	// wanted ports survive a reboot, the daemon does not
	if AnyWanted(quiet.paths, cfg) {
		if err := quiet.startDaemon(quiet.paths); err != nil {
			return err
		}
	}

	applyTheme(cfg.Theme)
	m := model{a: &quiet, cfg: cfg, view: viewColumns}
	m.rows = buildRows(cfg, nil)
	// start on the first connected host
	for i, h := range cfg.Hosts {
		if quiet.alive(h.Name) {
			m.tab = i
			break
		}
	}
	// alt screen: a tree taller than the terminal would leave stale lines
	_, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.refresh(), tick())
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

// refresh reads the state off the UI loop; probing runs ssh.
func (m model) refresh() tea.Cmd {
	a, cfg := m.a, m.cfg
	return func() tea.Msg { return statusMsg(a.snapshot(cfg)) }
}

func do(fn func() error) tea.Cmd {
	return func() tea.Msg { return doneMsg{fn()} }
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tickMsg:
		return m, tea.Batch(m.refresh(), tick())
	case statusMsg:
		m.hosts = msg
		m.rows = buildRows(m.cfg, m.hosts)
		return m.clamp(), nil
	case tea.WindowSizeMsg:
		m.height, m.width = msg.Height, msg.Width
		return m.clamp(), nil
	case doneMsg:
		if msg.err != nil {
			m.msg = msg.err.Error()
		}
		return m, m.refresh()
	case tea.KeyMsg:
		// fast typing can bring several runes in one message
		if msg.Type == tea.KeyRunes && len(msg.Runes) > 1 {
			var cmds []tea.Cmd
			var next tea.Model = m
			for _, r := range msg.Runes {
				var cmd tea.Cmd
				next, cmd = next.(model).key(string(r))
				cmds = append(cmds, cmd)
			}
			return next, tea.Batch(cmds...)
		}
		return m.key(msg.String())
	}
	return m, nil
}

func (m model) key(k string) (tea.Model, tea.Cmd) {
	m, cmd := m.handleKey(k)
	return m.clamp(), cmd
}

func (m model) handleKey(k string) (model, tea.Cmd) {
	rows := m.visible()
	switch k {
	case "q", "esc", "ctrl+c":
		return m, tea.Quit
	case "up", "k":
		if m.cursor > 0 {
			m.cursor--
		}
	case "down", "j":
		if m.cursor < len(rows)-1 {
			m.cursor++
		}
	case "tab", "right", "l":
		m = m.switchTab(1)
	case "shift+tab", "left", "h":
		m = m.switchTab(-1)
	case "v":
		// tabs → columns → tree; keep the cursor's host
		host := m.currentHost()
		m.view = m.nextView()
		m.cursor, m.offset = 0, 0
		for i, h := range m.cfg.Hosts {
			if h.Name == host {
				m.tab = i
			}
		}
		if m.view == viewTree {
			for i, r := range m.rows {
				if r.host == host && r.kind == rowHost {
					m.cursor = i
				}
			}
		}
	case " ", "enter":
		if len(rows) == 0 {
			return m, nil
		}
		m.msg = ""
		return m, m.toggle(rows[m.cursor])
	case "d":
		host := m.currentHost()
		if host == "" {
			return m, nil
		}
		m.msg = ""
		a := m.a
		return m, do(func() error { return a.disconnect(host) })
	}
	return m, nil
}

func (m model) toggle(r row) tea.Cmd {
	hs := findHost(m.hosts, r.host)
	on, ports, ok := toggleAction(r, hs)
	if !ok {
		return nil
	}
	a, cfg, host := m.a, m.cfg, r.host
	if !on {
		return do(func() error { return a.closePorts(host, ports) })
	}
	// want first: if the connect fails, the daemon keeps trying
	if err := TakeOver(a.paths, cfg, host, ports...); err != nil {
		return do(func() error { return err })
	}
	if a.alive(host) {
		return do(a.kickDaemon)
	}
	// Connecting may prompt (passphrase, host key), so give ssh the terminal.
	return tea.Exec(&connectExec{a: a, host: host}, func(err error) tea.Msg {
		if kerr := a.kickDaemon(); err == nil {
			err = kerr
		}
		return doneMsg{err}
	})
}

// connectExec runs EnsureMaster while bubbletea has released the terminal.
type connectExec struct {
	a    *app
	host string
	out  io.Writer
}

func (c *connectExec) Run() error {
	if c.out != nil {
		fmt.Fprintf(c.out, "connecting to %s...\n", c.host)
	}
	return EnsureMaster(c.a.ssh, c.a.paths, c.host, false)
}

func (c *connectExec) SetStdin(io.Reader)    {}
func (c *connectExec) SetStdout(w io.Writer) { c.out = w }
func (c *connectExec) SetStderr(io.Writer)   {}

func (m model) nextView() viewMode {
	switch m.view {
	case viewTabs:
		return viewColumns
	case viewColumns:
		return viewTree
	}
	return viewTabs
}

// ─── look ───────────────────────────────────────────────────────────────────

// defaultTheme holds the colors; the config can override each (theme.KEY).
var defaultTheme = map[string]string{
	"focus":      "208",     // current tab, column border, cursor
	"focus_text": "#000000", // text on the focus color; palette 0 is gray in many themes
	"ok":         "208",     // connected, forwarded
	"warn":       "214",     // reconnecting, partly on, "(on HOST)"
	"dim":        "241",     // borders, help, off
	"error":      "203",
}

// Styles, set by applyTheme.
var (
	okSt, warnSt, dimSt, boldSt, errSt, focusSt lipgloss.Style
	boxStyle, activeBox, tabStyle, activeTab    lipgloss.Style
	keyStyle, descStyle                         lipgloss.Style
)

func init() { applyTheme(nil) }

// applyTheme builds the styles from the default theme and the overrides.
func applyTheme(over map[string]string) {
	c := func(k string) lipgloss.Color {
		if v, ok := over[k]; ok {
			return lipgloss.Color(v)
		}
		return lipgloss.Color(defaultTheme[k])
	}
	fg := func(k string) lipgloss.Style { return lipgloss.NewStyle().Foreground(c(k)) }

	okSt, warnSt, dimSt, errSt, focusSt = fg("ok"), fg("warn"), fg("dim"), fg("error"), fg("focus")
	boldSt = lipgloss.NewStyle().Bold(true)
	boxStyle = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(c("dim")).Padding(0, 1)
	activeBox = boxStyle.BorderForeground(c("focus"))
	tabStyle = lipgloss.NewStyle().Padding(0, 1)
	activeTab = tabStyle.Bold(true).Foreground(c("focus_text")).Background(c("focus"))
	keyStyle = lipgloss.NewStyle().Bold(true)
	descStyle = dimSt
}

// cursorMark marks the row under the cursor.
func cursorMark() string { return focusSt.Render("›") + " " }

func (m model) View() string {
	var body string
	switch m.view {
	case viewTabs:
		body = m.tabBar() + "\n" + m.box(m.rowLines(m.visible()), m.fullWidth(), true)
	case viewColumns:
		body = m.columns()
	default:
		body = m.box(m.rowLines(m.rows), m.fullWidth(), true)
	}
	return body + "\n" + m.footer()
}

// fullWidth is the box width that fills the terminal, or 0 to fit content.
func (m model) fullWidth() int {
	if m.width == 0 {
		return 0
	}
	return m.width
}

// box draws lines in a rounded box. width is the outer width; 0 fits.
func (m model) box(lines []string, width int, active bool) string {
	st := boxStyle
	if active {
		st = activeBox
	}
	if width > 0 {
		inner := width - 4 // borders and padding
		for i, l := range lines {
			lines[i] = ansi.Truncate(l, inner, "…")
		}
		st = st.Width(width - 2)
	}
	return st.Render(strings.Join(lines, "\n"))
}

// rowLines renders the rows on screen with the cursor mark.
func (m model) rowLines(rows []row) []string {
	end := min(m.offset+m.bodyHeight(), len(rows))
	var lines []string
	for i := m.offset; i < end; i++ {
		cur := "  "
		if i == m.cursor {
			cur = cursorMark()
		}
		lines = append(lines, cur+rows[i].text)
	}
	return lines
}

func (m model) footer() string {
	keys := [][2]string{{"space", "toggle"}}
	if m.perHost() {
		keys = append(keys, [2]string{"←→", "host"})
	}
	keys = append(keys, [2]string{"v", viewNames[m.nextView()] + " view"}, [2]string{"d", "disconnect"}, [2]string{"q", "quit"})
	var parts []string
	for _, k := range keys {
		parts = append(parts, keyStyle.Render(k[0])+" "+descStyle.Render(k[1]))
	}
	help := strings.Join(parts, descStyle.Render(" · "))

	// columns off screen
	if m.view == viewColumns {
		_, fit := m.colLayout()
		hidden := []string{}
		if m.colLeft > 0 {
			hidden = append(hidden, fmt.Sprintf("‹ %d", m.colLeft))
		}
		if right := len(m.cfg.Hosts) - m.colLeft - fit; right > 0 {
			hidden = append(hidden, fmt.Sprintf("%d ›", right))
		}
		if len(hidden) > 0 {
			help = descStyle.Render(strings.Join(hidden, " ")) + "  " + help
		}
	}
	if m.width > 0 {
		help = ansi.Truncate(help, m.width, "…")
	}
	errLine := ""
	if m.msg != "" {
		errLine = errSt.Render("✗ " + m.msg)
	}
	return help + "\n" + errLine
}

// colCell is the text of a row in column view.
func colCell(r row) string {
	// columns are narrow: indent ports less
	if r.kind == rowPort {
		return strings.TrimPrefix(r.text, "  ")
	}
	return r.text
}

// colLayout returns the outer column width and how many columns fit.
// Columns are as wide as their longest text. If all fit, they share the
// width.
func (m model) colLayout() (width, fit int) {
	n := len(m.cfg.Hosts)
	if n == 0 {
		return 0, 1
	}
	need := 12
	for i, h := range m.cfg.Hosts {
		need = max(need, lipgloss.Width(m.hostTab(i)))
		for _, r := range m.hostRows(h.Name) {
			need = max(need, 2+ansi.StringWidth(colCell(r)))
		}
	}
	need += 4 // borders and padding
	if m.width == 0 {
		return need, n
	}
	if need*n <= m.width {
		return m.width / n, n
	}
	// the columns on screen share the width
	fit = max(m.width/need, 1)
	return max(m.width/fit, need), fit
}

// columns draws one box per host, side by side, all scrolled together.
// With many hosts it shows only the boxes that fit, around the cursor.
func (m model) columns() string {
	colW, fit := m.colLayout()
	first, last := m.colLeft, min(m.colLeft+fit, len(m.cfg.Hosts))

	longest := 0
	for i := first; i < last; i++ {
		longest = max(longest, len(m.hostRows(m.cfg.Hosts[i].Name)))
	}
	end := min(m.offset+m.bodyHeight(), longest)

	var boxes []string
	for i := first; i < last; i++ {
		rows := m.hostRows(m.cfg.Hosts[i].Name)
		lines := []string{m.hostTab(i), ""}
		for line := m.offset; line < end; line++ {
			text := ""
			if line < len(rows) {
				cur := "  "
				if i == m.tab && line == m.cursor {
					cur = cursorMark()
				}
				text = cur + colCell(rows[line])
			}
			lines = append(lines, text)
		}
		boxes = append(boxes, m.box(lines, colW, i == m.tab))
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, boxes...)
}

// tabBar shows every host with its state; the current one is highlighted.
func (m model) tabBar() string {
	var parts []string
	for i := range m.cfg.Hosts {
		parts = append(parts, m.hostTab(i))
	}
	return strings.Join(parts, " ")
}

// hostTab is a host's label for the tab bar or a column header.
func (m model) hostTab(i int) string {
	hs := findHost(m.hosts, m.cfg.Hosts[i].Name)
	dot, dotSt, note := "○", dimSt, ""
	switch {
	case hs.Connected:
		dot, dotSt = "●", okSt
	case len(hs.Ports) > 0:
		dot, dotSt, note = "◌", warnSt, " reconnecting"
	}
	if i == m.tab {
		// one style for the whole tab, so the background is not cut
		return activeTab.Render(dot + " " + hs.Name + note)
	}
	return tabStyle.Render(dotSt.Render(dot) + " " + hs.Name + warnSt.Render(note))
}
