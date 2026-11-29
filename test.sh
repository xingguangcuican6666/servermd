#!/bin/sh
# Smoke tests for serverctl. Runs against a throwaway config/state directory.
set -eu

cd "$(dirname "$0")"
SMD="$(pwd)/serverctl"
SANDBOX=$(mktemp -d)
export SERVERCTL_CONFIG="$SANDBOX/projects.json"
export SERVERCTL_STATE_DIR="$SANDBOX/state"
trap 'rm -rf "$SANDBOX"' EXIT INT TERM

fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok - $*"; }

mkdir -p "$SANDBOX/app" "$SANDBOX/other"
(cd "$SANDBOX/app" && touch compose.yaml)
$SMD add "$SANDBOX/app" --start 'echo started in $PWD; sleep 30' --stop 'echo stopped-cleanly' >/dev/null
grep -q '"name": "app"' "$SERVERCTL_CONFIG" || fail "add did not register the directory"
grep -q "\"dir\": \"$SANDBOX/app\"" "$SERVERCTL_CONFIG" || fail "dir not recorded"
pass "add"

# default name comes from the current directory when no DIR is given
mkdir -p "$SANDBOX/my-app"
(cd "$SANDBOX/my-app" && "$SMD" add >/dev/null)
grep -q '"name": "my-app"' "$SERVERCTL_CONFIG" || fail "add from cwd did not name the project after the directory"
$SMD rm my-app >/dev/null
pass "add from cwd"

# add is idempotent-safe: refuses to clobber
if $SMD add "$SANDBOX/other" -n app >/dev/null 2>&1; then fail "add overwrote existing project"; fi
$SMD add "$SANDBOX/other" -n other >/dev/null || fail "add with --name failed"
pass "add refuses duplicate / --name works"

# custom start command + pwd override
$SMD add "$SANDBOX/other" -n custom --start 'echo custom $PWD' --pwd /tmp >/dev/null || fail "add custom failed"
$SMD show custom | grep -q '"start": "echo custom \$PWD"' || fail "custom start not stored"
$SMD show custom | grep -q '"dir": "/tmp"' || fail "pwd override not applied"
pass "custom start command and pwd"

# --- default commands -------------------------------------------------------
mkdir -p "$SANDBOX/plain"
$SMD add "$SANDBOX/plain" -n plain </dev/null 2>/dev/null || fail "add plain failed"

# the same directory cannot be registered under two names by accident
if $SMD add "$SANDBOX/other" -n tricky </dev/null 2>/dev/null; then fail "duplicate dir accepted"; fi
pass "duplicate directory refused"
$SMD status plain | grep -q 'start: docker compose up -d' || fail "default start command wrong"
$SMD status plain | grep -q 'stop:  docker compose down' || fail "default stop command not derived"
if $SMD show plain | grep -q '"start"'; then fail "defaults should not be materialised"; fi
pass "compose defaults stay implicit"

# --- start / status / stop --------------------------------------------------
$SMD rm plain >/dev/null
$SMD start app >/dev/null || fail "start failed"
$SMD status app | grep -q 'active running' || fail "status should be active"
$SMD list | grep -q '^app' || fail "list should show active project"
pass "start + status"

$SMD logs app -n 20 | grep -q 'start' || fail "log missing header"
pass "logs"

if $SMD start app >/dev/null 2>&1; then fail "double start allowed"; fi
pass "double start refused"

$SMD stop app | grep -q 'stopped-cleanly' || fail "custom stop command not run"
$SMD list -a | grep '^app' | grep -q 'exited' || fail "stopped project should show exited"
if $SMD list | grep -q '^app'; then fail "inactive project shown without --all"; fi
pass "stop"

# --- long-running project, SIGKILL escalation --------------------------------
mkdir -p "$SANDBOX/longdir"
$SMD add "$SANDBOX/longdir" -n long --start "trap '' TERM; exec sleep 60" >/dev/null
$SMD start long >/dev/null || fail "start long failed"
PID=$(cat "$SERVERCTL_STATE_DIR/long.pid")
kill -0 "$PID" 2>/dev/null || fail "long project not running"
$SMD stop long >/dev/null
if [ -d "/proc/$PID" ]; then fail "long project survived stop"; fi
pass "stop kills a process that ignores SIGTERM"
# --- argument forwarding ----------------------------------------------------
mkdir -p "$SANDBOX/argsdir"
$SMD add "$SANDBOX/argsdir" -n args --start 'echo "args:$@"' >/dev/null
$SMD start args -- foo -d >/dev/null || fail "start with args failed"
$SMD logs args -n 5 | grep -q 'args:foo -d' || fail "arguments not forwarded"
pass "argument forwarding"

# --- omit name when only one project is a candidate --------------------------
$SMD rm args >/dev/null && $SMD rm long >/dev/null && $SMD rm custom >/dev/null &&
    $SMD rm other >/dev/null && $SMD rm app >/dev/null
$SMD add "$SANDBOX/other" -n custom --start 'echo custom $PWD' --pwd /tmp >/dev/null
$SMD start >/dev/null || fail "start without a name failed for a single project"
$SMD logs custom -n 5 | grep -q 'custom /tmp' || fail "custom pwd not used"
pass "custom pwd honoured; name omitable with one project"

# --- cd helper --------------------------------------------------------------
[ "$($SMD cd)" = "/tmp" ] || fail "cd printed the wrong dir (custom pwd)"
pass "cd"

# --- rm ---------------------------------------------------------------------
$SMD rm custom >/dev/null || fail "rm failed"
if $SMD list -a | grep -q '^custom'; then fail "removed project still listed"; fi
pass "rm"

# --- single-project shortcuts ------------------------------------------------
$SMD add "$SANDBOX/app" --start 'echo single; sleep 30' >/dev/null
$SMD start >/dev/null || fail "start without a name failed for a single project"
$SMD status | grep -q 'active running' || fail "status without a name failed"
$SMD stop >/dev/null
pass "name may be omitted with one project"

# --- registry survives concurrent-ish rewrites (atomic save) ----------------
echo '{"projects":[]}' >"$SERVERCTL_CONFIG"
for n in a b c d; do mkdir -p "$SANDBOX/$n"; $SMD add "$SANDBOX/$n" -n "$n" >/dev/null 2>&1; done
$SMD list -a | grep -c . | grep -q 5 || fail "registry lost entries"
pass "registry save is atomic"

# --- completion --------------------------------------------------------------
$SMD __complete serverctl "" | cut -f1 | grep -qx start || fail "subcommands not completed"
$SMD __complete serverctl start "" | cut -f1 | grep -qx d || fail "project names not completed"
$SMD __complete serverctl start a | cut -f1 | grep -qx a || fail "completion ignores the prefix"
if $SMD __complete serverctl start d "" | grep -q .; then fail "completed past the project name"; fi
$SMD __complete serverctl start - | cut -f1 | grep -qx -- --foreground || fail "start flags not completed"
$SMD __complete serverctl start d -- "" | cut -f1 | grep -qx ps || fail "compose subcommands not completed after --"
$SMD __complete serverctl add "$SANDBOX/ap" | cut -f1 | grep -qx "$SANDBOX/app/" || fail "directories not completed"
$SMD completion fish | grep -q '__serverctl_complete' || fail "fish script wrong"
$SMD completion bash | grep -q '_serverctl' || fail "bash script wrong"
$SMD completion zsh | grep -q '#compdef' || fail "zsh script wrong"
pass "completion"

# --- docker container state --------------------------------------------------
# A fake docker on PATH reports one running compose project; with the pid
# gone, state must come from the containers, not from the old pid file.
mkdir -p "$SANDBOX/fakebin"
cat >"$SANDBOX/fakebin/docker" <<EOF
#!/bin/sh
[ "\$1" = "ps" ] || exit 1
printf 'dk-web-1\trunning\tUp 2 hours\tdk\t$SANDBOX/dk\t$SANDBOX/dk/compose.yaml\t2026-11-29 03:00:00 +0800 CST\n'
printf 'dk-db-1\trunning\tUp 2 hours\tdk\t$SANDBOX/dk\t$SANDBOX/dk/compose.yaml\t2026-11-29 03:00:00 +0800 CST\n'
printf 'dk-old-1\texited\tExited (0) 3 hours ago\tdkold\t$SANDBOX/dkold\t$SANDBOX/dkold/compose.yaml\t2026-11-29 01:00:00 +0800 CST\n'
EOF
chmod +x "$SANDBOX/fakebin/docker"
mkdir -p "$SANDBOX/dk" "$SANDBOX/dkold"
touch "$SANDBOX/dk/compose.yaml" "$SANDBOX/dkold/compose.yaml"
PATH="$SANDBOX/fakebin:$PATH" $SMD add "$SANDBOX/dk" >/dev/null
PATH="$SANDBOX/fakebin:$PATH" $SMD list -a | grep '^dk ' | grep -q 'active running' ||
    fail "running containers not detected"
PATH="$SANDBOX/fakebin:$PATH" $SMD status dk | grep -q '2/2 containers up' ||
    fail "container count not reported"
PATH="$SANDBOX/fakebin:$PATH" $SMD discover | grep -q dkold ||
    fail "discover did not find the unregistered project"
PATH="$SANDBOX/fakebin:$PATH" $SMD discover | grep -q '^dk ' && fail "discover listed a registered project"
if PATH="$SANDBOX/fakebin:$PATH" $SMD start dk >/dev/null 2>&1; then
    fail "start ignored running containers"
fi
# no docker at all: fall back to the recorded process state
$SMD list -a | grep '^dk ' | grep -q 'never run' || fail "docker-less state wrong"
rm "$SANDBOX/fakebin/docker"
pass "container state, discover and start guard"

# --- compose flag order ------------------------------------------------------
# `docker compose up -f file -d` is rejected by compose; add repairs the order
# instead of storing a command that can never work.
mkdir -p "$SANDBOX/flags"
touch "$SANDBOX/flags/docker-compose.local.yml"
$SMD add "$SANDBOX/flags" -n flags \
    --start 'docker compose up -f docker-compose.local.yml -d' >/dev/null 2>&1 ||
    fail "add with misplaced flags failed"
$SMD show flags | grep -q '"start": "docker compose -f docker-compose.local.yml up -d"' ||
    fail "misplaced -f was not moved in front of the subcommand"
$SMD status flags | grep -q 'stop:  docker compose -f docker-compose.local.yml down' ||
    fail "stop command was not derived from the repaired start command"
# already-correct and non-compose commands are left alone
$SMD add "$SANDBOX/flags" -n flags --force \
    --start 'docker compose -f docker-compose.local.yml up -d' >/dev/null
$SMD show flags | grep -q '"start": "docker compose -f docker-compose.local.yml up -d"' ||
    fail "a correct start command was rewritten"
$SMD add "$SANDBOX/flags" -n flags --force --start './run.sh -f -d' >/dev/null
$SMD show flags | grep -q '"start": "./run.sh -f -d"' || fail "a non-compose command was rewritten"
# an entry that predates the repair still gets pointed out by status
cp "$SERVERCTL_CONFIG" "$SANDBOX/reg.bak"
printf '{"projects":[{"name":"flags","dir":"%s","start":"docker compose up -f docker-compose.local.yml -d"}]}\n' \
    "$SANDBOX/flags" >"$SERVERCTL_CONFIG"
$SMD status flags | grep -q 'warn:  compose flags must precede the subcommand' ||
    fail "status did not warn about a misplaced flag"
$SMD status flags | grep -q -- "fix: serverctl add $SANDBOX/flags --force --start 'docker compose -f docker-compose.local.yml up -d'" ||
    fail "status did not offer the repaired command"
cp "$SANDBOX/reg.bak" "$SERVERCTL_CONFIG"
pass "compose flags are moved before the subcommand"

# --- pull: batch image updates ----------------------------------------------
# The fake docker reports two running projects and records the compose
# commands instead of running them, so the whole path is observable offline.
mkdir -p "$SANDBOX/pl" "$SANDBOX/pbuilt" "$SANDBOX/pf" "$SANDBOX/fakebin"
touch "$SANDBOX/pl/compose.yaml" "$SANDBOX/pbuilt/compose.yaml" "$SANDBOX/pf/compose.local.yml"
digest="sha256:$(printf '%064d' 1)"
cat >"$SANDBOX/fakebin/docker" <<EOF
#!/bin/sh
case "\$1" in
ps)
    printf 'pl-web-1\trunning\tUp\tpl\t$SANDBOX/pl\t$SANDBOX/pl/compose.yaml\t2026-11-29 03:00:00 +0800 CST\n'
    printf 'pbuilt-app-1\trunning\tUp\tpbuilt\t$SANDBOX/pbuilt\t$SANDBOX/pbuilt/compose.yaml\t2026-11-29 03:00:00 +0800 CST\n'
    printf 'pf-web-1\trunning\tUp\tpf\t$SANDBOX/pf\t$SANDBOX/pf/compose.local.yml\t2026-11-29 03:00:00 +0800 CST\n'
    ;;
inspect) # --format TEMPLATE NAME... ; one line per container, as docker does
    shift 3
    for n in "\$@"; do
        case "\$n" in
        pbuilt*) printf '/%s\tpbuilt:dev\t\n' "\$n" ;;
        pf-*) printf '/%s\trepo.local/pf:1\t$digest\n' "\$n" ;;
        *) printf '/%s\tnginx:1.27\t$digest\n' "\$n" ;;
        esac
    done
    ;;
compose)
    echo "\$*" >>"$SANDBOX/compose.log"
    echo "ran: # \$*"
    ;;
esac
EOF
chmod +x "$SANDBOX/fakebin/docker"
PATH="$SANDBOX/fakebin:$PATH" $SMD add "$SANDBOX/pl" >/dev/null
PATH="$SANDBOX/fakebin:$PATH" $SMD add "$SANDBOX/pbuilt" >/dev/null
PATH="$SANDBOX/fakebin:$PATH" $SMD add "$SANDBOX/pf" \
    --start 'docker compose -f compose.local.yml up -d' >/dev/null
: >"$SANDBOX/compose.log"
out=$(PATH="$SANDBOX/fakebin:$PATH" $SMD pull -a)
echo "$out" | grep -q 'ran: # compose pull' || fail "pull did not run compose pull"
echo "$out" | grep -q 'ran: # compose up -d' || fail "pull did not recreate the containers"
echo "$out" | grep -q 'Skipped pbuilt (no registry image to update)' || fail "pull should skip a locally built image"
grep -q '^compose pull' "$SANDBOX/compose.log" || fail "compose pull not invoked: $(cat "$SANDBOX/compose.log")"
grep -q 'pbuilt' "$SANDBOX/compose.log" && fail "pull ran compose for a locally built image"
pass "pull -a pulls and recreates"

# --check answers without downloading anything, and still answers when the
# registry cannot be reached (nginx:1.27 lives on Docker Hub)
out=$(PATH="$SANDBOX/fakebin:$PATH" $SMD pull -a --check 2>&1) ||
    fail "pull --check failed: $out"
echo "$out" | grep -q 'nginx:1.27' || fail "check did not report the image"
echo "$out" | grep -qE 'up to date|update available|unknown' || fail "check reported no state"
pass "pull --check reports without pulling"

# -f from the start command must appear in both derived commands, and
# --dry-run must not run them
before=$(wc -l <"$SANDBOX/compose.log")
out=$(PATH="$SANDBOX/fakebin:$PATH" $SMD pull pf --dry-run)
echo "$out" | grep -q 'docker compose -f compose.local.yml pull$' ||
    fail "dry-run lost the compose file: $out"
echo "$out" | grep -q 'docker compose -f compose.local.yml up -d$' ||
    fail "dry-run did not plan the recreate: $out"
[ "$(wc -l <"$SANDBOX/compose.log")" -eq "$before" ] || fail "dry-run ran compose"
pass "pull dry-run shows the commands only"

$SMD __complete serverctl "" | cut -f1 | grep -qx pull || fail "pull not completed"
$SMD __complete serverctl pull - | cut -f1 | grep -qx -- --check || fail "pull flags not completed"
pass "pull completion"

# --- packaging --------------------------------------------------------------
# build the native format into a throwaway dir; a .deb and .tar.gz can be
# checked without root, other formats only need to produce a file
PKGDIR="$SANDBOX/dist"
$SMD completion fish >/dev/null 2>&1 || fail "completion command broken"
./install.sh --package --no-build --output "$PKGDIR" >/dev/null 2>&1 ||
    fail "install.sh --package failed"
[ -n "$(ls "$PKGDIR" 2>/dev/null)" ] || fail "no package produced"
case "$(ls "$PKGDIR")" in
*.deb) dpkg-deb -c "$PKGDIR"/*.deb | grep -q 'usr/share/fish/vendor_completions.d/serverctl.fish' ||
    fail "deb lacks the fish completion" ;;
*.pkg.tar.zst) bsdtar -tf "$PKGDIR"/*.pkg.tar.zst | grep -q 'usr/share/zsh/site-functions/_serverctl' ||
    fail "pacman package lacks the zsh completion" ;;
*.rpm) rpm -qlp "$PKGDIR"/*.rpm >/dev/null 2>&1 || fail "rpm unreadable" ;;
*.tar.gz) tar -tzf "$PKGDIR"/*.tar.gz | grep -q 'usr/bin/serverctl' || fail "tarball lacks the binary" ;;
*) fail "unexpected package format in $PKGDIR" ;;
esac
pass "install.sh builds a package with completions"
# the package keeps its historical name while installing serverctl
case "$(ls "$PKGDIR")" in
servermd*) ;;
*) fail "package is not named servermd: $(ls "$PKGDIR")" ;;
esac
pass "package name stays servermd"

# --- upgrade from the pre-rename layout --------------------------------------
# $SANDBOX/home stands in for ~; a stale ~/.local/bin copy and old state must
# not be destroyed, and old projects must reach the new paths once.
H="$SANDBOX/home"
mkdir -p "$H/.local/bin" "$H/.config/servermd" "$H/.local/state/servermd/logs"
cp ./serverctl "$H/.local/bin/serverctl"
echo '{"projects":[{"name":"kept","dir":"/tmp"}]}' >"$H/.config/servermd/projects.json"
echo old-log >"$H/.local/state/servermd/logs/kept.log"
HOME="$H" sh ./install.sh --prefix "$SANDBOX/prefix" --no-build >/dev/null ||
    fail "--prefix install failed"
grep -q '"name":"kept"' "$H/.config/serverctl/projects.json" || fail "old registry not carried over"
grep -qx old-log "$H/.local/state/serverctl/logs/kept.log" || fail "old logs not carried over"
[ -f "$H/.local/bin/serverctl" ] || fail "the old ~/.local/bin copy was deleted"
# a second install must not overwrite projects made since
echo '{"projects":[{"name":"newer","dir":"/tmp"}]}' >"$H/.config/serverctl/projects.json"
HOME="$H" sh ./install.sh --prefix "$SANDBOX/prefix" --no-build >/dev/null ||
    fail "second --prefix install failed"
grep -q 'newer' "$H/.config/serverctl/projects.json" || fail "repeat install clobbered the registry"
pass "upgrade from servermd keeps config and state"

echo "all tests passed"
