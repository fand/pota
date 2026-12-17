package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeSSH keeps masters and forwards in memory. A local port can be held by
// one master at a time, like real listeners.
type fakeSSH struct {
	alive     map[string]bool
	fwd       map[string]map[int]bool
	noConnect map[string]bool
	connects  int
	batches   []bool // batch flag of each Connect
}

func newFakeSSH() *fakeSSH {
	return &fakeSSH{
		alive:     map[string]bool{},
		fwd:       map[string]map[int]bool{},
		noConnect: map[string]bool{},
	}
}

func (f *fakeSSH) Check(sock, host string) (int, error) {
	if f.alive[host] {
		return 100, nil
	}
	return 0, errors.New("no master")
}

func (f *fakeSSH) Connect(sock, host string, batch bool) error {
	f.connects++
	f.batches = append(f.batches, batch)
	if f.noConnect[host] {
		return errors.New("Connection timed out")
	}
	f.alive[host] = true
	return nil
}

func (f *fakeSSH) Forward(sock, host string, port int) error {
	if !f.alive[host] {
		return errors.New("no master")
	}
	for o, ps := range f.fwd {
		if o != host && ps[port] {
			return errors.New("port in use")
		}
	}
	if f.fwd[host] == nil {
		f.fwd[host] = map[int]bool{}
	}
	f.fwd[host][port] = true
	return nil
}

func (f *fakeSSH) Cancel(sock, host string, port int) error {
	if !f.fwd[host][port] {
		return errors.New("no such forward")
	}
	delete(f.fwd[host], port)
	return nil
}

func (f *fakeSSH) Exit(sock, host string) error {
	f.drop(host)
	return nil
}

// drop kills a master, like a network switch does.
func (f *fakeSSH) drop(host string) {
	delete(f.alive, host)
	delete(f.fwd, host)
}

func (f *fakeSSH) up(port int) bool {
	for h, ps := range f.fwd {
		if f.alive[h] && ps[port] {
			return true
		}
	}
	return false
}

func (f *fakeSSH) ports(host string) []int {
	return uniqSorted(keys(f.fwd[host]))
}

const testConfig = `
[server1]
web = 3000, 4000-4001
[server2]
db = 3000, 5432
`

func testPaths(t *testing.T) Paths {
	t.Helper()
	base := t.TempDir()
	p := NewPaths(filepath.Join(base, "cfg"), filepath.Join(base, "st"))
	if err := p.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	return p
}

func testConfigParsed(t *testing.T) *Config {
	t.Helper()
	c, err := ParseConfig(strings.NewReader(testConfig), "cfg")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newTestDaemon(t *testing.T) (*Daemon, *fakeSSH, *bytes.Buffer) {
	t.Helper()
	f := newFakeSSH()
	var out bytes.Buffer
	d := NewDaemon(testConfigParsed(t), testPaths(t), f, &out)
	d.portInUse = f.up
	d.now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	return d, f, &out
}

func hostStatus(t *testing.T, st Status, name string) HostStatus {
	t.Helper()
	for _, h := range st.Hosts {
		if h.Name == name {
			return h
		}
	}
	t.Fatalf("no host %s in %+v", name, st)
	return HostStatus{}
}

func mustWant(t *testing.T, p Paths, host string, ports ...int) {
	t.Helper()
	if err := WriteWant(p, host, ports); err != nil {
		t.Fatal(err)
	}
}

func TestParseCheckPID(t *testing.T) {
	pid, err := parseCheckPID("Master running (pid=1234)\r\n")
	if err != nil || pid != 1234 {
		t.Errorf("got %d, %v", pid, err)
	}
	if _, err := parseCheckPID("Control socket connect(x): No such file"); err == nil {
		t.Error("want error")
	}
}

func TestWantStore(t *testing.T) {
	p := testPaths(t)

	got, err := ReadWant(p, "server1")
	if err != nil || got != nil {
		t.Fatalf("missing file: %v, %v", got, err)
	}

	mustWant(t, p, "server1", 4000, 3000, 4000)
	data, err := os.ReadFile(p.Want("server1"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "3000\n4000\n" {
		t.Errorf("file = %q", data)
	}

	if err := AddWant(p, "server1", 5000, 3000); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadWant(p, "server1"); !reflect.DeepEqual(got, []int{3000, 4000, 5000}) {
		t.Errorf("after add = %v", got)
	}

	if err := DelWant(p, "server1", 4000, 9999); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadWant(p, "server1"); !reflect.DeepEqual(got, []int{3000, 5000}) {
		t.Errorf("after del = %v", got)
	}

	if err := DelWant(p, "server1", 3000, 5000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.Want("server1")); !os.IsNotExist(err) {
		t.Errorf("empty want should remove the file, stat err = %v", err)
	}
	if err := WriteWant(p, "server1", nil); err != nil {
		t.Errorf("removing a missing file: %v", err)
	}

	// no temp files left behind
	entries, _ := os.ReadDir(p.WantDir)
	if len(entries) != 0 {
		t.Errorf("want dir not empty: %v", entries)
	}
}

func TestReadWantSkipsJunk(t *testing.T) {
	p := testPaths(t)
	if err := os.WriteFile(p.Want("server1"), []byte("4000\nx\n\n3000\n3000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadWant(p, "server1"); !reflect.DeepEqual(got, []int{3000, 4000}) {
		t.Errorf("got %v", got)
	}
}

func TestTakeOver(t *testing.T) {
	p := testPaths(t)
	cfg := testConfigParsed(t)
	mustWant(t, p, "server1", 3000, 4000)

	if err := TakeOver(p, cfg, "server2", 3000, 5432); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadWant(p, "server1"); !reflect.DeepEqual(got, []int{4000}) {
		t.Errorf("server1 = %v", got)
	}
	if got, _ := ReadWant(p, "server2"); !reflect.DeepEqual(got, []int{3000, 5432}) {
		t.Errorf("server2 = %v", got)
	}
}

func TestAnyWanted(t *testing.T) {
	p := testPaths(t)
	cfg := testConfigParsed(t)
	if AnyWanted(p, cfg) {
		t.Error("nothing wanted yet")
	}
	// a host gone from the config does not count
	mustWant(t, p, "old", 3000)
	if AnyWanted(p, cfg) {
		t.Error("want file of unknown host counted")
	}
	mustWant(t, p, "server2", 5432)
	if !AnyWanted(p, cfg) {
		t.Error("server2 wants 5432")
	}
}

func TestStatusRoundTrip(t *testing.T) {
	p := testPaths(t)
	st := Status{Hosts: []HostStatus{
		{Name: "server1", Connected: true, Ports: []PortStatus{{3000, PortUp}, {4000, PortReconnecting}}},
		{Name: "server2", Connected: false, Ports: []PortStatus{}},
	}}
	if err := WriteStatus(p.Status, st); err != nil {
		t.Fatal(err)
	}
	got, err := ReadStatus(p.Status)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, st) {
		t.Errorf("got %+v\nwant %+v", got, st)
	}
	data, _ := os.ReadFile(p.Status)
	for _, s := range []string{`"name": "server1"`, `"connected": true`, `"port": 3000`, `"state": "up"`, `"state": "reconnecting"`} {
		if !strings.Contains(string(data), s) {
			t.Errorf("status.json lacks %s:\n%s", s, data)
		}
	}
}

func TestStepConnectsAndForwards(t *testing.T) {
	d, f, out := newTestDaemon(t)
	mustWant(t, d.paths, "server1", 3000, 4000)

	st := d.Step()

	if !f.alive["server1"] || f.alive["server2"] {
		t.Errorf("alive = %v", f.alive)
	}
	if !reflect.DeepEqual(f.batches, []bool{true}) {
		t.Errorf("daemon must connect in batch mode: %v", f.batches)
	}
	if got := f.ports("server1"); !reflect.DeepEqual(got, []int{3000, 4000}) {
		t.Errorf("server1 forwards = %v", got)
	}
	server1 := hostStatus(t, st, "server1")
	want := HostStatus{Name: "server1", Connected: true, Ports: []PortStatus{{3000, PortUp}, {4000, PortUp}}}
	if !reflect.DeepEqual(server1, want) {
		t.Errorf("server1 status = %+v", server1)
	}
	if server2 := hostStatus(t, st, "server2"); server2.Connected || len(server2.Ports) != 0 {
		t.Errorf("server2 status = %+v", server2)
	}
	if !strings.Contains(out.String(), "2026-01-02 03:04:05 :3000 forwarded (server1)") {
		t.Errorf("log:\n%s", out)
	}

	// a second step changes nothing
	connects := f.connects
	d.Step()
	if f.connects != connects {
		t.Error("reconnected a live master")
	}
}

func TestStepHostOrder(t *testing.T) {
	d, _, _ := newTestDaemon(t)
	st := d.Step()
	if len(st.Hosts) != 2 || st.Hosts[0].Name != "server1" || st.Hosts[1].Name != "server2" {
		t.Errorf("hosts = %+v", st.Hosts)
	}
}

func TestStepCancelsUnwanted(t *testing.T) {
	d, f, _ := newTestDaemon(t)
	mustWant(t, d.paths, "server1", 3000, 4000)
	d.Step()

	mustWant(t, d.paths, "server1", 4000)
	st := d.Step()

	if got := f.ports("server1"); !reflect.DeepEqual(got, []int{4000}) {
		t.Errorf("server1 forwards = %v", got)
	}
	if got := hostStatus(t, st, "server1").Ports; !reflect.DeepEqual(got, []PortStatus{{4000, PortUp}}) {
		t.Errorf("server1 ports = %+v", got)
	}
	// the master stays up with nothing forwarded
	mustWant(t, d.paths, "server1")
	st = d.Step()
	if !f.alive["server1"] || len(f.ports("server1")) != 0 || !hostStatus(t, st, "server1").Connected {
		t.Errorf("alive = %v, forwards = %v", f.alive, f.ports("server1"))
	}
}

func TestStepMovesPortBetweenHosts(t *testing.T) {
	d, f, _ := newTestDaemon(t)
	cfg := d.cfg
	mustWant(t, d.paths, "server1", 3000)
	d.Step()

	if err := TakeOver(d.paths, cfg, "server2", 3000); err != nil {
		t.Fatal(err)
	}
	st := d.Step()

	if got := f.ports("server1"); len(got) != 0 {
		t.Errorf("server1 still forwards %v", got)
	}
	if got := f.ports("server2"); !reflect.DeepEqual(got, []int{3000}) {
		t.Errorf("server2 forwards = %v", got)
	}
	if got := hostStatus(t, st, "server2").Ports; !reflect.DeepEqual(got, []PortStatus{{3000, PortUp}}) {
		t.Errorf("server2 ports = %+v", got)
	}
}

func TestStepTakesPortFromUntrackedForward(t *testing.T) {
	d, f, _ := newTestDaemon(t)
	// forwarded by someone else on server1 before the daemon started
	f.alive["server1"] = true
	f.fwd["server1"] = map[int]bool{3000: true}
	mustWant(t, d.paths, "server2", 3000)

	d.Step()

	if got := f.ports("server1"); len(got) != 0 {
		t.Errorf("server1 still forwards %v", got)
	}
	if got := f.ports("server2"); !reflect.DeepEqual(got, []int{3000}) {
		t.Errorf("server2 forwards = %v", got)
	}
}

func TestStepConnectFails(t *testing.T) {
	d, f, out := newTestDaemon(t)
	f.noConnect["server1"] = true
	mustWant(t, d.paths, "server1", 3000)

	st := d.Step()

	want := HostStatus{Name: "server1", Connected: false, Ports: []PortStatus{{3000, PortReconnecting}}}
	if got := hostStatus(t, st, "server1"); !reflect.DeepEqual(got, want) {
		t.Errorf("server1 status = %+v", got)
	}
	if !strings.Contains(out.String(), "cannot connect to server1: Connection timed out") {
		t.Errorf("log:\n%s", out)
	}
	// the lock is released
	if _, err := os.Stat(d.paths.Lock("server1")); !os.IsNotExist(err) {
		t.Errorf("lock left behind: %v", err)
	}
}

func TestStepReconnectsAfterDrop(t *testing.T) {
	d, f, _ := newTestDaemon(t)
	mustWant(t, d.paths, "server1", 3000, 4001)
	d.Step()

	f.drop("server1")
	st := d.Step()

	if f.connects != 2 {
		t.Errorf("connects = %d, want 2", f.connects)
	}
	if got := f.ports("server1"); !reflect.DeepEqual(got, []int{3000, 4001}) {
		t.Errorf("server1 forwards = %v", got)
	}
	if got := hostStatus(t, st, "server1"); !got.Connected || got.Ports[0].State != PortUp {
		t.Errorf("server1 status = %+v", got)
	}
}

func TestStepPortInUse(t *testing.T) {
	d, f, out := newTestDaemon(t)
	// server2 wants 3000 too (should not happen, but the files can say so)
	mustWant(t, d.paths, "server1", 3000)
	mustWant(t, d.paths, "server2", 3000)

	st := d.Step()

	if got := f.ports("server1"); !reflect.DeepEqual(got, []int{3000}) {
		t.Errorf("server1 forwards = %v", got)
	}
	if got := hostStatus(t, st, "server2").Ports; !reflect.DeepEqual(got, []PortStatus{{3000, PortReconnecting}}) {
		t.Errorf("server2 ports = %+v", got)
	}
	if !strings.Contains(out.String(), "cannot forward :3000 on server2 (local port in use?)") {
		t.Errorf("log:\n%s", out)
	}
}

func TestCleanup(t *testing.T) {
	d, f, _ := newTestDaemon(t)
	f.alive["server1"] = true
	f.fwd["server1"] = map[int]bool{3000: true, 4000: true, 9999: true}
	mustWant(t, d.paths, "server1", 4000)

	d.Cleanup()

	// 3000 is a config port not wanted; 9999 is not in the config
	if got := f.ports("server1"); !reflect.DeepEqual(got, []int{4000, 9999}) {
		t.Errorf("server1 forwards = %v", got)
	}
}

func TestEnsureMasterLive(t *testing.T) {
	p := testPaths(t)
	f := newFakeSSH()
	f.alive["server1"] = true
	if err := EnsureMaster(f, p, "server1", true); err != nil {
		t.Fatal(err)
	}
	if f.connects != 0 {
		t.Error("connected a live master")
	}
}

func TestLockHostStale(t *testing.T) {
	p := testPaths(t)
	lock := p.Lock("server1")
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	unlock := lockHost(p, "server1")
	if time.Since(start) > 2*time.Second {
		t.Error("waited on a stale lock")
	}
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("lock not held: %v", err)
	}
	unlock()
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Errorf("lock not released: %v", err)
	}
}

func TestAcquirePID(t *testing.T) {
	p := testPaths(t)

	release, err := acquirePID(p.DaemonPID)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p.DaemonPID)
	if strings.TrimSpace(string(data)) != fmt.Sprint(os.Getpid()) {
		t.Errorf("pid file = %q", data)
	}
	if pid, ok := DaemonPID(p); !ok || pid != os.Getpid() {
		t.Errorf("DaemonPID = %d, %v", pid, ok)
	}

	// we are alive, so a second daemon is refused
	if _, err := acquirePID(p.DaemonPID); err != errDaemonRunning {
		t.Errorf("second acquire err = %v", err)
	}

	release()
	if _, err := os.Stat(p.DaemonPID); !os.IsNotExist(err) {
		t.Errorf("pid file not removed: %v", err)
	}
}

func TestAcquirePIDStale(t *testing.T) {
	p := testPaths(t)
	// a pid that cannot exist
	if err := os.WriteFile(p.DaemonPID, []byte("999999999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := DaemonPID(p); ok {
		t.Error("stale pid counted as running")
	}
	release, err := acquirePID(p.DaemonPID)
	if err != nil {
		t.Fatalf("stale pid file blocked start: %v", err)
	}
	release()
}

func TestSignalDaemonNotRunning(t *testing.T) {
	p := testPaths(t)
	if err := SignalDaemon(p); err != errNoDaemon {
		t.Errorf("err = %v", err)
	}
	if stopped, err := StopDaemon(p); stopped || err != nil {
		t.Errorf("StopDaemon = %v, %v", stopped, err)
	}
}

func TestStepLogsProblemsOnce(t *testing.T) {
	d, f, out := newTestDaemon(t)
	f.noConnect["server1"] = true
	mustWant(t, d.paths, "server1", 3000)
	// another app holds 5432
	f.alive["server2"] = true
	f.fwd["other"] = map[int]bool{5432: true}
	f.alive["other"] = true
	mustWant(t, d.paths, "server2", 5432)

	for i := 0; i < 3; i++ {
		d.Step()
	}
	log := out.String()
	if n := strings.Count(log, "cannot connect to server1"); n != 1 {
		t.Errorf("connect error logged %d times:\n%s", n, log)
	}
	if n := strings.Count(log, "cannot forward :5432 on server2"); n != 1 {
		t.Errorf("forward error logged %d times:\n%s", n, log)
	}

	// recovery is logged once
	delete(f.noConnect, "server1")
	d.Step()
	d.Step()
	if n := strings.Count(out.String(), "connected: server1\n"); n != 1 {
		t.Errorf("connected logged %d times:\n%s", n, out)
	}

	// the same error after a recovery is logged again
	f.drop("server1")
	f.noConnect["server1"] = true
	d.Step()
	if n := strings.Count(out.String(), "cannot connect to server1"); n != 2 {
		t.Errorf("connect error logged %d times after recovery:\n%s", n, out)
	}

	// a new failed set is logged; an empty one is not
	mustWant(t, d.paths, "server2", 5432, 6379)
	f.fwd["other"][6379] = true
	d.Step()
	if !strings.Contains(out.String(), "cannot forward :5432 :6379 on server2") {
		t.Errorf("changed failed set not logged:\n%s", out)
	}
	delete(f.fwd, "other")
	before := out.Len()
	d.Step()
	if strings.Contains(out.String()[before:], "cannot forward") {
		t.Errorf("logged an empty failed set:\n%s", out)
	}
}

func TestPortInUse(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if !portInUse(port) {
		t.Errorf("port %d has a listener", port)
	}
	l.Close()
	if portInUse(port) {
		t.Errorf("port %d is free", port)
	}
}
