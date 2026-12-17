package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParsePorts(t *testing.T) {
	tests := []struct {
		spec    string
		want    []int
		wantErr string
	}{
		{"3000", []int{3000}, ""},
		{"3000, 8100", []int{3000, 8100}, ""},
		{"3000 8100", []int{3000, 8100}, ""},
		{"3000,8100", []int{3000, 8100}, ""},
		{"  3000 ,  8100  ", []int{3000, 8100}, ""},
		{"4000-4003", []int{4000, 4001, 4002, 4003}, ""},
		{"3000, 4000-4002, 8100", []int{3000, 4000, 4001, 4002, 8100}, ""},
		{"5000-5000", []int{5000}, ""},
		{"", nil, ""},
		{"abc", nil, "bad port: abc"},
		{"3000x", nil, "bad port: 3000x"},
		{"0", nil, "bad port: 0"},
		{"65536", nil, "bad port: 65536"},
		{"4005-4000", nil, "bad port range: 4005-4000"},
		{"1-70000", nil, "bad port range: 1-70000"},
		{"4000-", nil, "bad port: 4000-"},
	}
	for _, tt := range tests {
		got, err := ParsePorts(tt.spec)
		if tt.wantErr != "" {
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("ParsePorts(%q) err = %v, want %q", tt.spec, err, tt.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParsePorts(%q) err = %v", tt.spec, err)
			continue
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ParsePorts(%q) = %v, want %v", tt.spec, got, tt.want)
		}
	}
}

func TestParseConfig(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []Host
	}{
		{
			name: "empty",
			text: "",
			want: nil,
		},
		{
			name: "hosts and profiles in file order",
			text: `
# pota config
[server1]
web = 3000, 4000-4002   # dev
api = 7000

[server2]
db = 5432 6379
`,
			want: []Host{
				{Name: "server1", Profiles: []Profile{
					{Name: "web", Spec: "3000, 4000-4002", Ports: []int{3000, 4000, 4001, 4002}},
					{Name: "api", Spec: "7000", Ports: []int{7000}},
				}},
				{Name: "server2", Profiles: []Profile{
					{Name: "db", Spec: "5432 6379", Ports: []int{5432, 6379}},
				}},
			},
		},
		{
			name: "whitespace and no spaces around =",
			text: "  [server1]  \n\tweb=3000\n   db   =   5432  \n",
			want: []Host{
				{Name: "server1", Profiles: []Profile{
					{Name: "web", Spec: "3000", Ports: []int{3000}},
					{Name: "db", Spec: "5432", Ports: []int{5432}},
				}},
			},
		},
		{
			name: "host with no profiles",
			text: "[server1]\n[m2]\nweb = 80\n",
			want: []Host{
				{Name: "server1"},
				{Name: "m2", Profiles: []Profile{{Name: "web", Spec: "80", Ports: []int{80}}}},
			},
		},
		{
			name: "repeated section adds to same host",
			text: "[server1]\na = 1\n[m2]\nb = 2\n[server1]\nc = 3\n",
			want: []Host{
				{Name: "server1", Profiles: []Profile{
					{Name: "a", Spec: "1", Ports: []int{1}},
					{Name: "c", Spec: "3", Ports: []int{3}},
				}},
				{Name: "m2", Profiles: []Profile{{Name: "b", Spec: "2", Ports: []int{2}}}},
			},
		},
		{
			name: "names with dots, dashes, underscores",
			text: "[my-host.lan]\nweb_1.x-y = 8080\n",
			want: []Host{
				{Name: "my-host.lan", Profiles: []Profile{
					{Name: "web_1.x-y", Spec: "8080", Ports: []int{8080}},
				}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := ParseConfig(strings.NewReader(tt.text), "cfg")
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if !reflect.DeepEqual(c.Hosts, tt.want) {
				t.Errorf("hosts = %+v\nwant  %+v", c.Hosts, tt.want)
			}
		})
	}
}

func TestParseConfigErrors(t *testing.T) {
	oldFormat := "old config format: cfg\n" +
		"  sections are now ssh Host aliases, keys are profiles:\n" +
		"    [server1]\n" +
		"    web = 8080, 9000-9002"
	tests := []struct {
		name    string
		text    string
		wantErr string
	}{
		{"old host section", "[host.server1]\nhost = server1\n", oldFormat},
		{"old profile section", "[profile.web]\nports = 3000\n", oldFormat},
		{"profile outside section", "web = 3000\n[server1]\n", "profile outside a [host] section: web = 3000"},
		{"bad line", "[server1]\njust text\n", "cfg:2: bad line: just text"},
		{"bad line outside section", "just text\n", "cfg:1: bad line: just text"},
		{"bad port", "[server1]\nweb = 3000, x\n", "cfg:2: bad port: x"},
		{"bad range", "[server1]\nweb = 4005-4000\n", "cfg:2: bad port range: 4005-4000"},
		{"no ports", "[server1]\nweb =\n", "cfg:2: profile web has no ports"},
		{"comment only value", "[server1]\nweb = # todo\n", "cfg:2: profile web has no ports"},
		{"duplicate profile", "[server1]\nweb = 1\nweb = 2\n", "cfg:3: duplicate profile web in [server1]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseConfig(strings.NewReader(tt.text), "cfg")
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("err = %v\nwant  %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")

	_, err := LoadConfig(path)
	want := "config not found: " + path + "\n  run: pota init"
	if err == nil || err.Error() != want {
		t.Errorf("missing file err = %v, want %q", err, want)
	}

	if err := os.WriteFile(path, []byte("[server1]\nweb = 3000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.HostNames(); !reflect.DeepEqual(got, []string{"server1"}) {
		t.Errorf("HostNames = %v", got)
	}
}

func TestLookups(t *testing.T) {
	c, err := ParseConfig(strings.NewReader(`
[server1]
web = 4000-4002, 3000
api = 3000, 7000
[server2]
db = 5432
`), "cfg")
	if err != nil {
		t.Fatal(err)
	}

	if got := c.HostNames(); !reflect.DeepEqual(got, []string{"server1", "server2"}) {
		t.Errorf("HostNames = %v", got)
	}

	if _, err := c.Host("nope"); err == nil || err.Error() != "unknown host: nope" {
		t.Errorf("Host(nope) err = %v", err)
	}

	h, err := c.Host("server1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Profile("db"); err == nil || err.Error() != "host server1 has no profile: db" {
		t.Errorf("Profile(db) err = %v", err)
	}
	if got := h.AllPorts(); !reflect.DeepEqual(got, []int{3000, 4000, 4001, 4002, 7000}) {
		t.Errorf("AllPorts = %v", got)
	}

	ports, err := c.Ports("server2", "db")
	if err != nil || !reflect.DeepEqual(ports, []int{5432}) {
		t.Errorf("Ports(server2, db) = %v, %v", ports, err)
	}
	if _, err := c.Ports("server2", "web"); err == nil || err.Error() != "host server2 has no profile: web" {
		t.Errorf("Ports(server2, web) err = %v", err)
	}
	if _, err := c.Ports("x", "web"); err == nil || err.Error() != "unknown host: x" {
		t.Errorf("Ports(x, web) err = %v", err)
	}
}

func TestPaths(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	t.Setenv("XDG_STATE_HOME", "/st")
	p, err := DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	checks := []struct{ got, want string }{
		{p.ConfigDir, "/cfg/pota"},
		{p.ConfigFile, "/cfg/pota/config"},
		{p.StateDir, "/st/pota"},
		{p.SocketDir, "/st/pota/sockets"},
		{p.WantDir, "/st/pota/want"},
		{p.DaemonPID, "/st/pota/daemon.pid"},
		{p.DaemonLog, "/st/pota/daemon.log"},
		{p.Status, "/st/pota/status.json"},
		{p.Socket("server1"), "/st/pota/sockets/server1.sock"},
		{p.Lock("server1"), "/st/pota/sockets/server1.sock.lock"},
		{p.Want("server1"), "/st/pota/want/server1"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("got %s, want %s", c.got, c.want)
		}
	}
}

func TestPathsDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	p, err := DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".config", "pota", "config"); p.ConfigFile != want {
		t.Errorf("ConfigFile = %s, want %s", p.ConfigFile, want)
	}
	if want := filepath.Join(home, ".local", "state", "pota"); p.StateDir != want {
		t.Errorf("StateDir = %s, want %s", p.StateDir, want)
	}
}

func TestEnsureDirs(t *testing.T) {
	base := t.TempDir()
	p := NewPaths(filepath.Join(base, "cfg"), filepath.Join(base, "st"))
	if err := p.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{p.StateDir, p.SocketDir} {
		fi, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("%s mode = %v, want 0700", d, fi.Mode().Perm())
		}
	}
	for _, d := range []string{p.ConfigDir, p.WantDir} {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			t.Errorf("%s not created: %v", d, err)
		}
	}
}

func TestParseTheme(t *testing.T) {
	cfg, err := ParseConfig(strings.NewReader("theme.focus = #ff8800\ntheme.ok=10 # green\n\n[server1]\nweb = 3000\n"), "cfg")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Theme["focus"] != "#ff8800" || cfg.Theme["ok"] != "10" || len(cfg.Theme) != 2 {
		t.Errorf("theme = %v", cfg.Theme)
	}
	if len(cfg.Hosts) != 1 {
		t.Errorf("hosts = %v", cfg.HostNames())
	}

	for _, tc := range []struct{ in, want string }{
		{"theme.nope = 1\n", "unknown theme color: nope"},
		{"theme.focus = orange\n", "bad color for theme.focus"},
		{"theme.focus = 256\n", "bad color for theme.focus"},
		{"theme.focus = #12345\n", "bad color for theme.focus"},
		// theme lines only before the first section
		{"[server1]\ntheme.focus = 1\n", "theme lines go before the first"},
	} {
		_, err := ParseConfig(strings.NewReader(tc.in), "cfg")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: err = %v, want %q", tc.in, err, tc.want)
		}
	}
}
