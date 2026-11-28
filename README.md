# servermd

A one-command manager for docker compose projects — no unit files, no
systemd vocabulary.

```
$ cd ~/compose/grocy
$ servermd add              # registers this directory, named "grocy"
Added grocy → /home/me/compose/grocy
  next:  servermd start grocy

$ servermd start            # docker compose up -d, in that directory
Started grocy (pid 42317)

$ servermd                  # what is registered / running
NAME   STATE
grocy  active running

$ servermd logs -f
```

## Install

```sh
./install.sh                    # build a package for this distro and install it
./install.sh --package          # just build it, into ./dist
./install.sh --prefix ~/.local  # no package manager, no root
```

`install.sh` needs Go, detects the distro (`/etc/os-release`) and builds the
matching package — `.deb` via `dpkg-deb`, pacman `.pkg.tar.zst`, `.rpm` via
`rpmbuild`, or a `.tar.gz` fallback. Every package carries the binary **and the
fish, bash and zsh completions**, so completion works as soon as it is
installed. Force a format with `--format deb|rpm|pacman|tarball`.

```sh
make            # build ./servermd
make package    # native package into ./dist
make install    # plain copy into ~/.local/bin
```

## Everyday commands

| command | does |
|---|---|
| `servermd` | List projects |
| `servermd add [DIR]` | Register a directory (default: current one). Name = directory name. |
| `servermd start [NAME] [-- ARGS...]` | Run `docker compose up -d` there, in the background |
| `servermd stop [NAME]` | Stop the process tree, then `docker compose down` |
| `servermd restart [NAME]` | Stop, then start |
| `servermd logs [NAME] [-f] [-n N]` | Show or follow output |
| `servermd status [NAME]` | Dir, commands, state |
| `servermd cd [NAME]` | Print its directory: `cd "$(servermd cd)"` |
| `servermd rm NAME` | Unregister (running projects need `--force`) |
| `servermd list -a -l` | All projects / extra columns |

**The name is optional whenever exactly one project is registered** — so a
one-project setup is just `servermd start`, `servermd stop`, `servermd logs`.

`up`/`down` are aliases for `start`/`stop`.

## When a project isn't the default

Defaults are `docker compose up -d` / `docker compose down` in the directory
you registered. Override any of it at registration time:

```sh
servermd add ~/compose/media --name media \
    --start 'docker compose -f docker-compose.nas.yml up -d' \
    --stop  'docker compose -f docker-compose.nas.yml down' \
    --pwd   /srv/media \
    -d "Movie server"
```

Extra arguments are appended to the start command, so compose subcommands work
without re-registering:

```sh
servermd start media -- ps
servermd start media -- logs -f web
```

Anything that is not compose works too — the commands are plain `sh -c`:

```sh
servermd add ~/app --start './run.sh --daemon' --stop './run.sh --stop'
```

## Shell completion

Candidates come from `servermd` itself (it knows the registry), so one
command installs completion for fish, bash or zsh:

```sh
# fish
servermd completion fish > ~/.config/fish/completions/servermd.fish

# bash
servermd completion bash > ~/.local/share/bash-completion/completions/servermd

# zsh (any directory on $fpath)
servermd completion zsh > "${fpath[1]}/_servermd"
```

No argument guesses from `$SHELL`. Packages install all three, but the
completion is only loaded if your shell is configured to read those
directories (fish: yes by default; bash: `bash-completion`; zsh: `compinit`).
For a hand-built binary: tab completes subcommands, project names
(with their directories as descriptions), flags, and — after
`servermd start NAME -- ` — the compose subcommands:

```
$ servermd start <TAB>
media   /srv/media
grocy   /home/me/compose/grocy
$ servermd start grocy -- <TAB>
up  down  ps  logs  restart  exec  run ...
```

## Where things live

* Registry — `~/.config/servermd/projects.json` (`SERVERMD_CONFIG`).
  One JSON object per project; hand-editable, but you never need to.

  ```json
  {
    "projects": [
      { "name": "grocy", "dir": "/home/me/compose/grocy" },
      { "name": "media", "dir": "/srv/media", "start": "docker compose -f nas.yml up -d" }
    ]
  }
  ```
* Logs — `~/.local/state/servermd/logs/NAME.log` (`SERVERMD_STATE_DIR`), appended across starts.

## Behaviour

* `start` puts the command in its own session (so `stop` signals the whole
  tree: SIGTERM, then SIGKILL after 5 s), writes output to the log and exits
  immediately. `start --foreground` stays attached; Ctrl-C stops it.
* `stop` always runs the stop command, even if the process is already gone —
  that is what brings containers down when the start command was
  `docker compose up`.
* `add` warns if the directory has no `compose.yaml`/`docker-compose.yml` and
  you did not give a custom start command.
* No daemon. To bring projects up at login:

  ```sh
  servermd list -a | awk 'NR>1 {print $1}' | while read -r p; do
      servermd start "$p" >/dev/null 2>&1
  done
  ```

## Development

```sh
make          # build
make test     # ./test.sh — smoke tests in a throwaway config dir
```
