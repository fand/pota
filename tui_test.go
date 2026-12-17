package main

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// rowTexts returns the rows without colors.
func rowTexts(rows []row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = stripANSI(r.text)
	}
	return out
}

func TestBuildRows(t *testing.T) {
	cfg := testConfigParsed(t) // server1: web = 3000, 4000-4001; server2: db = 3000, 5432
	hosts := []HostStatus{
		{Name: "server1", Connected: true, Ports: []PortStatus{{3000, PortUp}, {4000, PortReconnecting}}},
		{Name: "server2", Connected: false, Ports: []PortStatus{{5432, PortReconnecting}}},
	}
	got := rowTexts(buildRows(cfg, hosts))
	want := []string{
		"● server1",
		"  [-] web",
		"      [x] 3000",
		"      [~] 4000 (reconnecting)",
		"      [ ] 4001",
		"◌ server2  reconnecting",
		"  [-] db",
		"      [ ] 3000 (on server1)",
		"      [~] 5432 (reconnecting)",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestBuildRowsKinds(t *testing.T) {
	cfg := testConfigParsed(t)
	rows := buildRows(cfg, nil)
	if len(rows) != 9 {
		t.Fatalf("got %d rows", len(rows))
	}
	r := rows[1]
	if r.kind != rowProfile || r.host != "server1" || r.profile != "web" || !reflect.DeepEqual(r.ports, []int{3000, 4000, 4001}) {
		t.Errorf("profile row = %+v", r)
	}
	r = rows[7]
	if r.kind != rowPort || r.host != "server2" || !reflect.DeepEqual(r.ports, []int{3000}) {
		t.Errorf("port row = %+v", r)
	}
	if rows[5].kind != rowHost || rows[5].host != "server2" {
		t.Errorf("host row = %+v", rows[5])
	}
	// no status yet: everything off
	for _, s := range rowTexts(rows) {
		if strings.Contains(s, "[x]") || strings.Contains(s, "●") {
			t.Errorf("row %q shows on with no status", s)
		}
	}
}

func TestBuildRowsAllOnAndNoProfiles(t *testing.T) {
	cfg, err := ParseConfig(strings.NewReader("[a]\nweb = 80, 81\n[b]\n"), "cfg")
	if err != nil {
		t.Fatal(err)
	}
	hosts := []HostStatus{{Name: "a", Connected: true, Ports: []PortStatus{{80, PortUp}, {81, PortReconnecting}}}}
	got := rowTexts(buildRows(cfg, hosts))
	want := []string{
		"● a",
		"  [x] web",
		"      [x] 80",
		"      [~] 81 (reconnecting)",
		"○ b",
		"  no profiles",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rows:\n%s", strings.Join(got, "\n"))
	}
}

func TestToggleAction(t *testing.T) {
	hs := HostStatus{Name: "server1", Ports: []PortStatus{{3000, PortUp}, {4000, PortReconnecting}}}
	tests := []struct {
		name   string
		r      row
		on     bool
		ports  []int
		wantOK bool
	}{
		{"host row does nothing", row{kind: rowHost, host: "server1"}, false, nil, false},
		{"info row does nothing", row{kind: rowInfo, host: "server1"}, false, nil, false},
		{"up port turns off", row{kind: rowPort, ports: []int{3000}}, false, []int{3000}, true},
		{"reconnecting port turns off", row{kind: rowPort, ports: []int{4000}}, false, []int{4000}, true},
		{"off port turns on", row{kind: rowPort, ports: []int{4001}}, true, []int{4001}, true},
		{"partly on profile turns on", row{kind: rowProfile, ports: []int{3000, 4000, 4001}}, true, []int{3000, 4000, 4001}, true},
		{"fully on profile turns off", row{kind: rowProfile, ports: []int{3000, 4000}}, false, []int{3000, 4000}, true},
		{"off profile turns on", row{kind: rowProfile, ports: []int{5000}}, true, []int{5000}, true},
	}
	for _, tt := range tests {
		on, ports, ok := toggleAction(tt.r, hs)
		if on != tt.on || !reflect.DeepEqual(ports, tt.ports) || ok != tt.wantOK {
			t.Errorf("%s: got %v %v %v", tt.name, on, ports, ok)
		}
	}
}

func TestModelNavigation(t *testing.T) {
	cfg := testConfigParsed(t)
	var m tea.Model = model{cfg: cfg, rows: buildRows(cfg, nil)}

	press := func(k string) {
		var key tea.KeyMsg
		switch k {
		case "up":
			key = tea.KeyMsg{Type: tea.KeyUp}
		case "down":
			key = tea.KeyMsg{Type: tea.KeyDown}
		default:
			key = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		m, _ = m.Update(key)
	}
	cursor := func() int { return m.(model).cursor }

	press("up")
	if cursor() != 0 {
		t.Errorf("cursor = %d after up at top", cursor())
	}
	press("j")
	press("down")
	if cursor() != 2 {
		t.Errorf("cursor = %d, want 2", cursor())
	}
	press("k")
	if cursor() != 1 {
		t.Errorf("cursor = %d, want 1", cursor())
	}
	for i := 0; i < 20; i++ {
		press("j")
	}
	if cursor() != 8 {
		t.Errorf("cursor = %d, want last row 8", cursor())
	}

	// a status update keeps the cursor in range
	m, _ = m.Update(statusMsg{{Name: "server1", Connected: true}})
	if cursor() != 8 || !strings.Contains(stripANSI(m.(model).rows[0].text), "●") {
		t.Errorf("after status: cursor %d, row0 %q", cursor(), m.(model).rows[0].text)
	}

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if cmd == nil {
		t.Fatal("q gave no command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("q does not quit")
	}
}

func TestModelShowsError(t *testing.T) {
	cfg := testConfigParsed(t)
	ta := newTestApp(t)
	var m tea.Model = model{a: ta.app, cfg: cfg, rows: buildRows(cfg, nil)}
	m, _ = m.Update(doneMsg{fmt.Errorf("cannot connect to server1: boom")})
	if !strings.Contains(stripANSI(m.View()), "cannot connect to server1: boom") {
		t.Errorf("view:\n%s", m.View())
	}
}

func TestSnapshotOverlaysWants(t *testing.T) {
	ta := newTestApp(t)
	cfg := testConfigParsed(t)
	// pretend this test process is the daemon
	if err := os.WriteFile(ta.paths.DaemonPID, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	st := Status{Hosts: []HostStatus{
		{Name: "server1", Connected: true, Ports: []PortStatus{{3000, PortUp}, {4000, PortUp}}},
		{Name: "server2", Connected: false, Ports: []PortStatus{}},
	}}
	if err := WriteStatus(ta.paths.Status, st); err != nil {
		t.Fatal(err)
	}
	ta.f.alive["server1"] = true
	// the user turned 4000 off and 4001 on; the daemon has not caught up
	mustWant(t, ta.paths, "server1", 3000, 4001)

	got := ta.snapshot(cfg)
	want := []HostStatus{
		{Name: "server1", Connected: true, Ports: []PortStatus{{3000, PortUp}, {4001, PortReconnecting}}},
		{Name: "server2", Connected: false, Ports: []PortStatus{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if ta.f.connects != 0 {
		t.Error("connected while the daemon status is fresh")
	}

	// a master connected after the daemon wrote status
	ta.f.alive["server2"] = true
	if got = ta.snapshot(cfg); !got[1].Connected {
		t.Errorf("live master shown as %+v", got[1])
	}
	ta.f.alive["server2"] = false

	// the master died after the daemon wrote status
	ta.f.alive["server1"] = false
	got = ta.snapshot(cfg)
	if got[0].Connected || got[0].Ports[0].State != PortReconnecting {
		t.Errorf("dead master shown as %+v", got[0])
	}
}

func TestModelKeyBurst(t *testing.T) {
	cfg := &Config{Hosts: []Host{{Name: "server1", Profiles: []Profile{{Name: "web", Ports: []int{3000, 3001}}}}}}
	var m tea.Model = model{cfg: cfg, rows: buildRows(cfg, nil)}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("jj")})
	if got := m.(model).cursor; got != 2 {
		t.Errorf("cursor = %d, want 2", got)
	}
}

func tabTestModel() model {
	cfg := &Config{Hosts: []Host{
		{Name: "server1", Profiles: []Profile{{Name: "web", Ports: []int{3000, 3001}}}},
		{Name: "server2", Profiles: []Profile{{Name: "db", Ports: []int{5432}}}},
	}}
	return model{cfg: cfg, rows: buildRows(cfg, nil), view: viewTabs}
}

func press(m model, keys ...string) model {
	for _, k := range keys {
		next, _ := m.key(k)
		m = next.(model)
	}
	return m
}

func TestTabMode(t *testing.T) {
	m := tabTestModel()
	// server1: profile row + 2 ports, no host row
	if rows := m.visible(); len(rows) != 3 || rows[0].profile != "web" || rows[0].kind != rowProfile {
		t.Fatalf("visible = %+v", rows)
	}
	m = press(m, "j", "j", "j") // stops at the last row
	if m.cursor != 2 {
		t.Errorf("cursor = %d", m.cursor)
	}
	m = press(m, "tab")
	if m.tab != 1 || m.cursor != 0 || m.currentHost() != "server2" {
		t.Errorf("after tab: tab=%d cursor=%d host=%s", m.tab, m.cursor, m.currentHost())
	}
	if rows := m.visible(); len(rows) != 2 || rows[0].host != "server2" {
		t.Errorf("visible = %+v", rows)
	}
	m = press(m, "right") // wraps
	if m.tab != 0 {
		t.Errorf("tab = %d", m.tab)
	}
	m = press(m, "shift+tab")
	if m.tab != 1 {
		t.Errorf("tab = %d", m.tab)
	}
	if !strings.Contains(m.View(), "server2") {
		t.Errorf("tab bar missing:\n%s", m.View())
	}
}

func TestModeSwitchKeepsHost(t *testing.T) {
	m := press(tabTestModel(), "tab", "v") // column view, still on server2
	if m.view != viewColumns || m.currentHost() != "server2" {
		t.Fatalf("view=%v host=%s", m.view, m.currentHost())
	}
	m = press(m, "v") // tree view, on server2's host row
	if m.view != viewTree {
		t.Fatal("not in tree view")
	}
	if r := m.visible()[m.cursor]; r.kind != rowHost || r.host != "server2" {
		t.Errorf("cursor on %+v", r)
	}
	m = press(m, "k", "v") // back to tabs from a server1 row
	if m.view != viewTabs || m.tab != 0 {
		t.Errorf("view=%v tab=%d", m.view, m.tab)
	}
}

func TestScroll(t *testing.T) {
	m := tabTestModel()
	m.view = viewTree
	next, _ := m.Update(tea.WindowSizeMsg{Height: 6}) // 2 body rows in tree mode
	m = next.(model)
	if m.bodyHeight() != 2 {
		t.Fatalf("bodyHeight = %d", m.bodyHeight())
	}
	m = press(m, "j", "j", "j")
	if m.cursor != 3 || m.offset != 2 {
		t.Errorf("cursor=%d offset=%d", m.cursor, m.offset)
	}
	if strings.Contains(m.View(), "web") {
		t.Errorf("scrolled-off row shown:\n%s", m.View())
	}
	m = press(m, "k", "k", "k")
	if m.offset != 0 {
		t.Errorf("offset = %d", m.offset)
	}
}

func TestTabBarAndBox(t *testing.T) {
	m := tabTestModel()
	m.hosts = []HostStatus{{Name: "server1", Connected: true}, {Name: "server2", Ports: []PortStatus{{5432, PortReconnecting}}}}
	bar := m.tabBar()
	if !strings.Contains(bar, "● server1") || !strings.Contains(bar, "◌ server2 reconnecting") {
		t.Errorf("tab bar = %q", bar)
	}
	if v := m.View(); !strings.Contains(v, "╭") || !strings.Contains(v, "╰") {
		t.Errorf("no box:\n%s", v)
	}
}

func TestColumnView(t *testing.T) {
	m := tabTestModel()
	m.view = viewColumns
	next, _ := m.Update(tea.WindowSizeMsg{Width: 40, Height: 20})
	m = next.(model)
	m = press(m, "j", "j", "l") // server1's last port, then right: server2 has 2 rows
	if m.tab != 1 || m.cursor != 1 {
		t.Errorf("tab=%d cursor=%d", m.tab, m.cursor)
	}
	lines := strings.Split(m.View(), "\n")
	// top border, header, blank, 3 rows (server1 is longest), bottom border
	if !strings.Contains(lines[1], "server1") || !strings.Contains(lines[1], "server2") {
		t.Errorf("header = %q", lines[1])
	}
	if !strings.Contains(lines[3], "web") || !strings.Contains(lines[3], "db") {
		t.Errorf("first row = %q", lines[3])
	}
	if !strings.Contains(lines[5], "3001") || strings.Contains(lines[5], "›") {
		t.Errorf("third row = %q", lines[5])
	}
	for i, l := range lines[:7] { // boxes; the help line may wrap
		if w := ansi.StringWidth(l); w > 40 {
			t.Errorf("line %d is %d wide: %q", i, w, l)
		}
	}
}

func TestColumnScroll(t *testing.T) {
	var hosts []Host
	for _, name := range []string{"h0", "h1", "h2", "h3", "h4"} {
		hosts = append(hosts, Host{Name: name, Profiles: []Profile{{Name: "p", Ports: []int{3000}}}})
	}
	cfg := &Config{Hosts: hosts}
	m := model{cfg: cfg, rows: buildRows(cfg, nil), view: viewColumns}
	next, _ := m.Update(tea.WindowSizeMsg{Width: 40, Height: 20})
	m = next.(model)

	w, fit := m.colLayout()
	if fit >= 5 || fit < 1 || w*fit > 40 {
		t.Fatalf("width=%d fit=%d", w, fit)
	}
	if v := m.View(); !strings.Contains(v, "h0") || strings.Contains(v, "h4") || !strings.Contains(v, fmt.Sprintf("%d ›", 5-fit)) {
		t.Errorf("start:\n%s", v)
	}
	m = press(m, "l", "l", "l", "l") // to h4: it scrolls into view
	if m.tab != 4 || m.colLeft != 5-fit {
		t.Errorf("tab=%d colLeft=%d", m.tab, m.colLeft)
	}
	if v := m.View(); !strings.Contains(v, "h4") || strings.Contains(v, "h0") || !strings.Contains(v, fmt.Sprintf("‹ %d", 5-fit)) {
		t.Errorf("end:\n%s", v)
	}
	m = press(m, "l") // wraps to h0
	if m.tab != 0 || m.colLeft != 0 {
		t.Errorf("tab=%d colLeft=%d", m.tab, m.colLeft)
	}
	for i, l := range strings.Split(m.View(), "\n")[:4] {
		if w := ansi.StringWidth(l); w > 40 {
			t.Errorf("line %d is %d wide: %q", i, w, l)
		}
	}
}

func TestApplyTheme(t *testing.T) {
	defer applyTheme(nil)
	applyTheme(map[string]string{"focus": "#123456", "ok": "33"})
	if got := activeTab.GetBackground(); got != lipgloss.Color("#123456") {
		t.Errorf("tab background = %v", got)
	}
	if got := activeBox.GetBorderTopForeground(); got != lipgloss.Color("#123456") {
		t.Errorf("box border = %v", got)
	}
	if got := okSt.GetForeground(); got != lipgloss.Color("33") {
		t.Errorf("ok = %v", got)
	}
	// not overridden: default
	if got := warnSt.GetForeground(); got != lipgloss.Color(defaultTheme["warn"]) {
		t.Errorf("warn = %v", got)
	}
}
