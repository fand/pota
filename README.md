# pota

![pota](docs/columns.png)

SSH port forwarding with a TUI. Turn ports on per host, and a small daemon
reopens them when the connection drops (e.g. after a network switch).

Uses the system `ssh` with ControlMaster, so `~/.ssh/config` just works.
macOS and Linux.

## Install

```sh
brew tap fand/tap && brew trust fand/tap   # Homebrew asks to trust third-party taps
brew install fand/tap/pota
# or
curl -fsSL https://raw.githubusercontent.com/fand/pota/main/install.sh | sh
```

Installs the latest release to `~/.local/bin` (set `POTA_INSTALL_DIR` to
change). Or with Go: `go install github.com/fand/pota@latest`.

## Config

`~/.config/pota/config` (`pota init` writes an example):

```ini
# sections are Host aliases in ~/.ssh/config; lines are profiles
[server1]
web = 8080, 9000-9002
db = 5432

[pc1]
web = 8080
```

Optional colors, before the first section: `theme.focus`, `theme.focus_text`,
`theme.ok`, `theme.warn`, `theme.dim`, `theme.error` (0-255 or `#rrggbb`).

## Use

```sh
pota                  # TUI
pota up server1 web   # connect and forward a profile
pota down server1 web # close a profile
pota down server1     # disconnect
pota status
```

TUI keys: `space` toggle, `←→` host, `v` column / tree / tab view,
`d` disconnect, `q` quit.

State and the daemon log live in `~/.local/state/pota/`.
