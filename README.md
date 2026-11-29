# serverctl

A one-command manager for docker compose projects — no unit files, no
systemd vocabulary.

```
$ cd ~/compose/grocy
$ serverctl add              # registers this directory, named "grocy"
Added grocy → /home/me/compose/grocy
  next:  serverctl start grocy

$ serverctl start            # docker compose up -d, in that directory
Started grocy (pid 42317)

$ serverctl                  # what is registered / running
NAME   STATE
grocy  active running

$ serverctl logs -f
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

Packages are named after the repository, `servermd`, but install the command
`serverctl` (override with `SERVERCTL_PKGNAME=`).

```sh
make            # build ./serverctl
make package    # native package into ./dist
make install    # plain copy into ~/.local/bin
```

## Everyday commands

| command | does |
|---|---|
| `serverctl` | List projects |
| `serverctl add [DIR]` | Register a directory (default: current one). Name = directory name. |
| `serverctl start [NAME] [-- ARGS...]` | Run `docker compose up -d` there, in the background |
| `serverctl stop [NAME]` | Stop the process tree, then `docker compose down` |
| `serverctl restart [NAME]` | Stop, then start |
| `serverctl pull [NAME]` | Pull newer images and recreate that project's containers |
| `serverctl pull -a` | Same, for every running project |
| `serverctl pull -a --check` | Report which images are behind; downloads nothing |
| `serverctl logs [NAME] [-f] [-n N]` | Show or follow output |
| `serverctl status [NAME]` | Dir, commands, state |
| `serverctl cd [NAME]` | Print its directory: `cd "$(serverctl cd)"` |
| `serverctl discover` | Show compose projects docker runs that you never registered |
| `serverctl discover --add` | Register all of them |
| `serverctl rm NAME` | Unregister (running projects need `--force`) |
| `serverctl list -a -l` | All projects / extra columns |

**The name is optional whenever exactly one project is registered** — so a
one-project setup is just `serverctl start`, `serverctl stop`, `serverctl logs`.

`up`/`down` are aliases for `start`/`stop`.

## When a project isn't the default

Defaults are `docker compose up -d` / `docker compose down` in the directory
you registered. Override any of it at registration time:

```sh
serverctl add ~/compose/media --name media \
    --start 'docker compose -f docker-compose.nas.yml up -d' \
    --stop  'docker compose -f docker-compose.nas.yml down' \
    --pwd   /srv/media \
    -d "Movie server"
```

Extra arguments are appended to the start command, so compose subcommands work
without re-registering:

```sh
serverctl start media -- ps
serverctl start media -- logs -f web
```

Anything that is not compose works too — the commands are plain `sh -c`:

```sh
serverctl add ~/app --start './run.sh --daemon' --stop './run.sh --stop'
```

## Shell completion

Candidates come from `serverctl` itself (it knows the registry), so one
command installs completion for fish, bash or zsh:

```sh
# fish
serverctl completion fish > ~/.config/fish/completions/serverctl.fish

# bash
serverctl completion bash > ~/.local/share/bash-completion/completions/serverctl

# zsh (any directory on $fpath)
serverctl completion zsh > "${fpath[1]}/_serverctl"
```

No argument guesses from `$SHELL`. Packages install all three, but the
completion is only loaded if your shell is configured to read those
directories (fish: yes by default; bash: `bash-completion`; zsh: `compinit`).
For a hand-built binary: tab completes subcommands, project names
(with their directories as descriptions), flags, and — after
`serverctl start NAME -- ` — the compose subcommands:

```
$ serverctl start <TAB>
media   /srv/media
grocy   /home/me/compose/grocy
$ serverctl start grocy -- <TAB>
up  down  ps  logs  restart  exec  run ...
```

## Where things live

* Registry — `~/.config/serverctl/projects.json` (`SERVERCTL_CONFIG`).
  One JSON object per project; hand-editable, but you never need to.

  ```json
  {
    "projects": [
      { "name": "grocy", "dir": "/home/me/compose/grocy" },
      { "name": "media", "dir": "/srv/media", "start": "docker compose -f nas.yml up -d" }
    ]
  }
  ```
* Logs — `~/.local/state/serverctl/logs/NAME.log` (`SERVERCTL_STATE_DIR`), appended across starts.

## State comes from the containers

`docker compose up -d` returns immediately, so the pid `serverctl` recorded is
gone while the containers keep running. `list` and `status` therefore ask
docker (one `docker ps -a`, using the `com.docker.compose.*` labels) and
report the containers:

```
$ serverctl
NAME   STATE
grocy  active running          # 3/3 containers up
media  inactive exited         # 1 container stopped
```

If docker is not installed or the daemon is down, the recorded process state
is used instead — the table still works, it just knows less. `start` refuses
to act when the containers of that project are already running.

`discover` is the other direction: it lists compose projects docker is
running whose working dir is not registered, so a project started by hand
can be adopted with `serverctl discover --add`.

## Image updates

`docker compose pull` alone fetches new images but keeps the old containers
running until `up -d` recreates them, and doing that by hand for every project
is the tedious part:

```
$ serverctl pull -a --check            # what is behind? nothing is downloaded
NAME   IMAGE           STATE
media  lscr.io/linuxserver/jellyfin:latest  update available
grocy  grocy/grocy:4   up to date

$ serverctl pull -a                    # pull, then up -d in each project
==> media: docker compose pull
==> media: docker compose up -d
Updated media
Skipped blog (no registry image to update)
```

* `--check` asks the registry for the digest each running container's image
  tag points at now and compares it with the digest docker recorded when the
  container was created — so the answer costs no download. Docker Hub, ghcr.io
  and other OCI registries all work; an unreachable registry says `unknown`
  rather than failing.
* Projects whose images were built locally (`build:` in the compose file) have
  nothing to pull and are skipped with a note.
* The pull and recreate commands are derived from the project's own start
  command, so `-f`/`-p` flags carry over:
  `docker compose -f compose.local.yml up -d` becomes `… -f compose.local.yml pull`
  then `… -f compose.local.yml up -d`.
* `--dry-run` prints what would run without running it. `update` is an alias.

## Behaviour

* `start` puts the command in its own session (so `stop` signals the whole
  tree: SIGTERM, then SIGKILL after 5 s), writes output to the log and exits
  immediately. `start --foreground` stays attached; Ctrl-C stops it.
* `stop` always runs the stop command, even if the process is already gone —
  that is what brings containers down when the start command was
  `docker compose up`.
* `add` warns if the directory has no `compose.yaml`/`docker-compose.yml` and
  you did not give a custom start command.
* Compose flags must come before the subcommand — `docker compose -f x.yml up -d`,
  not `docker compose up -f x.yml -d`, which compose rejects with `unknown
  shorthand flag`. `add` moves misplaced `-f`/`-p`/`--env-file`/… in front
  automatically, and `status` points out any entry that still has them in the
  wrong place.
* No daemon. To bring projects up at login:

  ```sh
  serverctl list -a | awk 'NR>1 {print $1}' | while read -r p; do
      serverctl start "$p" >/dev/null 2>&1
  done
  ```

## Development

```sh
make          # build
make test     # ./test.sh — smoke tests in a throwaway config dir
```
