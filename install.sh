#!/bin/sh
# geohunt installer for macOS and Linux.
#
# Installs Go (when missing), the optional OSINT tools, Ollama plus a vision
# model that fits this machine, then builds and installs the geohunt binary.
#
# usage: ./install.sh [--skip-tools] [--skip-model] [--skip-doctor]
set -eu

APP="geohunt"
REPO_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
OS=$(uname -s)
ARCH=$(uname -m)
GO_FALLBACK_VERSION="${GO_FALLBACK_VERSION:-1.24.6}"

SKIP_TOOLS=0
SKIP_MODEL=0
SKIP_DOCTOR=0
WITH_GEOCLIP=0
for arg in "$@"; do
	case "$arg" in
		--with-geoclip) WITH_GEOCLIP=1 ;;
		--skip-tools) SKIP_TOOLS=1 ;;
		--skip-model) SKIP_MODEL=1 ;;
		--skip-doctor) SKIP_DOCTOR=1 ;;
		-h|--help)
			printf 'usage: %s [--skip-tools] [--skip-model] [--skip-doctor] [--with-geoclip]\n' "$0"
			exit 0
			;;
		*)
			printf 'unknown option: %s\n' "$arg" >&2
			exit 2
			;;
	esac
done

say() { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mwarning:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }
have() { command -v "$1" >/dev/null 2>&1; }

case "$OS" in
	Darwin|Linux) ;;
	*) die "unsupported operating system: $OS (on Windows build with 'make cross' and run geohunt_windows_amd64.exe)" ;;
esac

case "$ARCH" in
	arm64|aarch64) GOARCH=arm64 ;;
	x86_64|amd64) GOARCH=amd64 ;;
	*) die "unsupported CPU architecture: $ARCH" ;;
esac

SUDO=""
if [ "$(id -u)" -ne 0 ] && have sudo; then
	SUDO="sudo"
fi

PKG="none"
if [ "$OS" = "Darwin" ]; then
	have brew && PKG=brew
elif have apt-get; then
	PKG=apt
elif have dnf; then
	PKG=dnf
elif have pacman; then
	PKG=pacman
fi

ensure_curl() {
	have curl && return 0
	if [ "$OS" = "Darwin" ]; then
		warn "curl is missing; it ships with macOS, check your PATH"
		return 1
	fi
	if [ "$PKG" = "apt" ]; then
		$SUDO apt-get update -y && $SUDO apt-get install -y curl
	elif [ "$PKG" = "dnf" ]; then
		$SUDO dnf install -y curl
	elif [ "$PKG" = "pacman" ]; then
		$SUDO pacman -S --noconfirm --needed curl
	fi
	have curl
}

ensure_brew() {
	have brew && return 0
	[ "$OS" = "Darwin" ] || return 1
	ensure_curl || return 1
	say "Homebrew not found; installing Homebrew (you may be asked for your password)"
	NONINTERACTIVE=1 /bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)" || return 1
	if [ -x /opt/homebrew/bin/brew ]; then eval "$(/opt/homebrew/bin/brew shellenv)"; fi
	if [ -x /usr/local/bin/brew ]; then eval "$(/usr/local/bin/brew shellenv)"; fi
	have brew
}

if [ "$OS" = "Darwin" ] && [ "$SKIP_TOOLS" -eq 0 ]; then
	ensure_brew || warn "Homebrew is unavailable; tools will be skipped"
	have brew && PKG=brew
fi

pkg_install() {
	# generic package names: ffmpeg exiftool tesseract yt-dlp vips
	case "$PKG" in
		brew)
			brew install "$@"
			;;
		apt)
			$SUDO apt-get update -y || true
			for pkg in "$@"; do
				case "$pkg" in
					exiftool) pkg=libimage-exiftool-perl ;;
					tesseract) pkg=tesseract-ocr ;;
					vips) pkg=libvips-tools ;;
					yt-dlp) pkg=yt-dlp ;;
				esac
				$SUDO apt-get install -y "$pkg" || warn "could not install $pkg"
			done
			;;
		dnf)
			for pkg in "$@"; do
				case "$pkg" in
					exiftool) pkg=perl-Image-ExifTool ;;
					vips) pkg=vips-tools ;;
				esac
				$SUDO dnf install -y "$pkg" || warn "could not install $pkg"
			done
			;;
		pacman)
			for pkg in "$@"; do
				case "$pkg" in
					exiftool) pkg=perl-image-exiftool ;;
					vips) pkg=libvips ;;
				esac
				$SUDO pacman -S --noconfirm --needed "$pkg" || warn "could not install $pkg"
			done
			;;
		*)
			warn "no supported package manager found; install these yourself: $*"
			;;
	esac
}

go_version_ok() {
	have go || return 1
	gv=$(go env GOVERSION 2>/dev/null || true)
	gv=${gv#go}
	[ -n "$gv" ] || return 1
	case "$gv" in
		devel*|*devel*) return 0 ;;
	esac
	printf '%s\n' "$gv" | awk -F. 'NF >= 2 { exit !($1 > 1 || ($1 == 1 && $2 >= 22)) }'
}

install_go_tarball() {
	ensure_curl || die "curl is required to download Go"
	say "Downloading Go $GO_FALLBACK_VERSION for $OS/$GOARCH"
	tmp=$(mktemp -d 2>/dev/null || mktemp -d -t geohunt)
	url="https://go.dev/dl/go${GO_FALLBACK_VERSION}.linux-${GOARCH}.tar.gz"
	[ "$OS" = "Darwin" ] && url="https://go.dev/dl/go${GO_FALLBACK_VERSION}.darwin-${GOARCH}.tar.gz"
	if [ "$(id -u)" -eq 0 ] || [ -w /usr/local ]; then
		go_root=/usr/local
		go_sudo=$SUDO
	else
		go_root="$HOME/.local"
		go_sudo=""
	fi
	$go_sudo mkdir -p "$go_root"
	$go_sudo rm -rf "$go_root/go"
	curl -fsSL "$url" -o "$tmp/go.tgz" &&
		$go_sudo tar -C "$go_root" -xzf "$tmp/go.tgz" || warn "Go download failed"
	rm -rf "$tmp"
	PATH="$go_root/go/bin:$PATH"
	export PATH
	have go
}

if ! go_version_ok; then
	say "Go 1.22+ not found; installing Go"
	if [ "$PKG" = "brew" ]; then
		brew install go || true
	elif [ "$PKG" = "apt" ]; then
		$SUDO apt-get update -y || true
		$SUDO apt-get install -y golang-go || true
	elif [ "$PKG" = "dnf" ]; then
		$SUDO dnf install -y golang || true
	elif [ "$PKG" = "pacman" ]; then
		$SUDO pacman -S --noconfirm --needed go || true
	fi
	go_version_ok || install_go_tarball || die "could not install Go 1.22+"
fi
say "Using $(go version)"

if [ "$SKIP_TOOLS" -eq 0 ]; then
	say "Installing optional tools (ffmpeg, exiftool, tesseract, yt-dlp, vips)"
	pkg_install ffmpeg exiftool tesseract yt-dlp vips || true

	if ! have ollama; then
		say "Installing Ollama"
		if [ "$PKG" = "brew" ]; then
			brew install ollama || warn "could not install Ollama with Homebrew"
		elif ensure_curl; then
			curl -fsSL https://ollama.com/install.sh | sh || warn "could not install Ollama"
		fi
	fi
fi

if have ollama && ! ollama list >/dev/null 2>&1; then
	say "Starting ollama serve in the background"
	nohup ollama serve >"${TMPDIR:-/tmp}/geohunt-ollama.log" 2>&1 &
	sleep 2
fi

if [ "$SKIP_MODEL" -eq 0 ] && have ollama; then
	RAM_GB=0
	if [ "$OS" = "Darwin" ]; then
		RAM_BYTES=$(sysctl -n hw.memsize 2>/dev/null || echo 0)
		RAM_GB=$((RAM_BYTES / 1024 / 1024 / 1024))
	else
		RAM_KB=$(awk '/MemTotal/ {print $2}' /proc/meminfo 2>/dev/null || echo 0)
		RAM_GB=$((RAM_KB / 1024 / 1024))
	fi
	if [ "$RAM_GB" -ge 16 ]; then
		MODEL="qwen2.5vl:7b"
	else
		MODEL="moondream"
	fi
	say "Detected ${RAM_GB} GB RAM; pulling vision model $MODEL"
	ollama pull "$MODEL" || warn "could not pull $MODEL; run 'ollama pull $MODEL' later"
fi

if [ "$WITH_GEOCLIP" -eq 1 ]; then
	say "Installing GeoCLIP (PyTorch and model weights: several GB)"
	if ! have python3; then
		pkg_install python3 || pkg_install python || true
	fi
	if have python3; then
		python3 -m pip install --user --upgrade geoclip ||
			warn "could not install geoclip; try: python3 -m venv ~/.geohunt-venv && ~/.geohunt-venv/bin/pip install geoclip"
	else
		warn "python3 is missing; install it and run: python3 -m pip install geoclip"
	fi
fi

say "Building geohunt"
if (
	cd "$REPO_DIR"
	CGO_ENABLED=1 go build -tags gui -trimpath -ldflags="-s -w" -o "$APP" .
) 2>/dev/null; then
	NATIVE_GUI=1
	say "Built with the native desktop app (geohunt gui)"
else
	NATIVE_GUI=0
	warn "native GUI build failed (missing C toolchain or graphics headers); building the CLI/TUI only"
	if [ "$OS" = "Linux" ]; then
		warn "for the desktop app install: libgl1-mesa-dev xorg-dev (Debian/Ubuntu)"
	fi
	(
		cd "$REPO_DIR"
		CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$APP" .
	) || die "go build failed"
fi

if [ -w /usr/local/bin ] || [ "$(id -u)" -eq 0 ]; then
	BIN_DIR=/usr/local/bin
else
	BIN_DIR="$HOME/.local/bin"
fi
$SUDO mkdir -p "$BIN_DIR" 2>/dev/null || mkdir -p "$BIN_DIR"
$SUDO install -m 0755 "$REPO_DIR/$APP" "$BIN_DIR/$APP" 2>/dev/null ||
	install -m 0755 "$REPO_DIR/$APP" "$BIN_DIR/$APP"

case ":$PATH:" in
	*":$BIN_DIR:"*) ;;
	*)
		for rc in "$HOME/.zshrc" "$HOME/.bashrc" "$HOME/.profile"; do
			[ -f "$rc" ] || continue
			grep -q 'geohunt' "$rc" 2>/dev/null && continue
			printf '\n# geohunt\nexport PATH="%s:$PATH"\n' "$BIN_DIR" >>"$rc"
			say "Added $BIN_DIR to PATH in $rc"
		done
		PATH="$BIN_DIR:$PATH"
		export PATH
		;;
esac

say "Installed $BIN_DIR/$APP"

if [ "$NATIVE_GUI" -eq 1 ] && [ "$OS" = "Darwin" ]; then
	APP_DIR="$HOME/Applications"
	if [ -w /Applications ]; then
		APP_DIR="/Applications"
	fi
	mkdir -p "$APP_DIR"
	bundle_tmp=$(mktemp -d 2>/dev/null || mktemp -d -t geohunt)
	bundle="$bundle_tmp/geohunt.app"
	mkdir -p "$bundle/Contents/MacOS" "$bundle/Contents/Resources"
	cp "$REPO_DIR/$APP" "$bundle/Contents/MacOS/geohunt"
	if [ -f "$REPO_DIR/assets/geohunt.icns" ]; then
		cp "$REPO_DIR/assets/geohunt.icns" "$bundle/Contents/Resources/geohunt.icns"
	fi
	if [ -f "$REPO_DIR/assets/Info.plist" ]; then
		sed 's/@VERSION@/dev/' "$REPO_DIR/assets/Info.plist" >"$bundle/Contents/Info.plist"
	fi
	rm -rf "$APP_DIR/geohunt.app"
	cp -R "$bundle" "$APP_DIR/geohunt.app"
	rm -rf "$bundle_tmp"
	say "Installed the desktop app: $APP_DIR/geohunt.app"
fi

if [ "$NATIVE_GUI" -eq 1 ] && [ "$OS" = "Linux" ]; then
	if [ "$(id -u)" -eq 0 ] || [ -w /usr/local/share ]; then
		apps_dir=/usr/local/share/applications
		icons_dir=/usr/local/share/icons/hicolor/512x512/apps
		$SUDO mkdir -p "$apps_dir" "$icons_dir"
		$SUDO cp "$REPO_DIR/assets/geohunt.desktop" "$apps_dir/geohunt.desktop"
		$SUDO cp "$REPO_DIR/assets/geohunt.png" "$icons_dir/geohunt.png"
	else
		apps_dir="$HOME/.local/share/applications"
		icons_dir="$HOME/.local/share/icons/hicolor/512x512/apps"
		mkdir -p "$apps_dir" "$icons_dir"
		cp "$REPO_DIR/assets/geohunt.desktop" "$apps_dir/geohunt.desktop"
		cp "$REPO_DIR/assets/geohunt.png" "$icons_dir/geohunt.png"
	fi
	say "Installed the desktop entry (geohunt gui)"
fi

if [ "$SKIP_DOCTOR" -eq 0 ]; then
	say "Running geohunt doctor"
	"$BIN_DIR/$APP" doctor || warn "doctor reported a problem; run 'geohunt doctor' for details"
fi

say "Done. Try: geohunt            (interactive TUI)"
say "           geohunt scan photo.jpg --open"
