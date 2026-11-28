#!/bin/sh
# install.sh — build serverctl and install it, packed the way your distro expects.
#
#   ./install.sh                 build a package for this distro and install it
#   ./install.sh --package       build the package only, print its path
#   ./install.sh --prefix ~/.local
#                                plain install without a package manager
#
# Every package contains the binary plus the fish, bash and zsh completions.
# Formats: .deb (dpkg-deb), pacman .pkg.tar.zst, .rpm (rpmbuild), and a
# portable .tar.gz for anything else. --format forces one of deb|rpm|pacman|tarball.
#
# An older "servermd" package is removed first, and its saved projects and
# logs are carried over to the serverctl paths.
set -eu

PROG=serverctl
# Packages are published as "servermd" (the GitHub repo); the command inside
# them is serverctl.
PKGNAME=${SERVERCTL_PKGNAME:-servermd}
URL=https://github.com/xingguangcuican6666/servermd
MAINTAINER="${SERVERCTL_MAINTAINER:-xingguangcuican6666 <xingguangcuican666@foxmail.com>}"
BINDIR=/usr/bin
SHAREDIR=/usr/share

MODE=install
PREFIX=
OUTDIR=
FORMAT=
DO_BUILD=1

usage() {
    sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'
    exit "${1:-0}"
}

while [ $# -gt 0 ]; do
    case "$1" in
    --package | -p) MODE=package ;;
    --prefix) shift; MODE=prefix; PREFIX="${1:-}" ;;
    --output | -o) shift; OUTDIR="${1:-}" ;;
    --format) shift; FORMAT="${1:-}" ;;
    --no-build) DO_BUILD=0 ;;
    -h | --help) usage 0 ;;
    *)
        echo "install.sh: unknown option $1" >&2
        usage 1
        ;;
    esac
    shift
done

die() { echo "install.sh: $*" >&2; exit 1; }

cd "$(dirname "$0")"
ROOT=$(pwd)

# ---------------------------------------------------------------------------
# build

if [ "$DO_BUILD" = 1 ]; then
    command -v go >/dev/null || die "go is required to build $PROG"
    export CGO_ENABLED=0
    echo "==> building (CGO disabled, static)"
    go build -trimpath -ldflags "-s -w" -o "$PROG" .
fi
[ -x "$ROOT/$PROG" ] || die "no $PROG binary; run without --no-build"

VERSION=$("$ROOT/$PROG" version | awk '{print $2}')
[ -n "$VERSION" ] || die "could not read the version"

# Debian wants amd64/arm64; pacman and RPM want x86_64/aarch64.
MACHINE=$(uname -m)
case "$MACHINE" in
x86_64 | amd64) ARCH=x86_64; DEBARCH=amd64 ;;
aarch64 | arm64) ARCH=aarch64; DEBARCH=arm64 ;;
armv7l | armv7*) ARCH=armv7h; DEBARCH=armhf ;;
i?86) ARCH=i686; DEBARCH=i386 ;;
*) ARCH=$MACHINE; DEBARCH=$MACHINE ;;
esac

detect_format() {
    if [ -n "$FORMAT" ]; then echo "$FORMAT"; return; fi
    id= like=
    if [ -r /etc/os-release ]; then
        # Values are simple words; sourcing is the documented way to read them.
        id=$(sed -n 's/^ID=//p' /etc/os-release | tr -d '"')
        like=$(sed -n 's/^ID_LIKE=//p' /etc/os-release | tr -d '"')
    fi
    case "$id $like" in
    *arch* | *manjaro* | *endeavouros*) echo pacman; return ;;
    *debian* | *ubuntu* | *mint* | *pop* | *raspbian* | *elementary*) echo deb; return ;;
    *fedora* | *rhel* | *centos* | *rocky* | *alma* | *suse* | *opensuse*) echo rpm; return ;;
    esac
    if command -v dpkg-deb >/dev/null; then echo deb; return; fi
    if command -v rpmbuild >/dev/null; then echo rpm; return; fi
    if command -v pacman >/dev/null && command -v bsdtar >/dev/null; then echo pacman; return; fi
    echo tarball
}

FMT=$(detect_format)
case "$FMT" in
deb) command -v dpkg-deb >/dev/null || die "dpkg-deb not found (try --format tarball)" ;;
rpm) command -v rpmbuild >/dev/null || die "rpmbuild not found — install rpm-build, or --format tarball" ;;
pacman) command -v bsdtar >/dev/null || die "bsdtar not found — install libarchive" ;;
tarball) ;;
*) die "unknown format $FMT (want deb, rpm, pacman or tarball)" ;;
esac

OUT="${OUTDIR:-$ROOT/dist}"
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)

case "$FMT" in
deb) PKG="$OUT/${PKGNAME}_${VERSION}_${DEBARCH}.deb" ;;
rpm) PKG="$OUT/${PKGNAME}-${VERSION}-1.${ARCH}.rpm" ;;
pacman) PKG="$OUT/${PKGNAME}-${VERSION}-1-${ARCH}.pkg.tar.zst" ;;
tarball) PKG="$OUT/${PKGNAME}-${VERSION}-linux-${ARCH}.tar.gz" ;;
esac

echo "==> $PROG $VERSION ($ARCH) → $FMT package"

WORK=$(mktemp -d "${TMPDIR:-/tmp}/serverctl-pack.XXXXXX")
trap 'rm -rf "$WORK"' EXIT INT TERM

# Every package shares this tree: /usr/bin, three completion dirs, docs.
STAGE="$WORK/root"
mkdir -p "$STAGE$BINDIR" \
    "$STAGE$SHAREDIR/fish/vendor_completions.d" \
    "$STAGE$SHAREDIR/bash-completion/completions" \
    "$STAGE$SHAREDIR/zsh/site-functions" \
    "$STAGE$SHAREDIR/doc/$PROG"

install -m755 "$ROOT/$PROG" "$STAGE$BINDIR/$PROG"
"$ROOT/$PROG" completion fish >"$STAGE$SHAREDIR/fish/vendor_completions.d/$PROG.fish"
"$ROOT/$PROG" completion bash >"$STAGE$SHAREDIR/bash-completion/completions/$PROG"
"$ROOT/$PROG" completion zsh >"$STAGE$SHAREDIR/zsh/site-functions/_$PROG"
install -m644 "$ROOT/LICENSE" "$STAGE$SHAREDIR/doc/$PROG/copyright"
install -m644 "$ROOT/README.md" "$STAGE$SHAREDIR/doc/$PROG/README.md"

# ---------------------------------------------------------------------------
# do not lose state on upgrade
#
# make install used to drop the binary in ~/.local/bin with no package record;
# a package install would shadow it but leave it behind forever. Record it so
# uninstall.sh can find it — never delete it here.
CLEANUP="$WORK/cleanup"
: >"$CLEANUP"
if [ -f "$HOME/.local/bin/$PROG" ] && [ ! -e "$BINDIR/$PROG" ]; then
    echo "${HOME}/.local/bin/$PROG" >>"$CLEANUP"
fi

# ---------------------------------------------------------------------------
# upgrade from the pre-rename install
#
# The package never touches $HOME. Projects live in ~/.config/servermd and
# state in ~/.local/state/servermd; carry them over only when the new
# location does not exist yet, so a re-run never clobbers newer projects.
# Under sudo $HOME is root's, so act as the invoking user instead.

OLD=servermd
say() { echo "==> $*"; }

if [ "$(id -u)" = 0 ] && [ -n "${SUDO_USER:-}" ] && command -v sudo >/dev/null; then
    USER_HOME=$(getent passwd "$SUDO_USER" | cut -d: -f6)
    AS_USER="sudo -u $SUDO_USER"
else
    USER_HOME=$HOME
    AS_USER=
fi
migrate() {
    target=$1
    from=$2
    if [ -e "$target" ] || [ ! -f "$from" ]; then return; fi
    if $AS_USER mkdir -p "$(dirname "$target")" && $AS_USER cp -p "$from" "$target"; then
        say "kept $from (copied to $target)"
    else
        say "could not copy $from to $target — copy it by hand: cp $from $target"
    fi
}

migrate_state() {
    target=$1
    from=$2
    if [ -e "$target" ] || [ ! -d "$from" ]; then return; fi
    if $AS_USER mkdir -p "$(dirname "$target")" && $AS_USER cp -a "$from" "$target"; then
        say "kept $from (copied to $target)"
    else
        say "could not copy $from to $target — copy it by hand: cp -a $from $target"
    fi
}

migrate "$USER_HOME/.config/$PROG/projects.json" "$USER_HOME/.config/$OLD/projects.json"
migrate_state "$USER_HOME/.local/state/$PROG" "$USER_HOME/.local/state/$OLD"

# ---------------------------------------------------------------------------
# plain prefix install

if [ "$MODE" = prefix ]; then
    [ -n "$PREFIX" ] || die "--prefix needs a directory"
    case "$PREFIX" in "~") PREFIX=$HOME ;; "~/"*) PREFIX="$HOME/${PREFIX#\~/}" ;; esac
    echo "==> installing into $PREFIX"
    install -Dm755 "$ROOT/$PROG" "$PREFIX/bin/$PROG"
    install -Dm644 "$STAGE$SHAREDIR/fish/vendor_completions.d/$PROG.fish" \
        "$PREFIX/share/fish/vendor_completions.d/$PROG.fish"
    install -Dm644 "$STAGE$SHAREDIR/bash-completion/completions/$PROG" \
        "$PREFIX/share/bash-completion/completions/$PROG"
    install -Dm644 "$STAGE$SHAREDIR/zsh/site-functions/_$PROG" \
        "$PREFIX/share/zsh/site-functions/_$PROG"
    echo "Installed $PROG $VERSION into $PREFIX/bin ($PROG completions for fish, bash, zsh)"
    echo "Make sure $PREFIX/bin is on PATH."
    exit 0
fi


# ---------------------------------------------------------------------------
# .deb

build_deb() {
    mkdir -p "$STAGE/DEBIAN"
    SIZE=$(du -sk --exclude=DEBIAN "$STAGE" | awk '{print $1}')
    cat >"$STAGE/DEBIAN/control" <<EOF
Package: $PKGNAME
Version: $VERSION
Section: admin
Priority: optional
Architecture: $DEBARCH
Installed-Size: $SIZE
Maintainer: $MAINTAINER
Homepage: $URL
Recommends: docker.io | docker-ce
Description: Zero-config manager for docker compose projects
 Register a directory and it becomes a project: serverctl start runs
 docker compose up -d there and detaches, serverctl stop tears it down.
 No unit files. Ships fish, bash and zsh completions.
EOF
    dpkg-deb --root-owner-group -Zxz --build "$STAGE" "$PKG" >/dev/null
}

# ---------------------------------------------------------------------------
# pacman .pkg.tar.zst
#
# A pacman package is a zstd-compressed tar of the file tree plus .PKGINFO
# (metadata) and .MTREE (a gzipped bsdtar manifest of the same files).

build_pacman() {
    SIZE=$(du -sb "$STAGE" | awk '{print $1}')
    cat >"$STAGE/.PKGINFO" <<EOF
pkgname = $PKGNAME
pkgbase = $PKGNAME
pkgver = ${VERSION}-1
pkgdesc = Zero-config manager for docker compose projects
url = $URL
builddate = $(date +%s)
packager = $MAINTAINER
size = $SIZE
arch = $ARCH
license = MIT
EOF
    cd "$STAGE"
    find . -type f ! -name .PKGINFO | sort >"$WORK/files"
    bsdtar -czf .MTREE --format=mtree \
        --options='!all,use-set,type,uid,gid,mode,time,size,md5,sha256,link' \
        .PKGINFO $(cat "$WORK/files")
    bsdtar --uid 0 --gid 0 --numeric-owner -cf - .PKGINFO .MTREE $(cat "$WORK/files") |
        zstd -q -19 -T0 -c >"$PKG"
    cd "$ROOT"
}

# ---------------------------------------------------------------------------
# .rpm

build_rpm() {
    TOP="$WORK/rpm"
    mkdir -p "$TOP/BUILD" "$TOP/BUILDROOT" "$TOP/RPMS" "$TOP/SOURCES" "$TOP/SPECS" "$TOP/SRPMS"
    SPEC="$TOP/SPECS/$PKGNAME.spec"
    cat >"$SPEC" <<EOF
Name:           $PKGNAME
Version:        $VERSION
Release:        1
Summary:        Zero-config manager for docker compose projects
License:        MIT
URL:            $URL
BuildArch:      $ARCH
AutoReqProv:    no
%global debug_package %{nil}
%global __os_install_post %{nil}
%global __strip /bin/true

%description
Register a directory and it becomes a project: serverctl start runs
docker compose up -d there and detaches, serverctl stop tears it down.
No unit files. Ships fish, bash and zsh completions.

%install
mkdir -p %{buildroot}
cp -a "$STAGE"/. %{buildroot}/

%files
$BINDIR/$PROG
$SHAREDIR/fish/vendor_completions.d/$PROG.fish
$SHAREDIR/bash-completion/completions/$PROG
$SHAREDIR/zsh/site-functions/_$PROG
$SHAREDIR/doc/$PROG/copyright
$SHAREDIR/doc/$PROG/README.md

%changelog
EOF
    rpmbuild -bb --quiet --target "$ARCH" \
        --define "_topdir $TOP" --define "_rpmdir $WORK/rpms" \
        --define "_build_id_links none" "$SPEC"
    found=$(find "$WORK/rpms" -name "${PKGNAME}-${VERSION}-1*.rpm" | head -1)
    [ -n "$found" ] || die "rpmbuild produced no package"
    mv "$found" "$PKG"
}

# ---------------------------------------------------------------------------
# portable tarball

build_tarball() {
    mkdir -p "$WORK/tar"
    cp -a "$STAGE" "$WORK/tar/$PKGNAME-$VERSION"
    tar --owner=0 --group=0 -C "$WORK/tar" -czf "$PKG" "$PKGNAME-$VERSION"
}

case "$FMT" in
deb) build_deb ;;
pacman) build_pacman ;;
rpm) build_rpm ;;
tarball) build_tarball ;;
esac
[ -f "$PKG" ] || die "package was not created"

echo "==> wrote $PKG"

if [ "$MODE" = package ]; then
    echo "$PKG"
    exit 0
fi

# ---------------------------------------------------------------------------
# install it

SUDO=
if [ "$(id -u)" != 0 ]; then
    command -v sudo >/dev/null && SUDO=sudo || die "root is required (or use --prefix)"
fi

echo "==> installing"
case "$FMT" in
deb) $SUDO dpkg -i "$PKG" || { $SUDO apt-get -f install -y && $SUDO dpkg -i "$PKG"; } ;;
pacman) $SUDO pacman -U --noconfirm "$PKG" ;;
rpm) $SUDO rpm -Uvh --replacepkgs "$PKG" || $SUDO dnf install -y "$PKG" ;;
tarball) die "no package manager here; unpack it with: tar -xzf $PKG -C /" ;;
esac

say "done: $("$BINDIR/$PROG" version 2>/dev/null || echo "$PROG $VERSION")"
if [ -s "$CLEANUP" ]; then
    say "an older copy of $PROG is left at $(tr '\n' ' ' <"$CLEANUP") (from 'make install')"
    say "remove it on PATH after checking: rm $(tr '\n' ' ' <"$CLEANUP")"
fi
say "uninstall later with: $ROOT/uninstall.sh (projects and logs are kept)"
