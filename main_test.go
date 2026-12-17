package main

import (
	"bytes"
	"io"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

var ansiRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

type testApp struct {
	*app
	f       *fakeSSH
	out     *bytes.Buffer
	started int
}

// newTestApp has no real daemon. startDaemon runs one daemon step with the
// fake ssh and writes status.json, like a daemon that just started.
func newTestApp(t *testing.T) *testApp {
	t.Helper()
	p := testPaths(t)
	if err := os.WriteFile(p.ConfigFile, []byte(testConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	ta := &testApp{f: newFakeSSH(), out: &bytes.Buffer{}}
	ta.app = &app{
		paths:     p,
		ssh:       ta.f,
		out:       ta.out,
		hostAddr:  func(host string) string { return host + ".lan" },
		portInUse: ta.f.up,
		wait:      time.Second,
	}
	ta.startDaemon = func(p Paths) error {
		ta.started++
		cfg, err := LoadConfig(p.ConfigFile)
		if err != nil {
			return err
		}
		d := NewDaemon(cfg, p, ta.f, io.Discard)
		d.portInUse = ta.f.up
		return WriteStatus(p.Status, d.Step())
	}
	return ta
}

func (ta *testApp) text() string { return stripANSI(ta.out.String()) }

func TestInit(t *testing.T) {
	ta := newTestApp(t)
	os.Remove(ta.paths.ConfigFile)

	if err := ta.run([]string{"init"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(ta.paths.ConfigFile)
	if string(data) != defaultConfig {
		t.Errorf("config = %q", data)
	}
	if _, err := ParseConfig(strings.NewReader(defaultConfig), "default"); err != nil {
		t.Errorf("default config does not parse: %v", err)
	}
	if !strings.Contains(ta.text(), "✓ created config: "+ta.paths.ConfigFile) {
		t.Errorf("out:\n%s", ta.text())
	}

	if err := ta.run([]string{"init"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ta.text(), "⚠ config already exists: "+ta.paths.ConfigFile) {
		t.Errorf("out:\n%s", ta.text())
	}
}

func TestRunErrors(t *testing.T) {
	tests := []struct {
		args    []string
		wantErr string
	}{
		{[]string{"nope"}, "unknown command: nope\n  run: pota help"},
		{[]string{"up"}, "usage: pota up HOST [PROFILE]"},
		{[]string{"down"}, "usage: pota down HOST [PROFILE]"},
		{[]string{"up", "x"}, "unknown host: x"},
		{[]string{"down", "x"}, "unknown host: x"},
		{[]string{"up", "server1", "db"}, "host server1 has no profile: db"},
		{[]string{"down", "server2", "web"}, "host server2 has no profile: web"},
	}
	for _, tt := range tests {
		ta := newTestApp(t)
		err := ta.run(tt.args)
		if err == nil || err.Error() != tt.wantErr {
			t.Errorf("%v: err = %v, want %q", tt.args, err, tt.wantErr)
		}
	}
}

func TestMissingConfig(t *testing.T) {
	ta := newTestApp(t)
	os.Remove(ta.paths.ConfigFile)
	err := ta.run([]string{"status"})
	want := "config not found: " + ta.paths.ConfigFile + "\n  run: pota init"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v", err)
	}
}

func TestUsage(t *testing.T) {
	ta := newTestApp(t)
	if err := ta.run([]string{"--help"}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"pota up HOST [PROFILE]", "pota daemon [stop]", ta.paths.ConfigFile, ta.paths.DaemonLog} {
		if !strings.Contains(ta.text(), s) {
			t.Errorf("usage lacks %q", s)
		}
	}
}

func TestUp(t *testing.T) {
	ta := newTestApp(t)

	if err := ta.run([]string{"up", "server1", "web"}); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(ta.f.batches, []bool{false}) {
		t.Errorf("CLI must connect with prompts: %v", ta.f.batches)
	}
	if got, _ := ReadWant(ta.paths, "server1"); !reflect.DeepEqual(got, []int{3000, 4000, 4001}) {
		t.Errorf("want = %v", got)
	}
	if ta.started != 1 {
		t.Errorf("daemon started %d times", ta.started)
	}
	if got := ta.f.ports("server1"); !reflect.DeepEqual(got, []int{3000, 4000, 4001}) {
		t.Errorf("forwards = %v", got)
	}
	out := ta.text()
	for _, s := range []string{
		"▸ connecting to server1...",
		"✓ connected: server1",
		"✓ :3000 forwarded (server1)",
		"✓ :4001 forwarded (server1)",
		"▸ reopens dropped ports in background; log: " + ta.paths.DaemonLog,
	} {
		if !strings.Contains(out, s) {
			t.Errorf("out lacks %q:\n%s", s, out)
		}
	}
}

func TestUpLiveMasterDoesNotConnect(t *testing.T) {
	ta := newTestApp(t)
	ta.f.alive["server1"] = true
	if err := ta.run([]string{"up", "server1", "web"}); err != nil {
		t.Fatal(err)
	}
	if ta.f.connects != 0 || strings.Contains(ta.text(), "connecting") {
		t.Errorf("connected a live master:\n%s", ta.text())
	}
}

func TestUpTakesOver(t *testing.T) {
	ta := newTestApp(t)
	mustWant(t, ta.paths, "server2", 3000, 5432)

	if err := ta.run([]string{"up", "server1", "web"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadWant(ta.paths, "server2"); !reflect.DeepEqual(got, []int{5432}) {
		t.Errorf("server2 want = %v", got)
	}
}

func TestUpConnectFails(t *testing.T) {
	ta := newTestApp(t)
	ta.f.noConnect["server1"] = true

	err := ta.run([]string{"up", "server1", "web"})
	if err == nil || err.Error() != "cannot connect to server1: Connection timed out" {
		t.Errorf("err = %v", err)
	}
	// still wanted, so the daemon keeps trying
	if got, _ := ReadWant(ta.paths, "server1"); len(got) != 3 {
		t.Errorf("want = %v", got)
	}
	if ta.started != 1 {
		t.Errorf("daemon started %d times", ta.started)
	}
	// the connect error is enough; no misleading "port in use" line
	if out := ta.text(); strings.Contains(out, "cannot forward") || !strings.Contains(out, "reopens dropped ports") {
		t.Errorf("out:\n%s", out)
	}
}

func TestUpNoProfile(t *testing.T) {
	ta := newTestApp(t)
	if err := ta.run([]string{"up", "server1"}); err != nil {
		t.Fatal(err)
	}
	if !ta.f.alive["server1"] {
		t.Error("not connected")
	}
	if ta.started != 0 {
		t.Error("started a daemon with nothing wanted")
	}
	if strings.Contains(ta.text(), "reopens") {
		t.Errorf("out:\n%s", ta.text())
	}
}

func TestDownProfileNoDaemon(t *testing.T) {
	ta := newTestApp(t)
	ta.f.alive["server1"] = true
	ta.f.fwd["server1"] = map[int]bool{3000: true, 4000: true, 4001: true, 9999: true}
	mustWant(t, ta.paths, "server1", 3000, 4000, 4001, 9999)

	if err := ta.run([]string{"down", "server1", "web"}); err != nil {
		t.Fatal(err)
	}
	if got := ta.f.ports("server1"); !reflect.DeepEqual(got, []int{9999}) {
		t.Errorf("forwards = %v", got)
	}
	if got, _ := ReadWant(ta.paths, "server1"); !reflect.DeepEqual(got, []int{9999}) {
		t.Errorf("want = %v", got)
	}
	if !ta.f.alive["server1"] {
		t.Error("master closed")
	}
	if !strings.Contains(ta.text(), "✓ :3000 closed") {
		t.Errorf("out:\n%s", ta.text())
	}
}

func TestDownHost(t *testing.T) {
	ta := newTestApp(t)
	ta.f.alive["server1"] = true
	ta.f.fwd["server1"] = map[int]bool{3000: true}
	mustWant(t, ta.paths, "server1", 3000)
	mustWant(t, ta.paths, "server2", 5432)

	if err := ta.run([]string{"down", "server1"}); err != nil {
		t.Fatal(err)
	}
	if ta.f.alive["server1"] {
		t.Error("master still up")
	}
	if got, _ := ReadWant(ta.paths, "server1"); got != nil {
		t.Errorf("want = %v", got)
	}
	if got, _ := ReadWant(ta.paths, "server2"); !reflect.DeepEqual(got, []int{5432}) {
		t.Errorf("server2 want touched: %v", got)
	}
	if !strings.Contains(ta.text(), "✓ disconnected: server1") {
		t.Errorf("out:\n%s", ta.text())
	}
}

func TestDownHostNotConnected(t *testing.T) {
	ta := newTestApp(t)
	if err := ta.run([]string{"down", "server1"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ta.text(), "disconnected") {
		t.Errorf("out:\n%s", ta.text())
	}
}

func TestStatusWithoutDaemon(t *testing.T) {
	ta := newTestApp(t)
	ta.f.alive["server1"] = true
	ta.f.fwd["server1"] = map[int]bool{3000: true}
	mustWant(t, ta.paths, "server1", 3000, 4000)
	mustWant(t, ta.paths, "server2", 5432)

	if err := ta.run([]string{"status"}); err != nil {
		t.Fatal(err)
	}
	want := "● server1 (server1.lan) 3000 reconnecting 4000\n" +
		"◌ server2 (server2.lan) disconnected reconnecting 5432\n"
	if got := ta.text(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestFormatHost(t *testing.T) {
	tests := []struct {
		hs   HostStatus
		addr string
		want string
	}{
		{HostStatus{Name: "server1", Connected: true}, "1.2.3.4", "● server1 (1.2.3.4) no tunnels"},
		{HostStatus{Name: "server1", Connected: true, Ports: []PortStatus{{3000, PortUp}, {4000, PortUp}}}, "1.2.3.4", "● server1 (1.2.3.4) 3000 4000"},
		{HostStatus{Name: "server1", Ports: []PortStatus{{3000, PortReconnecting}}}, "", "◌ server1 disconnected reconnecting 3000"},
		{HostStatus{Name: "server1"}, "1.2.3.4", "○ server1 (1.2.3.4) disconnected"},
		{HostStatus{Name: "server1"}, "", "○ server1 disconnected"},
	}
	for _, tt := range tests {
		if got := stripANSI(formatHost(tt.hs, tt.addr)); got != tt.want {
			t.Errorf("got %q, want %q", got, tt.want)
		}
	}
}
