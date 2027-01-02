#!/bin/sh
# Installs Colony, or a newer Colony, into ~/.local/bin and nothing else:
#   curl -fsSL https://raw.githubusercontent.com/puffin-ai/puffin-colony/main/install.sh | sh
set -eu

say() { printf '%s\n' "$*"; }
stop() { say "$*" >&2; exit 1; }

main() {
	from=${COLONY_FROM:-https://github.com/puffin-ai/puffin-colony/releases/latest/download}
	case $(uname -s) in
	Darwin) system=darwin ;;
	Linux) system=linux ;;
	*) stop "Colony runs on macOS and Linux, and on Windows inside WSL." ;;
	esac
	case $(uname -m) in
	arm64 | aarch64) chip=arm64 ;;
	x86_64 | amd64) chip=amd64 ;;
	*) stop "There is no ready Colony for $(uname -m). With Go: clone https://github.com/puffin-ai/puffin-colony and run go build -o colony . there" ;;
	esac
	name=colony-$system-$chip bin=$HOME/.local/bin

	new=$(mktemp -d)
	trap 'rm -rf "$new"' EXIT
	curl -fsSL -o "$new/$name" "$from/$name" || stop "Could not get $from/$name"
	curl -fsSL -o "$new/checksums.txt" "$from/checksums.txt" || stop "Could not get $from/checksums.txt"
	if command -v sha256sum >/dev/null; then sum=$(sha256sum "$new/$name"); else sum=$(shasum -a 256 "$new/$name"); fi
	grep -qxF "${sum%% *}  $name" "$new/checksums.txt" || stop "The download is not what was released (sha256), so nothing was installed."

	chmod 755 "$new/$name"
	mkdir -p "$bin"
	mv "$new/$name" "$bin/.colony.new" && mv "$bin/.colony.new" "$bin/colony" # in one step, also while an old one runs
	say "Installed $("$bin/colony" version) in $bin."
	case ":$PATH:" in
	*":$bin:"*) say "Go to the folder of a project and type: colony" ;;
	*)
		case ${SHELL:-} in */zsh) rc=.zshrc ;; */bash) rc=.bashrc ;; *) rc=.profile ;; esac
		say "Your shell does not look there yet. Add it, then open a new terminal and type colony in a project:"
		say "    echo 'export PATH=\"\$HOME/.local/bin:\$PATH\"' >> ~/$rc"
		;;
	esac
}

main # at the end, so that half a download does nothing
