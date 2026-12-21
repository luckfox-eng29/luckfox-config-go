#!/usr/bin/env bash

set -e

BINARY_NAME="luckfox-config"
DEFAULT_SITES=(
    "https://luckfoxtech.github.io/luckfox-config-go"
    "https://luckfox-eng29.github.io/luckfox-config-go"
)
SITES=("${DEFAULT_SITES[@]}")
if [ -n "${OTA_SITES:-}" ]; then
    read -r -a SITES <<< "$OTA_SITES"
fi
SITE_OVERRIDE=()
INSTALL_DIR="/usr/bin"
INSTALL_DIR_SET=false
FORCE_VERSION=""
USE_SUDO=false
PAGES_VERSION=""

usage() {
    echo "Usage: $0 [OPTIONS]"
    echo ""
    echo "Options:"
    echo "  -v, --version VERSION        Specify version/tag to install (default: latest)"
    echo "  -d, --install-dir DIR        Install to custom directory (default: auto)"
    echo "  -s, --site URL               Use only this GitHub Pages release site root (repeatable)"
    echo "  -h, --help                   Show this help message"
    echo ""
    echo "Release files are fetched from GitHub Pages only:"
    for site in "${DEFAULT_SITES[@]}"; do
        echo "  ${site}"
    done
    echo "Set OTA_SITES or pass --site to override the list."
    echo ""
}

while [[ $# -gt 0 ]]; do
    case $1 in
        -v|--version)
            FORCE_VERSION="$2"
            shift 2
            ;;
        -d|--install-dir)
            INSTALL_DIR="$2"
            INSTALL_DIR_SET=true
            shift 2
            ;;
        -s|--site)
            SITE_OVERRIDE+=("$2")
            shift 2
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "Unknown option: $1"
            usage
            exit 1
            ;;
    esac
done

if [ ${#SITE_OVERRIDE[@]} -gt 0 ]; then
    SITES=("${SITE_OVERRIDE[@]}")
fi
for i in "${!SITES[@]}"; do
    SITES[$i]="${SITES[$i]%/}"
done

check_dependencies() {
    local missing=""

    if ! command -v curl &> /dev/null; then
        missing="$missing curl"
    fi

    if [ -n "$missing" ]; then
        echo "Error: Missing dependencies:$missing"
        echo "Please install them first"
        exit 1
    fi
}

detect_os() {
    case "$(uname -s)" in
        Linux*)     echo "linux" ;;
        *)          echo "unsupported" ;;
    esac
}

detect_arch() {
    case "$(uname -m)" in
        aarch64|arm64)  echo "arm64" ;;
        armv7|armv7l)   echo "arm" ;;
        *)              echo "unsupported" ;;
    esac
}

short_platform() {
    case "$1" in
        arm)    echo "armv7" ;;
        arm64)  echo "arm64" ;;
        *)      echo "$1" ;;
    esac
}

manifest_field() {
    local field="$1"
    local file="$2"
    sed -n 's/^[[:space:]]*"'"$field"'"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$file" | head -n 1
}

fetch_pages_manifest() {
    local site="$1"
    local arch="$2"
    local tag="$3"
    local manifest="$4"
    local url=""

    if [ -n "$tag" ]; then
        url="${site}/${BINARY_NAME}/releases/${tag}/$(short_platform "$arch").json"
    else
        url="${site}/${BINARY_NAME}/$(short_platform "$arch")/latest.json"
    fi

    curl -sS -L --fail --connect-timeout 20 --max-time 30 "$url" -o "$manifest"
}

verify_sha256() {
    local file="$1"
    local expected="$2"
    local computed=""

    if [ -z "$expected" ]; then
        echo "Warning: manifest has no sha256; skipping checksum verification" >&2
        return 0
    fi

    if command -v sha256sum &> /dev/null; then
        computed="$(sha256sum "$file" | awk '{print $1}')"
    elif command -v shasum &> /dev/null; then
        computed="$(shasum -a 256 "$file" | awk '{print $1}')"
    else
        echo "Warning: no sha256 tool found; skipping checksum verification" >&2
        return 0
    fi

    computed="$(printf '%s' "$computed" | tr 'A-Z' 'a-z')"
    expected="$(printf '%s' "$expected" | tr 'A-Z' 'a-z')"
    if [ "$computed" != "$expected" ]; then
        echo "Error: checksum mismatch for ${file} (expected ${expected}, got ${computed})" >&2
        return 1
    fi
    return 0
}

download_file() {
    local url="$1"
    local target="$2"

    curl -#L --fail --connect-timeout 20 --retry 2 --retry-delay 2 "$url" -o "$target"
}

try_pages_download() {
    local site="$1"
    local arch="$2"
    local tag="$3"
    local target="$4"
    local manifest="/tmp/${BINARY_NAME}-manifest.json"
    local version=""
    local url=""
    local sha=""

    rm -f "$manifest" "$target"
    if ! fetch_pages_manifest "$site" "$arch" "$tag" "$manifest" 2>/dev/null; then
        echo "Warning: no release manifest at ${site}" >&2
        rm -f "$manifest"
        return 1
    fi

    version="$(manifest_field version "$manifest")"
    url="$(manifest_field download_url "$manifest")"
    sha="$(manifest_field sha256 "$manifest")"
    rm -f "$manifest"

    if [ -z "$version" ] || [ -z "$url" ]; then
        echo "Warning: invalid release manifest from ${site}" >&2
        return 1
    fi
    if [ -n "$tag" ] && [ "$version" != "$tag" ]; then
        echo "Warning: ${site} has version ${version}, expected ${tag}" >&2
        return 1
    fi
    case "$url" in
        https://*) ;;
        /*) url="${site}${url}" ;;
        *) url="${site}/${BINARY_NAME}/${url}" ;;
    esac
    case "$url" in
        https://*) ;;
        *)
            echo "Warning: manifest download URL is not HTTPS: ${url}" >&2
            return 1
            ;;
    esac

    echo "Downloading ${BINARY_NAME} ${version} for linux-${arch} from GitHub Pages (${site})..."
    if ! download_file "$url" "$target"; then
        rm -f "$target"
        return 1
    fi
    if ! verify_sha256 "$target" "$sha"; then
        rm -f "$target"
        return 1
    fi
    PAGES_VERSION="$version"
    return 0
}

check_install_method_auto() {
    if [ "$(id -u)" = "0" ]; then
        USE_SUDO=false
        INSTALL_DIR="/usr/bin"
        return 0
    fi

    if ! command -v sudo &> /dev/null; then
        USE_SUDO=false
        INSTALL_DIR="$HOME/.local/bin"
        return 0
    fi

    if sudo -n true 2>/dev/null; then
        USE_SUDO=true
        INSTALL_DIR="/usr/bin"
        return 0
    fi

    USE_SUDO=false
    INSTALL_DIR="$HOME/.local/bin"
    return 0
}

check_install_method_custom() {
    if [ "$(id -u)" = "0" ]; then
        USE_SUDO=false
        return 0
    fi

    if [ -w "$INSTALL_DIR" ]; then
        USE_SUDO=false
        return 0
    fi

    if command -v sudo &> /dev/null && sudo -n true 2>/dev/null; then
        USE_SUDO=true
        return 0
    fi

    echo "Error: No permission to install to ${INSTALL_DIR}, and sudo is not available"
    exit 1
}

ensure_install_method() {
    if [ "$INSTALL_DIR_SET" = true ]; then
        check_install_method_custom
    else
        check_install_method_auto
    fi
}

add_to_path() {
    local bin_dir="$1"
    local shell_rc=""

    if [ "$bin_dir" = "/usr/bin" ]; then
        return 0
    fi

    case ":$PATH:" in
        *:${bin_dir}:*)
            return 0
            ;;
    esac

    local current_shell=""
    current_shell="$(ps -p $$ -o comm= 2>/dev/null || true)"

    if [ -z "$current_shell" ]; then
        if [ -n "$ZSH_VERSION" ]; then
            current_shell="zsh"
        elif [ -n "$BASH_VERSION" ]; then
            current_shell="bash"
        fi
    fi

    if [ "$current_shell" = "zsh" ]; then
        shell_rc="$HOME/.zshrc"
    elif [ "$current_shell" = "bash" ]; then
        if [ -f "$HOME/.bashrc" ]; then
            shell_rc="$HOME/.bashrc"
        elif [ -f "$HOME/.bash_profile" ]; then
            shell_rc="$HOME/.bash_profile"
        fi
    fi

    if [ -n "$shell_rc" ]; then
        if grep -q "${bin_dir}" "$shell_rc" 2>/dev/null; then
            echo "${bin_dir} is configured in ${shell_rc}, but not in current PATH"
            echo "Please run: source ${shell_rc}"
        else
            echo "" >> "$shell_rc"
            echo "export PATH=\"${bin_dir}:\$PATH\"" >> "$shell_rc"
            echo "Added ${bin_dir} to PATH in ${shell_rc}"
            echo "Please run: source ${shell_rc}"
        fi
    else
        echo "Warning: Unable to detect shell config file"
        echo "Please add the following line to your shell config file:"
        echo "  export PATH=\"${bin_dir}:\$PATH\""
    fi
}

main() {
    echo "${BINARY_NAME} Installer"
    echo "======================"
    echo ""

    check_dependencies

    local os=""
    os="$(detect_os)"
    if [ "$os" = "unsupported" ]; then
        echo "Error: Unsupported operating system: $(uname -s)"
        exit 1
    fi

    local arch=""
    arch="$(detect_arch)"
    if [ "$arch" = "unsupported" ]; then
        echo "Error: Unsupported architecture: $(uname -m) (only arm/arm64 are supported)"
        exit 1
    fi

    ensure_install_method

    local filename="${BINARY_NAME}-${arch}"
    local target="/tmp/${filename}"
    local tag=""
    local active_source=""
    local downloaded=false
    local site=""
    local -a tags=()

    echo "Detected: ${os}-${arch}"
    echo ""

    if [ -n "$FORCE_VERSION" ]; then
        tags=("$FORCE_VERSION")
        if [[ ! "$FORCE_VERSION" =~ ^v ]]; then
            tags+=("v${FORCE_VERSION}")
        fi
        for site in "${SITES[@]}"; do
            for tag in "${tags[@]}"; do
                if try_pages_download "$site" "$arch" "$tag" "$target"; then
                    active_source="GitHub Pages (${site})"
                    downloaded=true
                    break 2
                fi
            done
        done
    else
        for site in "${SITES[@]}"; do
            if try_pages_download "$site" "$arch" "" "$target"; then
                tag="$PAGES_VERSION"
                active_source="GitHub Pages (${site})"
                downloaded=true
                break
            fi
        done
    fi

    if [ "$downloaded" != true ]; then
        echo "Error: No release found for linux-${arch} on GitHub Pages" >&2
        echo "Checked sites: ${SITES[*]}" >&2
        echo "Please check the release site and network connectivity"
        exit 1
    fi

    echo "Source: ${active_source}"
    echo "Tag: ${tag}"
    echo "Install dir: ${INSTALL_DIR}"
    echo ""

    if [ ! -d "$INSTALL_DIR" ]; then
        echo "Creating install directory: ${INSTALL_DIR}"
        if [ "$USE_SUDO" = true ]; then
            sudo mkdir -p "$INSTALL_DIR" || { echo "Error: Failed to create ${INSTALL_DIR}"; exit 1; }
        else
            mkdir -p "$INSTALL_DIR" || { echo "Error: Failed to create ${INSTALL_DIR}"; exit 1; }
        fi
    fi

    echo "Installing to ${INSTALL_DIR}/${BINARY_NAME}..."
    if [ "$USE_SUDO" = true ]; then
        sudo mv "${target}" "$INSTALL_DIR/${BINARY_NAME}" || { echo "Error: Failed to move binary"; exit 1; }
        sudo chmod +x "$INSTALL_DIR/${BINARY_NAME}" || { echo "Error: Failed to set permissions"; exit 1; }
    else
        mv "${target}" "$INSTALL_DIR/${BINARY_NAME}" || { echo "Error: Failed to move binary"; exit 1; }
        chmod +x "$INSTALL_DIR/${BINARY_NAME}" || { echo "Error: Failed to set permissions"; exit 1; }
    fi

    echo "Installed ${BINARY_NAME} to ${INSTALL_DIR}/${BINARY_NAME}"
    echo ""

    add_to_path "$INSTALL_DIR"

    if "${INSTALL_DIR}/${BINARY_NAME}" --version >/dev/null 2>&1; then
        echo "Version check:"
        "${INSTALL_DIR}/${BINARY_NAME}" --version || true
        echo ""
    fi

    echo "======================"
    echo "Installation complete!"
    echo ""
    echo "Next steps:"
    echo "  1. Make sure ${INSTALL_DIR} is in your PATH"
    echo "  2. Run '${BINARY_NAME} --help' to get started"
    echo ""
}

main
