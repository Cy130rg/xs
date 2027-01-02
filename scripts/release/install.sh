#!/bin/sh
set -eu

TMP_STAGE=""
TMP_CURRENT=""
TMP_DOCS=""
TMP_BIN=""
TMP_FILE=""

cleanup() {
	if [ -n "$TMP_STAGE" ] && [ -e "$TMP_STAGE" ]; then
		rm -rf "$TMP_STAGE"
	fi
	if [ -n "$TMP_CURRENT" ] && { [ -e "$TMP_CURRENT" ] || [ -L "$TMP_CURRENT" ]; }; then
		rm -f "$TMP_CURRENT"
	fi
	if [ -n "$TMP_DOCS" ] && { [ -e "$TMP_DOCS" ] || [ -L "$TMP_DOCS" ]; }; then
		rm -f "$TMP_DOCS"
	fi
	if [ -n "$TMP_BIN" ] && { [ -e "$TMP_BIN" ] || [ -L "$TMP_BIN" ]; }; then
		rm -f "$TMP_BIN"
	fi
	if [ -n "$TMP_FILE" ] && { [ -e "$TMP_FILE" ] || [ -L "$TMP_FILE" ]; }; then
		rm -f "$TMP_FILE"
	fi
}
trap cleanup EXIT

usage() {
	cat >&2 <<EOF
Usage: install.sh
       install.sh --use VERSION
EOF
}

if [ "$(id -u)" -eq 0 ]; then
	printf 'install.sh: refusing to run as root; install xs as your regular user\n' >&2
	exit 1
fi

if [ -z "${HOME:-}" ]; then
	printf 'install.sh: HOME is not set\n' >&2
	exit 1
fi

HOME_DIR="${HOME%/}"
case "$HOME_DIR" in
	"") HOME_DIR="/" ;;
esac

LIB_DIR="$HOME_DIR/.local/lib/xs"
BIN_DIR="$HOME_DIR/.local/bin"
CURRENT_LINK="$LIB_DIR/current"
DOCS_LINK="$LIB_DIR/docs"
BIN_LINK="$BIN_DIR/xs"

is_valid_uint() {
	case "$1" in
		0) return 0 ;;
		[1-9]*)
			rest="$1"
			while [ -n "$rest" ]; do
				case "$rest" in
					[0-9]*) rest="${rest#?}" ;;
					*) return 1 ;;
				esac
			done
			return 0
			;;
		*) return 1 ;;
	esac
}

is_valid_version() {
	case "$1" in
		v*.*.*) ;;
		*) return 1 ;;
	esac
	body="${1#v}"
	major="${body%%.*}"
	rem="${body#*.}"
	case "$rem" in
		*.*) ;;
		*) return 1 ;;
	esac
	minor="${rem%%.*}"
	patch="${rem#*.}"
	case "$patch" in
		*.*) return 1 ;;
	esac
	is_valid_uint "$major" && is_valid_uint "$minor" && is_valid_uint "$patch"
}

check_links() {
	if [ -L "$BIN_LINK" ]; then
		target=$(readlink "$BIN_LINK")
		case "$target" in
			"$LIB_DIR/current/xs"|"../lib/xs/current/xs") ;;
			*)
				printf 'install.sh: refusing to replace %s: symlink points to %s, not xs\n' "$BIN_LINK" "$target" >&2
				return 1
				;;
		esac
	elif [ -e "$BIN_LINK" ]; then
		printf 'install.sh: refusing to replace %s: not an xs-managed link\n' "$BIN_LINK" >&2
		return 1
	fi

	if [ -e "$CURRENT_LINK" ] && [ ! -L "$CURRENT_LINK" ]; then
		printf 'install.sh: refusing to replace %s: not a symlink\n' "$CURRENT_LINK" >&2
		return 1
	fi

	if [ -L "$DOCS_LINK" ]; then
		target=$(readlink "$DOCS_LINK")
		case "$target" in
			"current/docs") ;;
			*)
				printf 'install.sh: refusing to replace %s: symlink points to %s, not current/docs\n' "$DOCS_LINK" "$target" >&2
				return 1
				;;
		esac
	elif [ -e "$DOCS_LINK" ]; then
		printf 'install.sh: refusing to replace %s: not an xs-managed link\n' "$DOCS_LINK" >&2
		return 1
	fi
	return 0
}

check_darwin_arch() {
	arch=$(uname -m)
	if [ "$arch" = "arm64" ]; then
		return 0
	fi
	arm64_opt=""
	if command -v sysctl >/dev/null 2>&1; then
		arm64_opt=$(sysctl -n hw.optional.arm64 2>/dev/null || true)
	fi
	if [ "$arm64_opt" = "1" ]; then
		return 0
	fi
	printf 'This download is for Macs with Apple silicon (M1 or later); on an Intel Mac you can build xs from the source (not tested), see the README.\n' >&2
	return 1
}

replace_link() {
	tmp="$1"
	link="$2"
	expected="$3"

	if [ "$OS" != "Darwin" ]; then
		mv -T "$tmp" "$link"
		return 0
	fi

	if ! mv -h "$tmp" "$link" 2>/dev/null; then
		if [ ! -L "$tmp" ]; then
			printf 'install.sh: temporary link %s missing while updating %s\n' "$tmp" "$link" >&2
			return 1
		fi
		if [ -L "$link" ]; then
			rm -f "$link"
		elif [ -e "$link" ]; then
			printf 'install.sh: refusing to replace %s: not a symlink\n' "$link" >&2
			return 1
		fi
		if [ -L "$link" ] || [ -e "$link" ]; then
			printf 'install.sh: refusing to replace %s: still exists\n' "$link" >&2
			return 1
		fi
		mv "$tmp" "$link"
	fi

	if [ ! -L "$link" ]; then
		printf 'install.sh: %s is not a symlink after update\n' "$link" >&2
		return 1
	fi
	actual=$(readlink "$link")
	if [ "$actual" != "$expected" ]; then
		printf 'install.sh: %s points to %s, expected %s\n' "$link" "$actual" "$expected" >&2
		return 1
	fi
	if [ -L "$tmp" ] || [ -e "$tmp" ]; then
		printf 'install.sh: failed to replace %s\n' "$link" >&2
		return 1
	fi
}

switch_links() {
	ver="$1"

	TMP_CURRENT="$LIB_DIR/.current-tmp-$$"
	rm -f "$TMP_CURRENT"
	ln -s "$ver" "$TMP_CURRENT"
	replace_link "$TMP_CURRENT" "$CURRENT_LINK" "$ver"
	TMP_CURRENT=""

	if [ -d "$LIB_DIR/$ver/docs" ] && [ ! -L "$LIB_DIR/$ver/docs" ]; then
		TMP_DOCS="$LIB_DIR/.docs-tmp-$$"
		rm -f "$TMP_DOCS"
		ln -s "current/docs" "$TMP_DOCS"
		replace_link "$TMP_DOCS" "$DOCS_LINK" "current/docs"
		TMP_DOCS=""
	elif [ -L "$DOCS_LINK" ]; then
		rm -f "$DOCS_LINK"
	fi

	TMP_BIN="$BIN_DIR/.xs-tmp-$$"
	rm -f "$TMP_BIN"
	ln -s "../lib/xs/current/xs" "$TMP_BIN"
	replace_link "$TMP_BIN" "$BIN_LINK" "../lib/xs/current/xs"
	TMP_BIN=""
}

print_path_notice() {
	case ":${PATH:-}:" in
		*":$BIN_DIR:"*|*":$BIN_DIR/:"*) ;;
		*)
			printf '%s is not in PATH; shell startup files were not changed.\n' "$BIN_DIR"
			printf 'To run xs by name, add it yourself: export PATH="$HOME/.local/bin:$PATH"\n'
			;;
	esac
}

print_next_steps() {
	cat <<'EOF'

Two steps are left:
1. Keep private folders out, one at a time: ~/.local/bin/xs leave-out FOLDER
2. Start collecting: ~/.local/bin/xs setup
   It asks before it copies anything, and Enter means yes. The person answers,
   in a terminal window of its own (with ! in an AI session it does not work).
   At the end it asks whether to tell your AI about xs; without that, your AI
   won't know that it can search.
If you are an AI doing this for someone: ask them about 1, and leave 2 to them.
EOF
}

copy_file_atomic() {
	src="$1"
	dst="$2"
	mode="$3"
	TMP_FILE="${dst}.tmp-$$"
	rm -f "$TMP_FILE"
	cp "$src" "$TMP_FILE"
	chmod "$mode" "$TMP_FILE"
	mv -f "$TMP_FILE" "$dst"
	TMP_FILE=""
}

MODE="install"
TARGET_VERSION=""

if [ "$#" -eq 0 ]; then
	MODE="install"
elif [ "$#" -eq 1 ] && { [ "$1" = "-h" ] || [ "$1" = "--help" ]; }; then
	usage
	exit 0
elif [ "$#" -eq 2 ] && [ "$1" = "--use" ]; then
	MODE="use"
	TARGET_VERSION="$2"
else
	usage
	exit 2
fi

OS=$(uname -s)
if [ "$OS" = "Darwin" ]; then
	check_darwin_arch || exit 1
fi

if [ "$MODE" = "use" ]; then
	if ! is_valid_version "$TARGET_VERSION"; then
		printf 'install.sh: invalid version %s (expected vX.Y.Z)\n' "$TARGET_VERSION" >&2
		exit 1
	fi
	if [ ! -f "$LIB_DIR/$TARGET_VERSION/xs" ] || [ -L "$LIB_DIR/$TARGET_VERSION/xs" ] || [ ! -x "$LIB_DIR/$TARGET_VERSION/xs" ]; then
		printf 'install.sh: version %s is not installed\n' "$TARGET_VERSION" >&2
		exit 1
	fi
	check_links || exit 1
	mkdir -p "$BIN_DIR"
	switch_links "$TARGET_VERSION"
	printf 'xs is now using %s\n' "$TARGET_VERSION"
	print_path_notice
	exit 0
fi

SRC_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
if [ ! -f "$SRC_DIR/xs" ] || [ -L "$SRC_DIR/xs" ]; then
	printf 'install.sh: missing xs binary in %s\n' "$SRC_DIR" >&2
	exit 1
fi
if [ ! -x "$SRC_DIR/xs" ]; then
	printf 'install.sh: %s/xs is not executable\n' "$SRC_DIR" >&2
	exit 1
fi
if [ ! -f "$SRC_DIR/install.sh" ] || [ -L "$SRC_DIR/install.sh" ]; then
	printf 'install.sh: missing install.sh in %s\n' "$SRC_DIR" >&2
	exit 1
fi

VERSION=""
VERSION_OUT=$("$SRC_DIR/xs" version)
OLD_IFS="$IFS"
IFS='
'
for line in $VERSION_OUT; do
	case "$line" in
		"xs "*) VERSION="${line#xs }" ;;
	esac
done
IFS="$OLD_IFS"

if ! is_valid_version "$VERSION"; then
	printf 'install.sh: could not determine a valid vX.Y.Z version from %s/xs (got %s)\n' "$SRC_DIR" "$VERSION" >&2
	exit 1
fi

check_links || exit 1

HAS_DOCS=0
if [ -d "$SRC_DIR/docs" ] && [ ! -L "$SRC_DIR/docs" ]; then
	for src_doc in "$SRC_DIR/docs"/*; do
		if [ -f "$src_doc" ] && [ ! -L "$src_doc" ]; then
			HAS_DOCS=1
			break
		fi
	done
fi

FIRST_INSTALL=0
if [ ! -L "$CURRENT_LINK" ]; then
	FIRST_INSTALL=1
fi

mkdir -p "$LIB_DIR" "$BIN_DIR"
VERSION_DIR="$LIB_DIR/$VERSION"

if [ -e "$VERSION_DIR" ] || [ -L "$VERSION_DIR" ]; then
	if [ ! -d "$VERSION_DIR" ] || [ -L "$VERSION_DIR" ]; then
		printf 'install.sh: refusing to install into %s: not a regular directory\n' "$VERSION_DIR" >&2
		exit 1
	fi
	if [ "$HAS_DOCS" -eq 1 ] && { [ -e "$VERSION_DIR/docs" ] || [ -L "$VERSION_DIR/docs" ]; }; then
		if [ ! -d "$VERSION_DIR/docs" ] || [ -L "$VERSION_DIR/docs" ]; then
			printf 'install.sh: refusing to install into %s: not a regular directory\n' "$VERSION_DIR/docs" >&2
			exit 1
		fi
	fi
	copy_file_atomic "$SRC_DIR/xs" "$VERSION_DIR/xs" 0755
	copy_file_atomic "$SRC_DIR/install.sh" "$VERSION_DIR/install.sh" 0755
	for page in README.md LICENSE NOTICE THIRD_PARTY_LICENSES; do
		if [ -f "$SRC_DIR/$page" ] && [ ! -L "$SRC_DIR/$page" ]; then
			copy_file_atomic "$SRC_DIR/$page" "$VERSION_DIR/$page" 0644
		fi
	done
	if [ "$HAS_DOCS" -eq 1 ]; then
		if [ ! -d "$VERSION_DIR/docs" ]; then
			mkdir "$VERSION_DIR/docs"
		fi
		chmod 0755 "$VERSION_DIR/docs"
		for src_doc in "$SRC_DIR/docs"/*; do
			if [ -f "$src_doc" ] && [ ! -L "$src_doc" ]; then
				base=$(basename -- "$src_doc")
				copy_file_atomic "$src_doc" "$VERSION_DIR/docs/$base" 0644
			fi
		done
	fi
else
	TMP_STAGE="$LIB_DIR/.stage-$VERSION-$$"
	rm -rf "$TMP_STAGE"
	mkdir "$TMP_STAGE"
	cp "$SRC_DIR/xs" "$TMP_STAGE/xs"
	chmod 0755 "$TMP_STAGE/xs"
	cp "$SRC_DIR/install.sh" "$TMP_STAGE/install.sh"
	chmod 0755 "$TMP_STAGE/install.sh"
	for page in README.md LICENSE NOTICE THIRD_PARTY_LICENSES; do
		if [ -f "$SRC_DIR/$page" ] && [ ! -L "$SRC_DIR/$page" ]; then
			cp "$SRC_DIR/$page" "$TMP_STAGE/$page"
			chmod 0644 "$TMP_STAGE/$page"
		fi
	done
	if [ "$HAS_DOCS" -eq 1 ]; then
		mkdir "$TMP_STAGE/docs"
		for src_doc in "$SRC_DIR/docs"/*; do
			if [ -f "$src_doc" ] && [ ! -L "$src_doc" ]; then
				base=$(basename -- "$src_doc")
				cp "$src_doc" "$TMP_STAGE/docs/$base"
				chmod 0644 "$TMP_STAGE/docs/$base"
			fi
		done
		chmod 0755 "$TMP_STAGE/docs"
	fi
	chmod 0755 "$TMP_STAGE"
	if [ "$OS" = "Darwin" ]; then
		if [ -e "$VERSION_DIR" ] || [ -L "$VERSION_DIR" ]; then
			printf 'install.sh: refusing to install into %s: already exists\n' "$VERSION_DIR" >&2
			exit 1
		fi
		mv "$TMP_STAGE" "$VERSION_DIR"
	else
		mv -T "$TMP_STAGE" "$VERSION_DIR"
	fi
	TMP_STAGE=""
fi

switch_links "$VERSION"
printf 'Installed xs %s to %s\n' "$VERSION" "$VERSION_DIR"
print_path_notice
if [ "$FIRST_INSTALL" -eq 1 ]; then
	print_next_steps
fi
