package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// version is set by the release build (-X main.version=...).
var version = "dev"

const (
	bold  = "\033[1m"
	reset = "\033[0m"
)

const defaultConfig = `# pota config
# [HOST]: a Host alias in ~/.ssh/config (user, address, key go there)
# NAME = ports: one line per profile. Ranges like 9000-9002 work.

# TUI colors, before the first section: 0-255 or #rrggbb.
# theme.focus = 208        # current tab and column
# theme.focus_text = #000000
# theme.ok = 208           # connected, forwarded
# theme.warn = 214         # reconnecting, partly on
# theme.dim = 241          # borders, help, off
# theme.error = 203

[server1]
web = 8080, 9000-9002
db = 5432

# [pc1]
# web = 8080
`

func main() {
	paths, err := DefaultPaths()
	if err == nil {
		err = checkDeps()
	}
	if err == nil {
		err = paths.EnsureDirs()
	}
	if err == nil {
		a := &app{
			paths:       paths,
			ssh:         execSSH{},
			out:         os.Stdout,
			hostAddr:    sshHostname,
			portInUse:   portInUse,
			startDaemon: StartDaemon,
			wait:        3 * time.Second,
		}
		err = a.run(os.Args[1:])
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", errSt.Render("error:"), err)
		os.Exit(1)
	}
}

func checkDeps() error {
	if _, err := exec.LookPath("ssh"); err != nil {
		return errors.New("missing dependencies: ssh")
	}
	return nil
}

// sshHostname asks ssh for the address it would connect to.
func sshHostname(host string) string {
	out, err := exec.Command("ssh", "-G", host).Output()
	if err != nil {
		return ""
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 && f[0] == "hostname" {
			return f[1]
		}
	}
	return ""
}

type app struct {
	paths       Paths
	ssh         SSH
	out         io.Writer
	hostAddr    func(host string) string
	portInUse   func(port int) bool
	startDaemon func(Paths) error
	wait        time.Duration // how long up / down wait for the daemon
}

func (a *app) info(format string, args ...any) {
	fmt.Fprintf(a.out, "%s %s\n", focusSt.Render("▸"), fmt.Sprintf(format, args...))
}

func (a *app) ok(format string, args ...any) {
	fmt.Fprintf(a.out, "%s %s\n", okSt.Render("✓"), fmt.Sprintf(format, args...))
}

func (a *app) warn(format string, args ...any) {
	fmt.Fprintf(a.out, "%s %s\n", warnSt.Render("⚠"), fmt.Sprintf(format, args...))
}

func (a *app) run(args []string) error {
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}

	switch cmd {
	case "init":
		return a.cmdInit()
	case "help", "-h", "--help":
		a.usage()
		return nil
	case "", "status", "up", "down", "daemon":
	default:
		return fmt.Errorf("unknown command: %s\n  run: pota help", cmd)
	}

	cfg, err := LoadConfig(a.paths.ConfigFile)
	if err != nil {
		return err
	}
	applyTheme(cfg.Theme)
	switch cmd {
	case "":
		if len(cfg.Hosts) == 0 {
			return fmt.Errorf("no hosts configured: %s", a.paths.ConfigFile)
		}
		return a.runTUI(cfg)
	case "status":
		return a.cmdStatus(cfg)
	case "up":
		if arg(1) == "" {
			return errors.New("usage: pota up HOST [PROFILE]")
		}
		return a.cmdUp(cfg, arg(1), arg(2))
	case "down":
		if arg(1) == "" {
			return errors.New("usage: pota down HOST [PROFILE]")
		}
		return a.cmdDown(cfg, arg(1), arg(2))
	default: // daemon
		if arg(1) == "stop" {
			stopped, err := StopDaemon(a.paths)
			if stopped {
				a.ok("daemon stopped")
			}
			return err
		}
		return NewDaemon(cfg, a.paths, execSSH{}, a.out).Run()
	}
}

func (a *app) cmdInit() error {
	if _, err := os.Stat(a.paths.ConfigFile); err == nil {
		a.warn("config already exists: %s", a.paths.ConfigFile)
		return nil
	}
	if err := os.WriteFile(a.paths.ConfigFile, []byte(defaultConfig), 0o644); err != nil {
		return err
	}
	a.ok("created config: %s", a.paths.ConfigFile)
	a.info("edit it to match your setup, then run: pota")
	return nil
}

// hostPorts returns the host's profile ports, or none if profile is empty.
func hostPorts(cfg *Config, host, profile string) ([]int, error) {
	h, err := cfg.Host(host)
	if err != nil {
		return nil, err
	}
	if profile == "" {
		return nil, nil
	}
	p, err := h.Profile(profile)
	if err != nil {
		return nil, err
	}
	return p.Ports, nil
}

func (a *app) alive(host string) bool {
	_, err := a.ssh.Check(a.paths.Socket(host), host)
	return err == nil
}

func (a *app) cmdUp(cfg *Config, host, profile string) error {
	ports, err := hostPorts(cfg, host, profile)
	if err != nil {
		return err
	}
	// want first: if the connect fails, the daemon keeps trying
	if len(ports) > 0 {
		if err := TakeOver(a.paths, cfg, host, ports...); err != nil {
			return err
		}
	}

	var connErr error
	if !a.alive(host) {
		a.info("connecting to %s%s%s...", bold, host, reset)
		if connErr = EnsureMaster(a.ssh, a.paths, host, false); connErr == nil {
			a.ok("connected: %s", host)
		}
	}

	if AnyWanted(a.paths, cfg) {
		since := mtime(a.paths.Status)
		if err := a.kickDaemon(); err != nil {
			return err
		}
		// on a connect error the ports cannot be up; the error says why
		if len(ports) > 0 && connErr == nil {
			if st, ok := a.waitStatus(since); ok {
				a.reportPorts(st, host, ports)
			} else {
				a.warn("daemon has not answered yet; see: pota status")
			}
		}
		a.info("reopens dropped ports in background; log: %s", a.paths.DaemonLog)
	}
	return connErr
}

// kickDaemon tells a running daemon to act now, or starts one.
func (a *app) kickDaemon() error {
	err := SignalDaemon(a.paths)
	if errors.Is(err, errNoDaemon) {
		return a.startDaemon(a.paths)
	}
	return err
}

func mtime(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// waitStatus waits until the daemon writes status.json after since.
func (a *app) waitStatus(since time.Time) (Status, bool) {
	deadline := time.Now().Add(a.wait)
	for {
		if mtime(a.paths.Status).After(since) {
			if st, err := ReadStatus(a.paths.Status); err == nil {
				return st, true
			}
		}
		if time.Now().After(deadline) {
			return Status{}, false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (a *app) reportPorts(st Status, host string, ports []int) {
	state := map[int]string{}
	for _, h := range st.Hosts {
		if h.Name == host {
			for _, p := range h.Ports {
				state[p.Port] = p.State
			}
		}
	}
	var failed []int
	for _, p := range ports {
		if state[p] == PortUp {
			a.ok(":%d forwarded (%s)", p, host)
		} else {
			failed = append(failed, p)
		}
	}
	if len(failed) > 0 {
		a.warn("cannot forward %s on %s yet (local port in use?)", joinPorts(failed), host)
	}
}

func (a *app) cmdDown(cfg *Config, host, profile string) error {
	ports, err := hostPorts(cfg, host, profile)
	if err != nil {
		return err
	}
	if profile == "" {
		return a.disconnect(host)
	}
	return a.closePorts(host, ports)
}

// disconnect drops the host's wanted ports and closes its master.
func (a *app) disconnect(host string) error {
	if err := WriteWant(a.paths, host, nil); err != nil {
		return err
	}
	if a.alive(host) || isSocket(a.paths.Socket(host)) {
		a.ssh.Exit(a.paths.Socket(host), host)
		a.ok("disconnected: %s", host)
	}
	if err := SignalDaemon(a.paths); err != nil && !errors.Is(err, errNoDaemon) {
		return err
	}
	return nil
}

// closePorts stops wanting the ports. The daemon cancels them; with no
// daemon, it cancels them itself.
func (a *app) closePorts(host string, ports []int) error {
	if err := DelWant(a.paths, host, ports...); err != nil {
		return err
	}
	since := mtime(a.paths.Status)
	err := SignalDaemon(a.paths)
	if errors.Is(err, errNoDaemon) {
		// nobody else will close them
		if !a.alive(host) {
			return nil
		}
		for _, p := range ports {
			if a.ssh.Cancel(a.paths.Socket(host), host, p) == nil {
				a.ok(":%d closed", p)
			}
		}
		return nil
	}
	if err != nil {
		return err
	}
	if a.wait == 0 {
		return nil
	}
	if _, ok := a.waitStatus(since); ok {
		a.ok("%s closed (%s)", joinPorts(ports), host)
	} else {
		a.warn("daemon has not answered yet; see: pota status")
	}
	return nil
}

// statusFresh is how old status.json may be before status checks ssh itself.
const statusFresh = 3 * daemonInterval

func (a *app) cmdStatus(cfg *Config) error {
	for _, hs := range a.snapshot(cfg) {
		fmt.Fprintln(a.out, formatHost(hs, a.hostAddr(hs.Name)))
	}
	if pid, running := DaemonPID(a.paths); running {
		fmt.Fprintln(a.out, dimSt.Render(fmt.Sprintf("daemon running (pid %d), log: %s", pid, a.paths.DaemonLog)))
	}
	return nil
}

// snapshot returns every config host's state, in config order. It uses
// status.json when the daemon runs and wrote it lately, else asks ssh.
func (a *app) snapshot(cfg *Config) []HostStatus {
	daemon := map[string]HostStatus{}
	if _, running := DaemonPID(a.paths); running && time.Since(mtime(a.paths.Status)) < statusFresh {
		if st, err := ReadStatus(a.paths.Status); err == nil {
			for _, hs := range st.Hosts {
				daemon[hs.Name] = hs
			}
		}
	}

	out := make([]HostStatus, 0, len(cfg.Hosts))
	for _, h := range cfg.Hosts {
		d, ok := daemon[h.Name]
		if !ok {
			out = append(out, a.probeHost(h.Name))
			continue
		}
		// Wants change before the daemon writes status; show them now.
		state := map[int]string{}
		for _, p := range d.Ports {
			state[p.Port] = p.State
		}
		// The daemon writes status every 5s; a master can die or connect in
		// between, so ask the master itself.
		connected := a.alive(h.Name)
		hs := HostStatus{Name: h.Name, Connected: connected, Ports: []PortStatus{}}
		want, _ := ReadWant(a.paths, h.Name)
		for _, p := range want {
			s := state[p]
			if s == "" || !connected {
				s = PortReconnecting
			}
			hs.Ports = append(hs.Ports, PortStatus{Port: p, State: s})
		}
		out = append(out, hs)
	}
	return out
}

// probeHost builds a host's status without the daemon.
func (a *app) probeHost(host string) HostStatus {
	hs := HostStatus{Name: host, Connected: a.alive(host), Ports: []PortStatus{}}
	want, _ := ReadWant(a.paths, host)
	for _, p := range want {
		state := PortReconnecting
		if hs.Connected && a.portInUse(p) {
			state = PortUp
		}
		hs.Ports = append(hs.Ports, PortStatus{Port: p, State: state})
	}
	return hs
}

func formatHost(hs HostStatus, addr string) string {
	var up, down []string
	for _, p := range hs.Ports {
		if p.State == PortUp {
			up = append(up, strconv.Itoa(p.Port))
		} else {
			down = append(down, strconv.Itoa(p.Port))
		}
	}
	name := bold + hs.Name + reset
	if addr != "" {
		name += " (" + addr + ")"
	}

	var line string
	switch {
	case hs.Connected:
		ports := "no tunnels"
		if len(up) > 0 {
			ports = strings.Join(up, " ")
		}
		line = okSt.Render("●") + " " + name + " " + okSt.Render(ports)
	case len(down) > 0:
		line = warnSt.Render("◌") + " " + name + " disconnected"
	default:
		plain := hs.Name
		if addr != "" {
			plain += " (" + addr + ")"
		}
		return dimSt.Render("○ " + plain + " disconnected")
	}
	if len(down) > 0 {
		line += " " + warnSt.Render("reconnecting "+strings.Join(down, " "))
	}
	return line
}

func (a *app) usage() {
	fmt.Fprintf(a.out, `%[1]spota%[2]s — SSH tunnel manager v%[3]s

%[1]sUSAGE%[2]s
  pota                      Launch interactive TUI
  pota init                 Create default config
  pota status               Show all connections & tunnels
  pota up HOST [PROFILE]    Connect & optionally apply profile
                            (HOST is a Host alias in ~/.ssh/config)
  pota down HOST [PROFILE]  Close tunnels (or disconnect)
  pota daemon [stop]        Run (or stop) the reconnect daemon

%[1]sRECONNECT%[2]s
  Ports you turn on are saved. A daemon starts on its own and reopens
  them after a drop (e.g. network switch). It runs without prompts, so
  the ssh key must work without a passphrase prompt (agent or keychain).

%[1]sEXAMPLES%[2]s
  pota up server1 web    Connect to server1, forward web ports
  pota down server1 db   Close db ports on server1
  pota down server1      Disconnect from server1 entirely

%[1]sFILES%[2]s
  %[4]s
  %[5]s
`, bold, reset, version, a.paths.ConfigFile, a.paths.DaemonLog)
}
