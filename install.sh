#!/bin/sh
# Babel-Compiler one-line installer for macOS and Linux (POSIX sh).
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.sh | sh -s -- --version v2.2.0
#   curl -fsSL https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.sh | sh -s -- --uninstall

set -eu

REPO="${BABEL_REPO:-XavierJu007/Babel-Compiler}"
VERSION="${BABEL_VERSION:-}"
BIN_DIR="${BABEL_BIN_DIR:-}"
DOWNLOAD_BASE="${BABEL_DOWNLOAD_BASE:-}"
UNINSTALL=0
QUIET=0
NO_COLOR_FLAG=0

TMP_DIR=""
STAGED_BIN=""

cleanup() {
  if [ -n "$STAGED_BIN" ] && [ -e "$STAGED_BIN" ]; then
    rm -f "$STAGED_BIN" 2>/dev/null || true
  fi
  if [ -n "$TMP_DIR" ] && [ -d "$TMP_DIR" ]; then
    rm -rf "$TMP_DIR" 2>/dev/null || true
  fi
}

trap cleanup EXIT
trap 'trap - EXIT; cleanup; exit 130' INT
trap 'trap - EXIT; cleanup; exit 143' TERM

usage() {
  cat <<'EOF'
Babel-Compiler installer (macOS / Linux)

Usage:
  install.sh [options]

Options:
  --version <vX.Y.Z>   Install a specific release version (default: latest)
  --bin-dir <dir>      Target install directory (default: $HOME/.local/bin)
  --uninstall          Remove the installed babel binary from --bin-dir
  --quiet, -q          Suppress informational output (errors still print)
  --no-color           Disable ANSI colors
  -h, --help           Show this help message

Environment variables:
  BABEL_VERSION        Same as --version
  BABEL_BIN_DIR        Same as --bin-dir
  BABEL_REPO           GitHub repo (default: XavierJu007/Babel-Compiler)
  BABEL_DOWNLOAD_BASE  Override release base URL (mirrors or local testing)
  NO_COLOR             Disable ANSI colors when set
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --uninstall)
      UNINSTALL=1
      shift
      ;;
    --version)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then
        printf 'Error: --version requires a value (e.g. v2.2.0)\n' >&2
        exit 1
      fi
      VERSION="$2"
      shift 2
      ;;
    --version=*)
      VERSION="${1#--version=}"
      if [ -z "$VERSION" ]; then
        printf 'Error: --version requires a non-empty value\n' >&2
        exit 1
      fi
      shift
      ;;
    --bin-dir)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then
        printf 'Error: --bin-dir requires a directory path\n' >&2
        exit 1
      fi
      BIN_DIR="$2"
      shift 2
      ;;
    --bin-dir=*)
      BIN_DIR="${1#--bin-dir=}"
      if [ -z "$BIN_DIR" ]; then
        printf 'Error: --bin-dir requires a non-empty path\n' >&2
        exit 1
      fi
      shift
      ;;
    --quiet|-q)
      QUIET=1
      shift
      ;;
    --no-color)
      NO_COLOR_FLAG=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      printf 'Error: unknown option: %s\n' "$1" >&2
      printf 'Run with --help for usage.\n' >&2
      exit 1
      ;;
  esac
done

# Color setup (honors --no-color, NO_COLOR, non-TTY, and TERM=dumb)
C_RESET=""
C_BOLD=""
C_DIM=""
C_GREEN=""
C_YELLOW=""
C_RED=""
C_CYAN=""
if [ "$NO_COLOR_FLAG" -eq 0 ] && [ -z "${NO_COLOR:-}" ] && [ -t 1 ] && [ "${TERM:-}" != "dumb" ]; then
  C_RESET="$(printf '\033[0m')"
  C_BOLD="$(printf '\033[1m')"
  C_DIM="$(printf '\033[2m')"
  C_GREEN="$(printf '\033[32m')"
  C_YELLOW="$(printf '\033[33m')"
  C_RED="$(printf '\033[31m')"
  C_CYAN="$(printf '\033[36m')"
fi

info() {
  if [ "$QUIET" -eq 0 ]; then
    printf '%s\n' "$*"
  fi
}

step() {
  if [ "$QUIET" -eq 0 ]; then
    printf '%s==>%s %s\n' "$C_CYAN" "$C_RESET" "$*"
  fi
}

ok() {
  if [ "$QUIET" -eq 0 ]; then
    printf '%s✓%s %s\n' "$C_GREEN" "$C_RESET" "$*"
  fi
}

warn() {
  printf '%sWarning:%s %s\n' "$C_YELLOW" "$C_RESET" "$*" >&2
}

die() {
  printf '%sError:%s %s\n' "$C_RED" "$C_RESET" "$*" >&2
  exit 1
}

if [ -z "$BIN_DIR" ]; then
  if [ -z "${HOME:-}" ]; then
    die "HOME is not set; specify --bin-dir or BABEL_BIN_DIR."
  fi
  BIN_DIR="${HOME%/}/.local/bin"
fi
BIN_DIR="${BIN_DIR%/}"
if [ -z "$BIN_DIR" ]; then
  BIN_DIR="/"
fi

# Handle --uninstall without requiring network access
if [ "$UNINSTALL" -eq 1 ]; then
  TARGET_BIN="${BIN_DIR}/babel"
  if [ -d "$TARGET_BIN" ]; then
    die "Refusing to remove directory: ${TARGET_BIN}"
  fi
  if [ -e "$TARGET_BIN" ] || [ -L "$TARGET_BIN" ]; then
    rm -f "$TARGET_BIN"
    ok "Removed ${TARGET_BIN}"
  else
    info "Babel binary not found at ${TARGET_BIN} (nothing to remove)."
  fi
  info ""
  info "Next steps (optional cleanup):"
  info "  - If you wired coding agents or OS services, run 'babel uninstall' / 'babel service uninstall' before deleting the binary, or check ~/.claude/settings.json and ~/.codex/config.toml."
  info "  - Config & runtime data were preserved at ~/.babel_config.json and ~/.babel_runtime/ (remove manually if no longer needed)."
  exit 0
fi

# Validate repository name (owner/repo)
if ! printf '%s\n' "$REPO" | grep -Eq '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$'; then
  die "Invalid BABEL_REPO '${REPO}'; expected 'owner/repo'."
fi
case "$REPO" in
  *..*) die "Invalid BABEL_REPO '${REPO}'; '..' is not allowed." ;;
esac

is_valid_tag() {
  printf '%s\n' "$1" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$'
}

# Detect HTTP downloader
DOWNLOADER=""
if command -v curl >/dev/null 2>&1; then
  DOWNLOADER="curl"
elif command -v wget >/dev/null 2>&1; then
  DOWNLOADER="wget"
else
  die "Neither curl nor wget is installed. Please install one and retry."
fi

# Detect OS and CPU architecture
RAW_OS="$(uname -s 2>/dev/null || echo unknown)"
case "$RAW_OS" in
  Darwin)
    OS="macos"
    ;;
  Linux)
    OS="linux"
    ;;
  MINGW*|MSYS*|CYGWIN*)
    die "Detected Windows shell (${RAW_OS}). Please use install.ps1 in PowerShell: irm https://raw.githubusercontent.com/${REPO}/main/install.ps1 | iex"
    ;;
  *)
    die "Unsupported OS: ${RAW_OS} (supported: macOS, Linux)."
    ;;
esac

RAW_ARCH="$(uname -m 2>/dev/null || echo unknown)"
case "$RAW_ARCH" in
  arm64|aarch64)
    ARCH="arm64"
    ;;
  x86_64|amd64)
    ARCH="amd64"
    ;;
  *)
    die "Unsupported architecture: ${RAW_ARCH} (supported: arm64, amd64)."
    ;;
esac

# Build base URL
DOWNLOAD_BASE="${DOWNLOAD_BASE%/}"
if [ -n "$DOWNLOAD_BASE" ]; then
  BASE_URL="$DOWNLOAD_BASE"
else
  BASE_URL="https://github.com/${REPO}"
fi

download_file() {
  _df_url="$1"
  _df_out="$2"
  if [ "$DOWNLOADER" = "curl" ]; then
    curl -fsSL --connect-timeout 15 --max-time 120 -o "$_df_out" "$_df_url"
  else
    wget -q --timeout=15 --tries=2 -O "$_df_out" "$_df_url"
  fi
}

extract_tag_from_url() {
  _et_url="$1"
  _et_url="${_et_url%%\?*}"
  _et_url="${_et_url%%#*}"
  _et_url="${_et_url%/}"
  case "$_et_url" in
    */tag/*)
      printf '%s\n' "${_et_url##*/}"
      ;;
    *)
      printf '\n'
      ;;
  esac
}

resolve_latest_tag() {
  _rlt_latest_url="${BASE_URL}/releases/latest"
  _rlt_tag=""

  # 1. Rate-limit-proof resolution via /releases/latest HTTP redirect
  if [ "$DOWNLOADER" = "curl" ]; then
    _rlt_effective="$(curl -fsSL --connect-timeout 15 --max-time 120 -o /dev/null -w '%{url_effective}' "$_rlt_latest_url" 2>/dev/null || true)"
    _rlt_tag="$(extract_tag_from_url "$_rlt_effective")"
  else
    _rlt_headers="$(wget -qS --timeout=15 --tries=2 -O /dev/null "$_rlt_latest_url" 2>&1 || true)"
    _rlt_loc="$(printf '%s\n' "$_rlt_headers" | awk '
      /^[[:space:]]*[Ll][Oo][Cc][Aa][Tt][Ii][Oo][Nn]:/ {
        sub(/\r$/, "")
        sub(/^[[:space:]]*[Ll][Oo][Cc][Aa][Tt][Ii][Oo][Nn]:[[:space:]]*/, "")
        loc = $0
      }
      END { print loc }
    ')"
    _rlt_tag="$(extract_tag_from_url "$_rlt_loc")"
  fi

  if [ -n "$_rlt_tag" ] && is_valid_tag "$_rlt_tag"; then
    printf '%s\n' "$_rlt_tag"
    return 0
  fi

  # 2. Fallback to GitHub Releases API only when not using a custom download base
  if [ -z "$DOWNLOAD_BASE" ]; then
    _rlt_api_url="https://api.github.com/repos/${REPO}/releases/latest"
    if [ "$DOWNLOADER" = "curl" ]; then
      _rlt_json="$(curl -fsSL --connect-timeout 15 --max-time 120 -H 'Accept: application/vnd.github+json' "$_rlt_api_url" 2>/dev/null || true)"
    else
      _rlt_json="$(wget -q --timeout=15 --tries=2 -O - --header='Accept: application/vnd.github+json' "$_rlt_api_url" 2>/dev/null || true)"
    fi
    _rlt_tag="$(printf '%s\n' "$_rlt_json" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
    if [ -n "$_rlt_tag" ] && is_valid_tag "$_rlt_tag"; then
      printf '%s\n' "$_rlt_tag"
      return 0
    fi
  fi

  return 1
}

compute_sha256() {
  _cs_file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$_cs_file" | awk '{print $1}' | tr 'A-F' 'a-f'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$_cs_file" | awk '{print $1}' | tr 'A-F' 'a-f'
  elif command -v openssl >/dev/null 2>&1; then
    openssl dgst -sha256 "$_cs_file" | awk '{print $NF}' | tr 'A-F' 'a-f'
  else
    die "No SHA256 tool found (need sha256sum, shasum, or openssl)."
  fi
}

canon_dir() {
  _cd_dir="$1"
  if [ -d "$_cd_dir" ]; then
    (cd "$_cd_dir" 2>/dev/null && pwd -P) || printf '%s\n' "${_cd_dir%/}"
  else
    printf '%s\n' "${_cd_dir%/}"
  fi
}

resolve_file_canon() {
  _rfc_path="$1"
  _rfc_depth=0
  while [ -L "$_rfc_path" ] && [ "$_rfc_depth" -lt 16 ] && command -v readlink >/dev/null 2>&1; do
    _rfc_target="$(readlink "$_rfc_path" 2>/dev/null || true)"
    if [ -z "$_rfc_target" ]; then
      break
    fi
    case "$_rfc_target" in
      /*)
        _rfc_path="$_rfc_target"
        ;;
      *)
        _rfc_dir="$(dirname "$_rfc_path")"
        _rfc_path="${_rfc_dir%/}/${_rfc_target}"
        ;;
    esac
    _rfc_depth=$((_rfc_depth + 1))
  done
  _rfc_dir="$(canon_dir "$(dirname "$_rfc_path")")"
  _rfc_base="$(basename "$_rfc_path")"
  if [ "$_rfc_dir" = "/" ]; then
    printf '/%s\n' "$_rfc_base"
  else
    printf '%s/%s\n' "$_rfc_dir" "$_rfc_base"
  fi
}

quote_sh_single() {
  _qs_val="$1"
  _qs_sq="'"
  printf "'"
  while :; do
    case "$_qs_val" in
      *"$_qs_sq"*)
        printf '%s' "${_qs_val%%$_qs_sq*}"
        printf '%s' "'\\''"
        _qs_val="${_qs_val#*$_qs_sq}"
        ;;
      *)
        printf '%s' "$_qs_val"
        printf "'"
        break
        ;;
    esac
  done
}

quote_fish_single() {
  printf "'%s'" "$(printf '%s\n' "$1" | sed -e 's/\\/\\\\/g' -e "s/'/\\\\'/g")"
}

# Resolve target version
if [ -n "$VERSION" ]; then
  case "$VERSION" in
    v*) TAG="$VERSION" ;;
    *)  TAG="v${VERSION}" ;;
  esac
  if ! is_valid_tag "$TAG"; then
    die "Invalid version '${VERSION}'; expected format vX.Y.Z (e.g. v2.2.0)."
  fi
else
  step "Resolving latest Babel release..."
  if ! TAG="$(resolve_latest_tag)"; then
    die "Failed to resolve latest release tag from ${BASE_URL}/releases/latest. You can specify --version vX.Y.Z (or BABEL_VERSION)."
  fi
fi

ASSET="babel_${TAG}_${OS}_${ARCH}.tar.gz"
ASSET_URL="${BASE_URL}/releases/download/${TAG}/${ASSET}"
SUMS_URL="${BASE_URL}/releases/download/${TAG}/SHA256SUMS"

TMP_DIR="$(mktemp -d 2>/dev/null || mktemp -d -t babel-install)"

step "Downloading Babel ${TAG} (${OS}/${ARCH})..."
if ! download_file "$ASSET_URL" "${TMP_DIR}/${ASSET}"; then
  die "Failed to download ${ASSET_URL}"
fi
if ! download_file "$SUMS_URL" "${TMP_DIR}/SHA256SUMS"; then
  die "Failed to download ${SUMS_URL}"
fi

step "Verifying SHA256 checksum..."
EXPECTED_SHA="$(awk -v target="$ASSET" '
  {
    sub(/\r$/, "")
    if (NF >= 2) {
      hash = $1
      name = $2
      sub(/^\*/, "", name)
      if (name == target) {
        print hash
        exit
      }
    }
  }
' "${TMP_DIR}/SHA256SUMS" | tr 'A-F' 'a-f')"

if ! printf '%s\n' "$EXPECTED_SHA" | grep -Eq '^[0-9a-f]{64}$'; then
  die "SHA256SUMS does not contain a valid entry for ${ASSET}."
fi

ACTUAL_SHA="$(compute_sha256 "${TMP_DIR}/${ASSET}")"
if [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
  die "SHA256 checksum mismatch for ${ASSET}!
  expected: ${EXPECTED_SHA}
  actual:   ${ACTUAL_SHA}
Refusing to install."
fi
ok "Checksum verified (${ASSET})"

# Extract and atomically stage/move into $BIN_DIR
mkdir -p "${TMP_DIR}/extract"
if ! tar -xzf "${TMP_DIR}/${ASSET}" -C "${TMP_DIR}/extract"; then
  die "Failed to extract ${ASSET}"
fi
if [ ! -f "${TMP_DIR}/extract/babel" ]; then
  die "Archive ${ASSET} does not contain expected 'babel' binary."
fi

mkdir -p "$BIN_DIR"
if [ -d "${BIN_DIR}/babel" ]; then
  die "Refusing to install: ${BIN_DIR}/babel is an existing directory."
fi
STAGED_BIN="${BIN_DIR}/.babel.tmp.$$"
cp "${TMP_DIR}/extract/babel" "$STAGED_BIN"
chmod 0755 "$STAGED_BIN"
if [ "$OS" = "macos" ] && command -v xattr >/dev/null 2>&1; then
  xattr -cr "$STAGED_BIN" 2>/dev/null || true
fi

# Verify staged executable works before replacing any existing binary
INSTALLED_VERSION=""
if INSTALLED_VERSION="$("$STAGED_BIN" version 2>/dev/null)" && [ -n "$INSTALLED_VERSION" ]; then
  :
elif INSTALLED_VERSION="$("$STAGED_BIN" -version 2>/dev/null)" && [ -n "$INSTALLED_VERSION" ]; then
  :
else
  die "Staged binary failed verification ('babel version' / 'babel -version'); existing installation was not modified."
fi
INSTALLED_VERSION="$(printf '%s\n' "$INSTALLED_VERSION" | head -n 1)"

mv -f "$STAGED_BIN" "${BIN_DIR}/babel"
STAGED_BIN=""

ok "Installed ${INSTALLED_VERSION} -> ${BIN_DIR}/babel"

# Single-pass PATH & shadow detector
BIN_DIR_CANON="$(canon_dir "$BIN_DIR")"
if [ "$BIN_DIR_CANON" = "/" ]; then
  TARGET_BIN_CANON="/babel"
else
  TARGET_BIN_CANON="${BIN_DIR_CANON}/babel"
fi
BIN_DIR_IN_PATH=0
SHADOW_BIN=""
PATH_REST="${PATH:-}"

while [ -n "$PATH_REST" ]; do
  case "$PATH_REST" in
    *:*)
      PATH_ENTRY="${PATH_REST%%:*}"
      PATH_REST="${PATH_REST#*:}"
      ;;
    *)
      PATH_ENTRY="$PATH_REST"
      PATH_REST=""
      ;;
  esac
  if [ -z "$PATH_ENTRY" ]; then
    PATH_ENTRY="."
  fi
  ENTRY_CANON="$(canon_dir "$PATH_ENTRY")"
  if [ "$ENTRY_CANON" = "$BIN_DIR_CANON" ]; then
    BIN_DIR_IN_PATH=1
    continue
  fi
  if [ "$BIN_DIR_IN_PATH" -eq 0 ] && [ -z "$SHADOW_BIN" ]; then
    CANDIDATE="${PATH_ENTRY%/}/babel"
    if [ -f "$CANDIDATE" ] && [ -x "$CANDIDATE" ]; then
      IS_SAME_LINK=0
      if [ -L "$CANDIDATE" ] && command -v readlink >/dev/null 2>&1; then
        CANDIDATE_CANON="$(resolve_file_canon "$CANDIDATE")"
        if [ "$CANDIDATE_CANON" = "$TARGET_BIN_CANON" ]; then
          IS_SAME_LINK=1
        fi
      fi
      if [ "$IS_SAME_LINK" -eq 0 ]; then
        SHADOW_BIN="$CANDIDATE"
      fi
    fi
  fi
done

QUOTED_BIN_DIR="$(quote_sh_single "$BIN_DIR")"
SHELL_NAME="$(basename "${SHELL:-sh}")"
case "$SHELL_NAME" in
  zsh)
    PROFILE_FILE="~/.zshrc"
    EXPORT_CMD="export PATH=${QUOTED_BIN_DIR}:\"\$PATH\""
    REHASH_CMD="rehash"
    ;;
  bash)
    PROFILE_FILE="~/.bashrc"
    EXPORT_CMD="export PATH=${QUOTED_BIN_DIR}:\"\$PATH\""
    REHASH_CMD="hash -r"
    ;;
  fish)
    PROFILE_FILE="~/.config/fish/config.fish"
    EXPORT_CMD="fish_add_path $(quote_fish_single "$BIN_DIR")"
    REHASH_CMD="exec fish"
    ;;
  *)
    PROFILE_FILE="~/.profile"
    EXPORT_CMD="export PATH=${QUOTED_BIN_DIR}:\"\$PATH\""
    REHASH_CMD="hash -r"
    ;;
esac

if [ "$BIN_DIR_IN_PATH" -eq 0 ]; then
  if [ "$SHELL_NAME" = "fish" ]; then
    ADD_LINE_ARG="$(quote_fish_single "$EXPORT_CMD")"
  else
    ADD_LINE_ARG="$(quote_sh_single "$EXPORT_CMD")"
  fi
  warn "${BIN_DIR} is not on your PATH."
  printf '  Add it to %s:\n' "$PROFILE_FILE" >&2
  printf '    printf '\''%%s\\n'\'' %s >> %s\n' "$ADD_LINE_ARG" "$PROFILE_FILE" >&2
  printf '  Then restart your shell (or run: %s)\n' "$EXPORT_CMD" >&2
fi

if [ -n "$SHADOW_BIN" ]; then
  warn "Another 'babel' binary shadows ${BIN_DIR}/babel on your PATH:"
  printf '  shadowing binary: %s\n' "$SHADOW_BIN" >&2
  printf '  installed binary: %s/babel\n' "$BIN_DIR" >&2
  case "$SHADOW_BIN" in
    /opt/homebrew/*|/usr/local/bin/babel|/home/linuxbrew/*)
      printf '  Remediation: if installed via Homebrew, run '\''brew uninstall babel-compiler'\''; or prepend %s to PATH in %s and run '\''%s'\''.\n' "$BIN_DIR" "$PROFILE_FILE" "$REHASH_CMD" >&2
      ;;
    *)
      printf '  Remediation: remove '\''%s'\'' or prepend %s ahead of it in %s, then run '\''%s'\''.\n' "$SHADOW_BIN" "$BIN_DIR" "$PROFILE_FILE" "$REHASH_CMD" >&2
      ;;
  esac
fi

info ""
info "${C_BOLD}Next steps:${C_RESET}"
info "  babel init       # Interactive setup (upstreams, compiler model, strategy preset)"
info "  babel serve      # Start the local transparent proxy (default 127.0.0.1:8080)"
info "  babel install    # Wire Claude Code / Codex / Gemini CLI / OpenCode"
info "  babel upgrade    # Update to the latest release in place"
