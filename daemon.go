package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ─── ssh ────────────────────────────────────────────────────────────────────

// SSH runs the external ssh command. Tests use a fake.
type SSH interface {
	// Check returns the master's pid, or an error if no master runs.
	Check(sock, host string) (int, error)
	// Connect starts a master in the background. batch turns off prompts.
	Connect(sock, host string, batch bool) error
	Forward(sock, host string, port int) error
	Cancel(sock, host string, port int) error
	Exit(sock, host string) error
}

type execSSH struct{}

var pidRe = regexp.MustCompile(`pid=([0-9]+)`)

func parseCheckPID(out string) (int, error) {
	m := pidRe.FindStringSubmatch(out)
	if m == nil {
		return 0, fmt.Errorf("no master: %s", strings.TrimSpace(out))
	}
	return strconv.Atoi(m[1])
}

func isSocket(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode()&os.ModeSocket != 0
}

func (execSSH) Check(sock, host string) (int, error) {
	if !isSocket(sock) {
		return 0, errors.New("no socket")
	}
	out, err := exec.Command("ssh", "-O", "check", "-S", sock, host).CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("no master: %s", strings.TrimSpace(string(out)))
	}
	return parseCheckPID(string(out))
}

func (execSSH) Connect(sock, host string, batch bool) error {
	// a dead master can leave its socket behind
	os.Remove(sock)

	// Command line options win over ~/.ssh/config.
	// A dead link makes the master exit after about 15s.
	args := []string{"-fNM", "-S", sock,
		"-o", "ControlPersist=yes",
		"-o", "ConnectTimeout=5",
		"-o", "ServerAliveInterval=5",
		"-o", "ServerAliveCountMax=2",
		"-o", "ExitOnForwardFailure=no",
	}
	if batch {
		args = append(args, "-o", "BatchMode=yes")
	}
	args = append(args, host)

	// The master outlives us and keeps stderr open, so a pipe would block
	// Wait. Use a file. Prompts still work: ssh uses /dev/tty for them.
	log, err := os.CreateTemp("", "pota-ssh-")
	if err != nil {
		return err
	}
	defer os.Remove(log.Name())
	defer log.Close()

	cmd := exec.Command("ssh", args...)
	cmd.Stderr = log
	if err := cmd.Run(); err == nil {
		return nil
	}
	return errors.New(lastLine(log.Name(), "ssh failed"))
}

func lastLine(path, def string) string {
	f, err := os.Open(path)
	if err != nil {
		return def
	}
	defer f.Close()
	last := def
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if l := strings.TrimSpace(strings.TrimRight(sc.Text(), "\r")); l != "" {
			last = l
		}
	}
	return last
}

func fwdSpec(port int) string {
	return fmt.Sprintf("%d:localhost:%d", port, port)
}

func (execSSH) Forward(sock, host string, port int) error {
	return exec.Command("ssh", "-O", "forward", "-S", sock, "-L", fwdSpec(port), host).Run()
}

func (execSSH) Cancel(sock, host string, port int) error {
	return exec.Command("ssh", "-O", "cancel", "-S", sock, "-L", fwdSpec(port), host).Run()
}

func (execSSH) Exit(sock, host string) error {
	err := exec.Command("ssh", "-O", "exit", "-S", sock, host).Run()
	os.Remove(sock)
	return err
}

// lockHost takes the per-host lock so only one master starts per host.
// After 60s it gives up and goes on.
func lockHost(paths Paths, host string) (unlock func()) {
	lock := paths.Lock(host)
	for i := 0; i < 300; i++ {
		if os.Mkdir(lock, 0o700) == nil {
			break
		}
		// a crashed holder leaves the lock; ssh gives up well before 60s
		if i == 0 {
			if fi, err := os.Stat(lock); err == nil && time.Since(fi.ModTime()) > time.Minute {
				os.Remove(lock)
				continue
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return func() { os.Remove(lock) }
}

// EnsureMaster connects the host's master if it is not running.
func EnsureMaster(s SSH, paths Paths, host string, batch bool) error {
	sock := paths.Socket(host)
	if _, err := s.Check(sock, host); err == nil {
		return nil
	}
	unlock := lockHost(paths, host)
	defer unlock()
	if _, err := s.Check(sock, host); err == nil {
		return nil
	}
	if err := s.Connect(sock, host, batch); err != nil {
		return fmt.Errorf("cannot connect to %s: %v", host, err)
	}
	return nil
}

// portInUse reports whether something listens on 127.0.0.1:PORT. It binds
// instead of dialing: a dial to a forward makes the master open a channel to
// the remote.
func portInUse(port int) bool {
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return errors.Is(err, syscall.EADDRINUSE)
	}
	l.Close()
	return false
}

// ─── want store ─────────────────────────────────────────────────────────────
// want/HOST lists the ports the user turned on, one per line.
// A port is wanted on one host at most.

func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp.")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// ReadWant returns the wanted ports of a host, sorted. No file means none.
func ReadWant(paths Paths, host string) ([]int, error) {
	data, err := os.ReadFile(paths.Want(host))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ports []int
	for _, l := range strings.Fields(string(data)) {
		if p, err := strconv.Atoi(l); err == nil {
			ports = append(ports, p)
		}
	}
	return uniqSorted(ports), nil
}

// WriteWant replaces the wanted ports of a host. No ports removes the file.
func WriteWant(paths Paths, host string, ports []int) error {
	ports = uniqSorted(ports)
	if len(ports) == 0 {
		err := os.Remove(paths.Want(host))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var b strings.Builder
	for _, p := range ports {
		fmt.Fprintf(&b, "%d\n", p)
	}
	return writeFileAtomic(paths.Want(host), []byte(b.String()))
}

func AddWant(paths Paths, host string, ports ...int) error {
	cur, err := ReadWant(paths, host)
	if err != nil {
		return err
	}
	return WriteWant(paths, host, append(cur, ports...))
}

func DelWant(paths Paths, host string, ports ...int) error {
	cur, err := ReadWant(paths, host)
	if err != nil {
		return err
	}
	drop := toSet(ports)
	var keep []int
	for _, p := range cur {
		if !drop[p] {
			keep = append(keep, p)
		}
	}
	return WriteWant(paths, host, keep)
}

// TakeOver wants the ports on host and drops them from every other host.
func TakeOver(paths Paths, cfg *Config, host string, ports ...int) error {
	for _, h := range cfg.Hosts {
		if h.Name == host {
			continue
		}
		if err := DelWant(paths, h.Name, ports...); err != nil {
			return err
		}
	}
	return AddWant(paths, host, ports...)
}

// AnyWanted reports whether any config host wants a port. Want files of
// hosts gone from the config are ignored, so they cannot keep the daemon up.
func AnyWanted(paths Paths, cfg *Config) bool {
	for _, h := range cfg.Hosts {
		if ports, _ := ReadWant(paths, h.Name); len(ports) > 0 {
			return true
		}
	}
	return false
}

func uniqSorted(ports []int) []int {
	s := toSet(ports)
	if len(s) == 0 {
		return nil
	}
	out := make([]int, 0, len(s))
	for p := range s {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

func toSet(ports []int) map[int]bool {
	s := make(map[int]bool, len(ports))
	for _, p := range ports {
		s[p] = true
	}
	return s
}

func joinPorts(ports []int) string {
	s := make([]string, len(ports))
	for i, p := range ports {
		s[i] = ":" + strconv.Itoa(p)
	}
	return strings.Join(s, " ")
}

// ─── status.json ────────────────────────────────────────────────────────────

const (
	PortUp           = "up"
	PortReconnecting = "reconnecting"
)

type Status struct {
	Hosts []HostStatus `json:"hosts"`
}

type HostStatus struct {
	Name      string       `json:"name"`
	Connected bool         `json:"connected"`
	Ports     []PortStatus `json:"ports"`
}

type PortStatus struct {
	Port  int    `json:"port"`
	State string `json:"state"`
}

func WriteStatus(path string, st Status) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(data, '\n'))
}

func ReadStatus(path string) (Status, error) {
	var st Status
	data, err := os.ReadFile(path)
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(data, &st)
	return st, err
}

// ─── daemon process ─────────────────────────────────────────────────────────

func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func readPID(path string) (int, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, pidAlive(pid)
}

// DaemonPID returns the pid of the running daemon.
func DaemonPID(paths Paths) (int, bool) {
	return readPID(paths.DaemonPID)
}

var errDaemonRunning = errors.New("daemon already running")

// acquirePID writes our pid file. It fails if a live daemon holds it.
func acquirePID(path string) (release func(), err error) {
	for i := 0; i < 2; i++ {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			fmt.Fprintf(f, "%d\n", os.Getpid())
			f.Close()
			return func() {
				// stop_daemon may have removed it and a new daemon taken it
				if pid, _ := readPID(path); pid == os.Getpid() {
					os.Remove(path)
				}
			}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if _, alive := readPID(path); alive {
			return nil, errDaemonRunning
		}
		os.Remove(path)
	}
	return nil, errDaemonRunning
}

// StartDaemon runs `pota daemon` in the background if it is not running.
func StartDaemon(paths Paths) error {
	if _, ok := DaemonPID(paths); ok {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(paths.DaemonLog, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(exe, "daemon")
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

var errNoDaemon = errors.New("daemon not running")

// SignalDaemon asks the daemon to act on the want files now.
func SignalDaemon(paths Paths) error {
	pid, ok := DaemonPID(paths)
	if !ok {
		return errNoDaemon
	}
	return syscall.Kill(pid, syscall.SIGUSR1)
}

// StopDaemon stops the daemon. It reports false if none was running.
func StopDaemon(paths Paths) (bool, error) {
	pid, ok := DaemonPID(paths)
	if !ok {
		return false, nil
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return false, err
	}
	os.Remove(paths.DaemonPID)
	return true, nil
}

// ─── daemon loop ────────────────────────────────────────────────────────────

const daemonInterval = 5 * time.Second

type Daemon struct {
	cfg       *Config
	paths     Paths
	ssh       SSH
	portInUse func(int) bool
	out       io.Writer
	now       func() time.Time

	// forwarded[host][port]: ports this daemon forwarded on a live master
	forwarded map[string]map[int]bool

	// Last logged connect error and failed forwards per host. A problem is
	// logged when it changes, not every tick.
	connErr    map[string]string
	failedFwds map[string]string
}

func NewDaemon(cfg *Config, paths Paths, s SSH, out io.Writer) *Daemon {
	return &Daemon{
		cfg:        cfg,
		paths:      paths,
		ssh:        s,
		portInUse:  portInUse,
		out:        out,
		now:        time.Now,
		forwarded:  map[string]map[int]bool{},
		connErr:    map[string]string{},
		failedFwds: map[string]string{},
	}
}

func (d *Daemon) logf(format string, args ...any) {
	fmt.Fprintf(d.out, "%s %s\n", d.now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
}

func (d *Daemon) alive(host string) bool {
	_, err := d.ssh.Check(d.paths.Socket(host), host)
	return err == nil
}

func (d *Daemon) wanted() map[string]map[int]bool {
	want := map[string]map[int]bool{}
	for _, h := range d.cfg.Hosts {
		ports, err := ReadWant(d.paths, h.Name)
		if err != nil {
			d.logf("%s: %v", h.Name, err)
		}
		want[h.Name] = toSet(ports)
	}
	return want
}

// Cleanup cancels config ports that are not wanted on live masters, so the
// daemon starts from a known state.
func (d *Daemon) Cleanup() {
	want := d.wanted()
	for _, h := range d.cfg.Hosts {
		if !d.alive(h.Name) {
			continue
		}
		sock := d.paths.Socket(h.Name)
		for _, p := range h.AllPorts() {
			if !want[h.Name][p] {
				d.ssh.Cancel(sock, h.Name, p)
			}
		}
	}
}

// Step makes the forwards match the want files once and returns the state.
func (d *Daemon) Step() Status {
	want := d.wanted()
	alive := map[string]bool{}

	for _, h := range d.cfg.Hosts {
		alive[h.Name] = d.alive(h.Name)
		if !alive[h.Name] && len(want[h.Name]) > 0 {
			if err := EnsureMaster(d.ssh, d.paths, h.Name, true); err != nil {
				if msg := err.Error(); d.connErr[h.Name] != msg {
					d.logf("%s: reconnecting for %s: %s", h.Name, joinPorts(uniqSorted(keys(want[h.Name]))), msg)
					d.connErr[h.Name] = msg
				}
			} else {
				alive[h.Name] = true
				delete(d.connErr, h.Name)
				d.logf("connected: %s", h.Name)
			}
		}
		if !alive[h.Name] {
			// the forwards died with the master
			delete(d.forwarded, h.Name)
		}
	}

	// Cancel first, so a port moved to another host is free to forward.
	for _, h := range d.cfg.Hosts {
		if !alive[h.Name] {
			continue
		}
		for _, p := range uniqSorted(keys(d.forwarded[h.Name])) {
			if want[h.Name][p] {
				continue
			}
			if err := d.ssh.Cancel(d.paths.Socket(h.Name), h.Name, p); err != nil {
				d.logf("cannot close :%d on %s", p, h.Name)
			} else {
				d.logf(":%d closed (%s)", p, h.Name)
			}
			delete(d.forwarded[h.Name], p)
		}
	}

	up := map[string]map[int]bool{}
	for _, h := range d.cfg.Hosts {
		up[h.Name] = map[int]bool{}
		if !alive[h.Name] {
			continue
		}
		var failed []int
		for _, p := range uniqSorted(keys(want[h.Name])) {
			if d.forwarded[h.Name][p] && d.portInUse(p) {
				up[h.Name][p] = true
				continue
			}
			if err := d.forward(h.Name, p, alive, want); err != nil {
				failed = append(failed, p)
				continue
			}
			up[h.Name][p] = d.portInUse(p)
		}
		if key := joinPorts(failed); key != d.failedFwds[h.Name] {
			if key != "" {
				d.logf("cannot forward %s on %s (local port in use?)", key, h.Name)
			}
			d.failedFwds[h.Name] = key
		}
	}

	st := Status{Hosts: make([]HostStatus, 0, len(d.cfg.Hosts))}
	for _, h := range d.cfg.Hosts {
		hs := HostStatus{Name: h.Name, Connected: alive[h.Name], Ports: []PortStatus{}}
		for _, p := range uniqSorted(keys(want[h.Name])) {
			state := PortReconnecting
			if up[h.Name][p] {
				state = PortUp
			}
			hs.Ports = append(hs.Ports, PortStatus{Port: p, State: state})
		}
		st.Hosts = append(st.Hosts, hs)
	}
	return st
}

// forward forwards a port on host. If that fails, it cancels the port on
// other live masters that do not want it (a forward this daemon did not
// make) and tries once more.
func (d *Daemon) forward(host string, p int, alive map[string]bool, want map[string]map[int]bool) error {
	sock := d.paths.Socket(host)
	err := d.ssh.Forward(sock, host, p)
	if err != nil {
		for _, o := range d.cfg.Hosts {
			if o.Name != host && alive[o.Name] && !want[o.Name][p] {
				d.ssh.Cancel(d.paths.Socket(o.Name), o.Name, p)
			}
		}
		err = d.ssh.Forward(sock, host, p)
	}
	if err != nil {
		return err
	}
	if d.forwarded[host] == nil {
		d.forwarded[host] = map[int]bool{}
	}
	d.forwarded[host][p] = true
	d.logf(":%d forwarded (%s)", p, host)
	return nil
}

func keys(s map[int]bool) []int {
	out := make([]int, 0, len(s))
	for p := range s {
		out = append(out, p)
	}
	return out
}

// Run is `pota daemon`. It runs until nothing is wanted or it gets
// SIGTERM / SIGINT / SIGHUP.
func (d *Daemon) Run() error {
	// SIGUSR1 kills a Go process by default. Catch it before the pid file
	// exists, since other processes find us through that file.
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(usr1)
	defer signal.Stop(stop)

	release, err := acquirePID(d.paths.DaemonPID)
	if err != nil {
		return err
	}
	defer release()

	d.logf("daemon started (pid %d)", os.Getpid())
	d.Cleanup()

	tick := time.NewTicker(daemonInterval)
	defer tick.Stop()
	for {
		// pick up config edits without a restart
		if cfg, err := LoadConfig(d.paths.ConfigFile); err != nil {
			d.logf("%v", err)
		} else {
			d.cfg = cfg
		}

		st := d.Step()
		if err := WriteStatus(d.paths.Status, st); err != nil {
			d.logf("cannot write status: %v", err)
		}
		if !AnyWanted(d.paths, d.cfg) {
			d.logf("nothing wanted, daemon exits")
			return nil
		}
		select {
		case <-usr1:
		case <-tick.C:
		case <-stop:
			d.logf("daemon stopped")
			return nil
		}
	}
}
