#!/bin/sh
# uninstall.sh — remove serverctl. Saved projects and logs are kept.
#
#   ./uninstall.sh          stop running projects, then remove the package
#   ./uninstall.sh --purge  also delete the registry, state and logs
#
# Your projects stay in ~/.config/serverctl and ~/.local/state/serverctl
# unless you ask for --purge, so reinstalling picks up where you left off.
set -eu

PROG=serverctl
PKGNAME=${SERVERCTL_PKGNAME:-servermd}

PURGE=0
for a in "$@"; do
    case "$a" in
    --purge) PURGE=1 ;;
    -h | --help) sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "uninstall.sh: unknown option $a" >&2; exit 1 ;;
    esac
done

die() { echo "uninstall.sh: $*" >&2; exit 1; }
say() { echo "==> $*"; }

# When run through sudo, $HOME is root's; use the invoking user's instead so
# the projects that are stopped are the real ones.
if [ "$(id -u)" = 0 ] && [ -n "${SUDO_USER:-}" ]; then
    HOME=$(getent passwd "$SUDO_USER" | cut -d: -f6)
fi

SUDO=
if [ "$(id -u)" != 0 ]; then
    command -v sudo >/dev/null && SUDO=sudo || die "root is required (to remove a system package)"
fi

# Stop first: removing the binary under running projects leaves orphans.
if command -v "$PROG" >/dev/null; then
    "$PROG" list -a 2>/dev/null | awk 'NR > 1 && $2 == "active" { print $1 }' |
        while read -r name; do
            [ -n "$name" ] || continue
            say "stopping $name"
            "$PROG" stop "$name" >/dev/null 2>&1 || true
        done
fi

say "removing the $PKGNAME package"
if command -v pacman >/dev/null && pacman -Q "$PKGNAME" >/dev/null 2>&1; then
    $SUDO pacman -R --noconfirm "$PKGNAME"
fi
if command -v dpkg >/dev/null && dpkg -s "$PKGNAME" >/dev/null 2>&1; then
    $SUDO dpkg -r "$PKGNAME"
fi
if command -v rpm >/dev/null && rpm -q "$PKGNAME" >/dev/null 2>&1; then
    $SUDO rpm -e "$PKGNAME"
fi

# A binary from `make install` or --prefix belongs to no package; remove it
# only where the package did not put one.
for b in "$HOME/.local/bin/$PROG" "/usr/local/bin/$PROG"; do
    if [ -f "$b" ] && [ ! -e "/usr/bin/$PROG" ]; then
        say "removing $b"
        rm -f "$b"
    fi
done

if [ "$PURGE" = 1 ]; then
    say "purging saved projects and state"
    rm -rf "${HOME:-/nonexistent}/.config/$PROG" "${HOME:-/nonexistent}/.local/state/$PROG"
    say "done (projects deleted)"
else
    say "done; projects and logs kept in ~/.config/$PROG and ~/.local/state/$PROG"
    say "use --purge to delete them too"
fi
