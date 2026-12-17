package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Paths holds the config and state locations.
type Paths struct {
	ConfigDir  string
	ConfigFile string
	StateDir   string
	SocketDir  string
	WantDir    string
	DaemonPID  string
	DaemonLog  string
	Status     string
}

// DefaultPaths reads XDG_CONFIG_HOME and XDG_STATE_HOME. Empty counts as unset.
func DefaultPaths() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}
	return NewPaths(
		envOr("XDG_CONFIG_HOME", filepath.Join(home, ".config")),
		envOr("XDG_STATE_HOME", filepath.Join(home, ".local", "state")),
	), nil
}

// NewPaths builds Paths from the config and state base dirs.
func NewPaths(configHome, stateHome string) Paths {
	configDir := filepath.Join(configHome, "pota")
	stateDir := filepath.Join(stateHome, "pota")
	return Paths{
		ConfigDir:  configDir,
		ConfigFile: filepath.Join(configDir, "config"),
		StateDir:   stateDir,
		SocketDir:  filepath.Join(stateDir, "sockets"),
		WantDir:    filepath.Join(stateDir, "want"),
		DaemonPID:  filepath.Join(stateDir, "daemon.pid"),
		DaemonLog:  filepath.Join(stateDir, "daemon.log"),
		Status:     filepath.Join(stateDir, "status.json"),
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func (p Paths) Socket(host string) string {
	return filepath.Join(p.SocketDir, host+".sock")
}

// Lock is the per-host lock dir.
func (p Paths) Lock(host string) string {
	return p.Socket(host) + ".lock"
}

func (p Paths) Want(host string) string {
	return filepath.Join(p.WantDir, host)
}

// EnsureDirs creates the config and state dirs, with the state dirs private.
func (p Paths) EnsureDirs() error {
	for _, d := range []string{p.ConfigDir, p.SocketDir, p.WantDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	for _, d := range []string{p.StateDir, p.SocketDir} {
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

type Profile struct {
	Name  string
	Spec  string // ports as written in the config
	Ports []int
}

// Host is a Host alias in ~/.ssh/config with its profiles in file order.
type Host struct {
	Name     string
	Profiles []Profile
}

type Config struct {
	Hosts []Host
	// Theme maps a theme key (see ThemeKeys) to a color: an ANSI number
	// (0-255) or #rgb / #rrggbb.
	Theme map[string]string
}

// ThemeKeys are the colors the TUI lets the config change.
var ThemeKeys = []string{"focus", "focus_text", "ok", "warn", "dim", "error"}

var colorRe = regexp.MustCompile(`^(#[0-9a-fA-F]{3}|#[0-9a-fA-F]{6}|[0-9]{1,3})$`)

// parseThemeLine reads "theme.KEY = COLOR".
func (c *Config) parseThemeLine(key, val string) error {
	name := strings.TrimPrefix(key, "theme.")
	known := false
	for _, k := range ThemeKeys {
		known = known || k == name
	}
	if !known {
		return fmt.Errorf("unknown theme color: %s (known: %s)", name, strings.Join(ThemeKeys, ", "))
	}
	val = strings.TrimSpace(val)
	if !colorRe.MatchString(val) {
		return fmt.Errorf("bad color for %s: %q (use 0-255 or #rrggbb)", key, val)
	}
	if n, err := strconv.Atoi(val); err == nil && n > 255 {
		return fmt.Errorf("bad color for %s: %q (use 0-255 or #rrggbb)", key, val)
	}
	if c.Theme == nil {
		c.Theme = map[string]string{}
	}
	c.Theme[name] = val
	return nil
}

var (
	sectionRe = regexp.MustCompile(`^\[(.+)\]$`)
	profileRe = regexp.MustCompile(`^([A-Za-z0-9_.-]+)\s*=\s*(.*)$`)
	rangeRe   = regexp.MustCompile(`^([0-9]+)-([0-9]+)$`)
	portRe    = regexp.MustCompile(`^[0-9]+$`)
)

// LoadConfig reads and parses the config file.
func LoadConfig(path string) (*Config, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("config not found: %s\n  run: pota init", path)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseConfig(f, path)
}

// ParseConfig parses config text. path is only used in error messages.
func ParseConfig(r io.Reader, path string) (*Config, error) {
	c := &Config{}
	var cur *Host
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		line = stripComment(line)
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if m := sectionRe.FindStringSubmatch(line); m != nil {
			name := strings.TrimSpace(m[1])
			if strings.HasPrefix(name, "host.") || strings.HasPrefix(name, "profile.") {
				return nil, fmt.Errorf("old config format: %s\n"+
					"  sections are now ssh Host aliases, keys are profiles:\n"+
					"    [server1]\n"+
					"    web = 8080, 9000-9002", path)
			}
			cur = c.addHost(name)
			continue
		}

		m := profileRe.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("%s:%d: bad line: %s", path, n, line)
		}
		if cur == nil {
			// settings go before the first section
			if strings.HasPrefix(m[1], "theme.") {
				if err := c.parseThemeLine(m[1], m[2]); err != nil {
					return nil, fmt.Errorf("%s:%d: %v", path, n, err)
				}
				continue
			}
			return nil, fmt.Errorf("profile outside a [host] section: %s", line)
		}
		if strings.HasPrefix(m[1], "theme.") {
			return nil, fmt.Errorf("%s:%d: %s: theme lines go before the first [host] section", path, n, m[1])
		}
		name, spec := m[1], m[2]
		if _, err := cur.Profile(name); err == nil {
			return nil, fmt.Errorf("%s:%d: duplicate profile %s in [%s]", path, n, name, cur.Name)
		}
		ports, err := ParsePorts(spec)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %v", path, n, err)
		}
		if len(ports) == 0 {
			return nil, fmt.Errorf("%s:%d: profile %s has no ports", path, n, name)
		}
		cur.Profiles = append(cur.Profiles, Profile{Name: name, Spec: spec, Ports: ports})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return c, nil
}

// stripComment cuts a "#" comment. "#" starts one at the line start or
// when a space follows it, so colors like #ff8800 are kept.
func stripComment(line string) string {
	if strings.HasPrefix(strings.TrimSpace(line), "#") {
		return ""
	}
	for i := 0; i < len(line); i++ {
		if line[i] == '#' && (i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t') {
			return line[:i]
		}
	}
	return line
}

// addHost returns the host, creating it if new. A repeated section adds to
// the same host.
func (c *Config) addHost(name string) *Host {
	for i := range c.Hosts {
		if c.Hosts[i].Name == name {
			return &c.Hosts[i]
		}
	}
	c.Hosts = append(c.Hosts, Host{Name: name})
	return &c.Hosts[len(c.Hosts)-1]
}

// ParsePorts expands "3000, 4000-4002" to [3000 4000 4001 4002].
// Tokens are split on commas and spaces. Order is kept as written.
func ParsePorts(spec string) ([]int, error) {
	var ports []int
	fields := strings.FieldsFunc(spec, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	})
	for _, tok := range fields {
		if m := rangeRe.FindStringSubmatch(tok); m != nil {
			lo, err1 := parsePort(m[1])
			hi, err2 := parsePort(m[2])
			if err1 != nil || err2 != nil || lo > hi {
				return nil, fmt.Errorf("bad port range: %s", tok)
			}
			for p := lo; p <= hi; p++ {
				ports = append(ports, p)
			}
			continue
		}
		if !portRe.MatchString(tok) {
			return nil, fmt.Errorf("bad port: %s", tok)
		}
		p, err := parsePort(tok)
		if err != nil {
			return nil, fmt.Errorf("bad port: %s", tok)
		}
		ports = append(ports, p)
	}
	return ports, nil
}

func parsePort(s string) (int, error) {
	p, err := strconv.Atoi(s)
	if err != nil || p < 1 || p > 65535 {
		return 0, fmt.Errorf("bad port: %s", s)
	}
	return p, nil
}

// HostNames lists hosts in file order.
func (c *Config) HostNames() []string {
	names := make([]string, len(c.Hosts))
	for i, h := range c.Hosts {
		names[i] = h.Name
	}
	return names
}

func (c *Config) Host(name string) (*Host, error) {
	for i := range c.Hosts {
		if c.Hosts[i].Name == name {
			return &c.Hosts[i], nil
		}
	}
	return nil, fmt.Errorf("unknown host: %s", name)
}

func (h *Host) Profile(name string) (*Profile, error) {
	for i := range h.Profiles {
		if h.Profiles[i].Name == name {
			return &h.Profiles[i], nil
		}
	}
	return nil, fmt.Errorf("host %s has no profile: %s", h.Name, name)
}

// Ports returns the ports of a host's profile.
func (c *Config) Ports(host, profile string) ([]int, error) {
	h, err := c.Host(host)
	if err != nil {
		return nil, err
	}
	p, err := h.Profile(profile)
	if err != nil {
		return nil, err
	}
	return p.Ports, nil
}

// AllPorts returns every port in the host's profiles, sorted, no duplicates.
func (h *Host) AllPorts() []int {
	seen := map[int]bool{}
	var ports []int
	for _, p := range h.Profiles {
		for _, port := range p.Ports {
			if !seen[port] {
				seen[port] = true
				ports = append(ports, port)
			}
		}
	}
	sort.Ints(ports)
	return ports
}
