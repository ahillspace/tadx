#!/bin/sh

set -eu

repository='ahillspace/tadx'
path_marker='# tadx-installer-path'
action='install'
version=${TADX_VERSION:-latest}
version_explicit=0
expected_sha256=''
expected_sha256_set=0
expected_current_sha256=''
expected_current_sha256_set=0
install_dir=${TADX_INSTALL_DIR:-"${HOME}/.local/bin"}
modify_path=1
completion=1
completion_marker='# tadx-installer-completion'
targets=''

usage() {
    printf '%s\n' 'Usage: install.sh [install|uninstall] [--version VERSION] [--expected-sha256 HASH] [--expected-current-sha256 HASH|absent] [--target TARGET] [--install-dir DIRECTORY] [--no-modify-path] [--no-completion]'
    printf '%s\n' '  --version VERSION       install an exact release; default: latest'
    printf '%s\n' '  --expected-sha256 HASH  additionally require this archive digest; requires an explicit exact --version'
    printf '%s\n' "  --expected-current-sha256 HASH|absent  require this executable state under the installation lock"
    printf '%s\n' '  --target TARGET         install bundled Guidance for one target; repeat for more than one'
    # shellcheck disable=SC2016
    printf '%s\n' '  --install-dir DIRECTORY resolved binary directory; default: $TADX_INSTALL_DIR or $HOME/.local/bin'
    printf '%s\n' '  --no-modify-path        leave shell profiles and PATH unchanged'
    printf '%s\n' '  --no-completion         leave shell completion profiles unchanged'
    printf '%s\n' 'For a local install without profile edits: install.sh --no-modify-path --no-completion'
    printf '%s\n' 'Completion is enabled for the current Bash, Zsh, or Fish shell. Open a new shell to load it.'
}

fail() {
    printf 'TADX installer error: %s\n' "$1" >&2
    exit 1
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        install|uninstall)
            action=$1
            shift
            ;;
        --version)
            [ "$#" -ge 2 ] || fail '--version requires a value.'
            version=$2
            version_explicit=1
            shift 2
            ;;
        --expected-sha256)
            [ "$#" -ge 2 ] || fail '--expected-sha256 requires a value.'
            expected_sha256=$2
            expected_sha256_set=1
            shift 2
            ;;
        --expected-current-sha256)
            [ "$#" -ge 2 ] || fail '--expected-current-sha256 requires a value.'
            expected_current_sha256=$2
            expected_current_sha256_set=1
            shift 2
            ;;
        --install-dir)
            [ "$#" -ge 2 ] && [ -n "$2" ] || fail '--install-dir requires a value.'
            install_dir=$2
            shift 2
            ;;
        --target)
            [ "$#" -ge 2 ] || fail '--target requires a value.'
            case "$2" in ''|*[!a-z0-9-]*) fail 'Invalid agent target.' ;; esac
            targets="${targets} $2"
            shift 2
            ;;
        --no-modify-path)
            modify_path=0
            shift
            ;;
        --no-completion)
            completion=0
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            usage >&2
            fail "Unknown argument: $1"
            ;;
    esac
done

if [ "$expected_sha256_set" -eq 1 ]; then
    [ "$action" = install ] || fail '--expected-sha256 applies only to installation.'
    case "$expected_sha256" in ''|*[!0-9a-fA-F]*) fail '--expected-sha256 must contain exactly 64 hexadecimal characters.' ;; esac
    [ "${#expected_sha256}" -eq 64 ] || fail '--expected-sha256 must contain exactly 64 hexadecimal characters.'
    [ "$version_explicit" -eq 1 ] && [ -n "$version" ] && [ "$version" != latest ] || fail '--expected-sha256 requires an explicit exact --version; latest is not supported.'
    expected_sha256=$(printf '%s' "$expected_sha256" | tr 'A-F' 'a-f')
fi

if [ "$expected_current_sha256_set" -eq 1 ]; then
    [ "$action" = install ] || fail '--expected-current-sha256 applies only to installation.'
    if [ "$expected_current_sha256" != absent ]; then
        case "$expected_current_sha256" in ''|*[!0-9a-fA-F]*) fail "--expected-current-sha256 must be 'absent' or exactly 64 hexadecimal characters." ;; esac
        [ "${#expected_current_sha256}" -eq 64 ] || fail "--expected-current-sha256 must be 'absent' or exactly 64 hexadecimal characters."
        expected_current_sha256=$(printf '%s' "$expected_current_sha256" | tr 'A-F' 'a-f')
    fi
fi

case "$install_dir" in
    /*) ;;
    *) install_dir=$(pwd)/$install_dir ;;
esac

profile_path() {
    case "${SHELL:-}" in
        */zsh) printf '%s\n' "${ZDOTDIR:-$HOME}/.zshrc" ;;
        */bash) printf '%s\n' "${HOME}/.bashrc" ;;
        */fish) printf '%s\n' "${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish" ;;
        *) printf '%s\n' "${HOME}/.profile" ;;
    esac
}

# Lock and edit the same file, retaining the selected name for backups and messages.
resolve_profile_target() {
    # Resolve one hop at a time for systems without readlink -f.
    link_count=0
    while [ -L "$profile" ]; do
        # Install can create a missing target, so bound traversal independently of existence.
        link_count=$((link_count + 1))
        [ "$link_count" -le 64 ] || fail "Too many links in shell profile '$profile_name'."
        # Preserve trailing newlines in the name by stripping only readlink's newline and sentinel.
        link=$(readlink "$profile" && printf .) || fail "Could not resolve linked shell profile '$profile_name'."
        link=${link%??}
        case "$link" in
            /*) profile=$link ;;
            *) profile=${profile%/*}/$link ;;
        esac
    done
    if [ "$action" = uninstall ] || [ -e "$profile" ]; then
        [ -f "$profile" ] || fail "Could not resolve linked shell profile '$profile_name'."
    fi
}

prepare_profile() {
    if [ -f "$profile" ] && [ ! -e "${profile_name}.tadx-backup" ]; then
        cp -p "$profile" "${profile_name}.tadx-backup"
    fi
    if [ ! -e "$profile" ]; then
        (umask 077; : > "$profile")
    fi
    if [ -s "$profile" ] && [ -n "$(tail -c 1 "$profile")" ]; then
        printf '\n' >> "$profile"
    fi
}

profile_has_marker() {
    [ -f "$profile" ] && grep -Fq "$1" "$profile"
}

remove_managed_lines() {
    profile_has_marker "$1" || return 0
    prepare_profile
    temporary_profile=$(mktemp "${profile}.tadx.XXXXXXXX")
    cp -p "$profile" "$temporary_profile"
    awk -v marker="$1" 'substr($0, length($0)-length(marker)+1) != marker' "$profile" > "$temporary_profile"
    mv -f "$temporary_profile" "$profile"
}

add_managed_completion() {
    prepare_profile
    remove_managed_lines "$completion_marker"
    escaped_binary=$(printf '%s' "${install_dir}/tadx" | sed "s/'/'\\\\''/g")
    case "$SHELL" in
        */bash) printf "[ ! -x '%s' ] || source <('%s' completion bash) %s\n" "$escaped_binary" "$escaped_binary" "$completion_marker" >> "$profile" ;;
        */zsh) printf "if [[ -x '%s' ]]; then autoload -Uz compinit; (( \$+functions[compdef] )) || compinit; source <('%s' completion zsh); fi %s\n" "$escaped_binary" "$escaped_binary" "$completion_marker" >> "$profile" ;;
        */fish)
            escaped_binary=$(printf '%s' "${install_dir}/tadx" | sed "s/\\\\/\\\\\\\\/g; s/'/\\\\'/g")
            printf "if test -x '%s'; '%s' completion fish | source; end %s\n" "$escaped_binary" "$escaped_binary" "$completion_marker" >> "$profile"
            ;;
    esac
    printf 'Completion is enabled in %s. Open a new shell to load it.\n' "$profile_name"
}

add_managed_path() {
    prepare_profile
    remove_managed_lines "$path_marker"

    escaped_dir=$(printf '%s' "$install_dir" | sed "s/'/'\\\\''/g")
    case "${SHELL:-}" in
        */fish)
            escaped_dir=$(printf '%s' "$install_dir" | sed "s/\\\\/\\\\\\\\/g; s/'/\\\\'/g")
            printf "if not contains -- '%s' \$PATH; set -gx PATH '%s' \$PATH; end %s\n" "$escaped_dir" "$escaped_dir" "$path_marker" >> "$profile" ;;
        *) printf "export PATH='%s':\"\$PATH\" %s\n" "$escaped_dir" "$path_marker" >> "$profile" ;;
    esac
}

temporary_directory=''
install_lock_path="${install_dir}/.tadx-install.lock"
install_lock=''
profile_lock=''
install_lock_owner="$$ $(uname -n 2>/dev/null || printf '%s' unknown)"
staged_binary=''
backup_binary=''
replacement_started=0
installation_committed=0
cleanup() {
    cleanup_status=$?
    trap - EXIT
    # Rollback and lock release are one terminating path. A repeated signal must
    # not release exclusion while the previous binary is still being restored.
    trap '' HUP INT TERM
    if [ "$replacement_started" -eq 1 ] && [ "$installation_committed" -eq 0 ]; then
        if [ -n "$backup_binary" ] && [ -f "$backup_binary" ]; then
            if ! mv -f "$backup_binary" "${install_dir}/tadx"; then
                printf 'Could not restore the previous binary. Its backup remains at %s.\n' "$backup_binary" >&2
                cleanup_status=1
            fi
        elif ! rm -f "${install_dir}/tadx"; then
            printf '%s\n' 'Could not remove the interrupted first installation.' >&2
            cleanup_status=1
        fi
    fi
    if [ -n "$staged_binary" ]; then rm -f "$staged_binary"; fi
    release_lock "$profile_lock"
    release_lock "$install_lock"
    if [ -n "$temporary_directory" ]; then rm -rf "$temporary_directory"; fi
    exit "$cleanup_status"
}

# A lock is abandoned when its recorded owner process on this host has exited.
# Without a usable owner on this host, only a lock older than 30 minutes is abandoned.
# This only chooses the failure message: moving or removing a lock another
# installer could be acquiring at the same moment would admit two owners.
lock_is_abandoned() {
    lock_pid=''
    lock_host=''
    if [ -f "${1}/owner" ]; then read -r lock_pid lock_host < "${1}/owner" || true; fi
    case "$lock_pid" in
        ''|*[!0-9]*) ;;
        *)
            if [ "$lock_host" = "${install_lock_owner#* }" ]; then
                kill -0 "$lock_pid" 2>/dev/null && return 1
                # kill -0 also fails for another account's live process.
                ps -p "$lock_pid" >/dev/null 2>&1 && return 1
                return 0
            fi
            ;;
    esac
    [ -n "$(find "$1" -maxdepth 0 -mmin +30 2>/dev/null)" ]
}

acquire_lock() {
    if ! mkdir "$1" 2>/dev/null; then
        [ -d "$1" ] || fail "Could not acquire '$1'. No replacement occurred; check directory permissions."
        if lock_is_abandoned "$1"; then
            fail "A previous installer exited without releasing this directory. No replacement occurred; confirm no installer is running, then remove '$1' and retry."
        fi
        fail "Another installer is using this directory. Wait for it to finish; remove '$1' only after confirming no installer is running."
    fi
    if [ "$1" = "$install_lock_path" ]; then
        install_lock=$1
    else
        profile_lock=$1
    fi
    printf '%s\n' "$install_lock_owner" > "${1}/owner"
}

release_lock() {
    [ -n "$1" ] || return 0
    # Never remove a lock that another installer acquired after a manual removal.
    lock_record=$(cat "${1}/owner" 2>/dev/null || true)
    if [ -z "$lock_record" ] || [ "$lock_record" = "$install_lock_owner" ]; then
        rm -f "${1}/owner"
        rmdir "$1" 2>/dev/null || true
    fi
}

# A first install and a missing-directory uninstall have only the profile in
# common. Take this lock before changing either the binary or the profile.
lock_profile() {
    edit_path=0
    edit_completion=0
    [ "$modify_path" -eq 1 ] || [ "$completion" -eq 1 ] || return 0
    profile_name=$(profile_path)
    profile=$profile_name
    if [ "$modify_path" -eq 1 ]; then
        if profile_has_marker "$path_marker"; then
            edit_path=1
        elif [ "$action" = install ]; then
            case ":${PATH}:" in
                *":${install_dir}:"*) ;;
                *) edit_path=1 ;;
            esac
        fi
    fi
    if [ "$completion" -eq 1 ]; then
        if [ "$action" = install ]; then
            case "${SHELL:-}" in
                */bash|*/zsh|*/fish) edit_completion=1 ;;
            esac
        elif profile_has_marker "$completion_marker"; then
            edit_completion=1
        fi
    fi
    [ "$edit_path" -eq 1 ] || [ "$edit_completion" -eq 1 ] || return 0
    if [ "$action" = install ]; then mkdir -p "$(dirname "$profile_name")"; fi
    resolve_profile_target
    acquire_lock "${profile}.tadx-install.lock"
}

install_directory_exists() {
    # test -e hides lookup errors. Only confirmed absence permits hook cleanup.
    if lookup_error=$(LC_ALL=C ls -Ld "$install_dir" 2>&1 >/dev/null); then
        [ -d "$install_dir" ] || fail "The install path '$install_dir' is not a directory."
        return 0
    fi
    case "$lookup_error" in
        *': No such file or directory') return 1 ;;
        *) fail "Could not inspect the install directory '$install_dir'. $lookup_error" ;;
    esac
}

trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

if [ "$action" = 'uninstall' ]; then
    if install_directory_exists; then
        acquire_lock "$install_lock_path"
    fi
    lock_profile
    if [ -n "$install_lock" ]; then
        rm -f "${install_dir}/tadx"
    elif [ -n "$profile_lock" ] && install_directory_exists; then
        # A first install may have completed before we locked its hooks.
        fail "The install directory '$install_dir' appeared during uninstall. Its shell profile was preserved."
    fi
    if [ "$edit_path" -eq 1 ]; then remove_managed_lines "$path_marker"; fi
    if [ "$edit_completion" -eq 1 ]; then remove_managed_lines "$completion_marker"; fi
    if [ -n "$install_lock" ]; then
        release_lock "$install_lock"
        install_lock=''
        if [ -z "$(ls -A "$install_dir")" ]; then rmdir "$install_dir"; fi
    fi
    printf '%s\n' 'TADX was removed. Configuration, workspaces, Guidance, and OS-stored credentials were preserved.'
    exit 0
fi

command -v tar >/dev/null 2>&1 || fail 'tar is required.'

use_github_cli=0
if command -v gh >/dev/null 2>&1 && gh auth status --hostname github.com >/dev/null 2>&1; then
    use_github_cli=1
fi

receive_release_asset() {
    release_tag=$1
    release_asset=$2
    release_destination=$3
    release_https_base=$4
    rm -f "$release_destination"

    if [ "$use_github_cli" -eq 1 ]; then
        if [ -n "$release_tag" ]; then
            if gh release download "$release_tag" --repo "$repository" --pattern "$release_asset" --output "$release_destination" >/dev/null 2>&1; then
                [ -f "$release_destination" ] && return 0
            fi
        elif gh release download --repo "$repository" --pattern "$release_asset" --output "$release_destination" >/dev/null 2>&1; then
            [ -f "$release_destination" ] && return 0
        fi
        rm -f "$release_destination"
    fi

    command -v curl >/dev/null 2>&1 || return 1
    http_status=$(curl -sSL --proto '=https' --tlsv1.2 --connect-timeout 15 --max-time 120 --max-filesize 268435456 -o "$release_destination" -w '%{http_code}' "${release_https_base}/${release_asset}" 2>/dev/null) || {
        rm -f "$release_destination"
        return 1
    }
    if [ -n "$http_status" ]; then
        case "$http_status" in
            404) rm -f "$release_destination"; return 2 ;;
            2??) ;;
            *) rm -f "$release_destination"; return 1 ;;
        esac
    fi
    [ -f "$release_destination" ] || return 1
}

case "$(uname -s)" in
    Darwin) operating_system='darwin' ;;
    Linux) operating_system='linux' ;;
    *) fail "Unsupported operating system: $(uname -s). Use install.ps1 on Windows." ;;
esac

case "$(uname -m)" in
    x86_64|amd64) architecture='amd64' ;;
    arm64|aarch64) architecture='arm64' ;;
    *) fail "Unsupported architecture: $(uname -m). TADX supports amd64 and arm64." ;;
esac

temporary_directory=$(mktemp -d "${TMPDIR:-/tmp}/tadx-install.XXXXXXXX")
manifest_path="${temporary_directory}/checksums.txt"

if [ "$version" = 'latest' ]; then
    release_base="https://github.com/${repository}/releases/latest/download"
    release_tag=''
    if receive_release_asset "$release_tag" 'checksums.txt' "$manifest_path" "$release_base"; then
        :
    else
        download_status=$?
        case "$download_status" in
            2) fail 'The latest stable TADX release was not found (asset checksums.txt). It was not verified or installed.' ;;
            *) fail 'The latest stable TADX release could not be retrieved (asset checksums.txt; bounded transport failure). It was not verified or installed.' ;;
        esac
    fi
    [ "$(wc -c < "$manifest_path")" -le 1048576 ] || fail 'The release checksum manifest exceeds its byte limit.'
    suffix="_${operating_system}_${architecture}.tar.gz"
    asset_name=$(awk -v suffix="$suffix" '
        length($1) == 64 && substr($2, length($2) - length(suffix) + 1) == suffix { print $2 }
    ' "$manifest_path")
    asset_count=$(printf '%s\n' "$asset_name" | awk 'NF { count++ } END { print count+0 }')
    [ "$asset_count" -eq 1 ] || fail "The latest stable release does not contain exactly one ${operating_system} ${architecture} archive."
    case "$asset_name" in
        tadx_*"$suffix") resolved_version=${asset_name#tadx_}; resolved_version=${resolved_version%"$suffix"} ;;
        *) fail 'The release asset name does not contain a version.' ;;
    esac
    printf '%s\n' "$resolved_version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$' || fail "The release contains an invalid TADX version: $resolved_version"
else
    resolved_version=${version#v}
    printf '%s\n' "$resolved_version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$' || fail "Invalid TADX version: $version"
    asset_name="tadx_${resolved_version}_${operating_system}_${architecture}.tar.gz"
    downloaded=0
    transport_failure=0
    not_found=0
    for tag in "$version" "v${resolved_version}" "$resolved_version"; do
        release_base="https://github.com/${repository}/releases/download/${tag}"
        if receive_release_asset "$tag" 'checksums.txt' "$manifest_path" "$release_base" 2>/dev/null; then
            release_tag=$tag
            downloaded=1
            break
        else
            case "$?" in
                2) not_found=1 ;;
                *) transport_failure=1 ;;
            esac
        fi
        rm -f "$manifest_path"
    done
    if [ "$downloaded" -ne 1 ]; then
        if [ "$transport_failure" -eq 1 ]; then
            fail "TADX release $version could not be retrieved (asset checksums.txt; bounded transport failure). It was not verified or installed."
        fi
        [ "$not_found" -eq 1 ] || fail "TADX release $version could not be retrieved (asset checksums.txt). It was not verified or installed."
        fail "TADX release $version was not found (asset checksums.txt). It was not verified or installed."
    fi
fi

 [ "$(wc -c < "$manifest_path")" -le 1048576 ] || fail 'The release checksum manifest exceeds its byte limit.'
expected_hash=$(awk -v file="$asset_name" '
    length($1) == 64 && ($2 == file || $2 == "*" file) { print tolower($1) }
' "$manifest_path")
hash_count=$(printf '%s\n' "$expected_hash" | awk 'NF { count++ } END { print count+0 }')
[ "$hash_count" -eq 1 ] || fail "The checksum manifest must contain exactly one entry for $asset_name."

archive_path="${temporary_directory}/${asset_name}"
if receive_release_asset "$release_tag" "$asset_name" "$archive_path" "$release_base"; then
    download_status=0
else
    download_status=$?
fi
case "$download_status" in
    0) ;;
    2) fail "The release asset $asset_name for version ${resolved_version:-$version} was not found. It was not verified or installed." ;;
    *) fail "The release asset $asset_name for version ${resolved_version:-$version} could not be retrieved (bounded transport failure). It was not verified or installed." ;;
esac
[ "$(wc -c < "$archive_path")" -le 268435456 ] || fail 'The release archive exceeds its byte limit.'

if command -v sha256sum >/dev/null 2>&1; then
    actual_hash=$(sha256sum "$archive_path" | awk '{ print tolower($1) }')
elif command -v shasum >/dev/null 2>&1; then
    actual_hash=$(shasum -a 256 "$archive_path" | awk '{ print tolower($1) }')
elif command -v openssl >/dev/null 2>&1; then
    actual_hash=$(openssl dgst -sha256 "$archive_path" | awk '{ print tolower($NF) }')
else
    fail 'sha256sum, shasum, or openssl is required to verify the release archive.'
fi

[ "$actual_hash" = "$expected_hash" ] || fail "Checksum verification failed for $asset_name. The archive was not installed."
if [ "$expected_sha256_set" -eq 1 ]; then
    [ "$actual_hash" = "$expected_sha256" ] || fail "The archive does not match the expected SHA-256 for $asset_name. The archive was not installed."
fi

extract_directory="${temporary_directory}/extract"
mkdir "$extract_directory"
archive_members="${temporary_directory}/archive-members.txt"
tar -tzf "$archive_path" > "$archive_members"
while IFS= read -r member; do
    case "$member" in
        /*|../*|*/../*|*/..) fail 'The verified release archive contains an unsafe path.' ;;
    esac
done < "$archive_members"
tar -xzf "$archive_path" -C "$extract_directory"
binary_paths=$(find "$extract_directory" -type f -name tadx -print)
binary_count=$(printf '%s\n' "$binary_paths" | awk 'NF { count++ } END { print count+0 }')
[ "$binary_count" -eq 1 ] || fail 'The verified release archive must contain exactly one tadx file.'

mkdir -p "$install_dir" || fail "Could not create the resolved install directory '$install_dir'. No replacement occurred; choose another --install-dir or check directory permissions."
acquire_lock "$install_lock_path"
if [ "$expected_current_sha256_set" -eq 1 ]; then
    logical_install_dir=$(CDPATH='' cd "$install_dir" && pwd -L)
    physical_install_dir=$(CDPATH='' cd "$install_dir" && pwd -P)
    [ "$logical_install_dir" = "$physical_install_dir" ] || fail 'The installation directory is redirected by a link. No replacement occurred; create a new setup preview.'
    current_binary="${install_dir}/tadx"
    [ ! -L "$current_binary" ] || fail 'The installation target must be a regular executable file.'
    actual_current_sha256=absent
    if [ -e "$current_binary" ]; then
        [ -f "$current_binary" ] || fail 'The installation target must be a regular executable file.'
        if command -v sha256sum >/dev/null 2>&1; then
            actual_current_sha256=$(sha256sum "$current_binary" | awk '{ print tolower($1) }')
        elif command -v shasum >/dev/null 2>&1; then
            actual_current_sha256=$(shasum -a 256 "$current_binary" | awk '{ print tolower($1) }')
        else
            actual_current_sha256=$(openssl dgst -sha256 "$current_binary" | awk '{ print tolower($NF) }')
        fi
    fi
    [ "$actual_current_sha256" = "$expected_current_sha256" ] || fail 'The installation target changed after preview. No replacement occurred; create a new setup preview.'
fi
lock_profile
# Unique names keep a planted file or symlink from receiving the binary.
staged_binary=$(mktemp "${install_dir}/.tadx.new.XXXXXXXX") || fail "Could not stage the release binary in '$install_dir'. No replacement occurred; choose another --install-dir or check directory permissions."
cp "$binary_paths" "$staged_binary" || { rm -f "$staged_binary"; fail "Could not stage the release binary at '$staged_binary'. No replacement occurred; choose another --install-dir or check directory permissions."; }
chmod 0755 "$staged_binary" || { rm -f "$staged_binary"; fail "Could not set executable permissions for the staged binary at '$staged_binary'. No replacement occurred; choose another --install-dir or check directory permissions."; }
if [ -e "${install_dir}/tadx" ]; then
    backup_binary=$(mktemp "${install_dir}/.tadx.backup.XXXXXXXX") || { rm -f "$staged_binary"; fail "Could not preserve the existing binary at '${install_dir}/tadx'. No replacement occurred; choose another --install-dir or check directory permissions."; }
    cp -p "${install_dir}/tadx" "$backup_binary" || { rm -f "$backup_binary" "$staged_binary"; fail "Could not preserve the existing binary at '${install_dir}/tadx'. No replacement occurred; choose another --install-dir or check directory permissions."; }
fi
replacement_started=1
mv -f "$staged_binary" "${install_dir}/tadx" || {
    fail "Could not replace the resolved binary at '${install_dir}/tadx'. The previous binary will be restored when possible; choose another --install-dir or check directory permissions."
}
for target in ${targets:-auto}; do
if ! "${install_dir}/tadx" agent install --target "$target"; then
    fail 'Guidance installation failed. The binary will be rolled back; any completed Guidance targets were reported above. Retry the installer to complete setup.'
fi
done

if [ "$edit_path" -eq 1 ]; then
    add_managed_path
fi
if [ "$edit_completion" -eq 1 ]; then
    add_managed_completion
elif [ "$completion" -eq 1 ]; then
    printf '%s\n' 'Completion setup skipped: use tadx completion --help for supported shells.'
fi

installation_committed=1
printf 'TADX %s was installed at %s.\n' "$resolved_version" "${install_dir}/tadx"
if [ "$modify_path" -eq 0 ]; then
    printf 'Add %s to PATH to run tadx from any directory.\n' "$install_dir"
else
    printf '%s\n' 'Open a new terminal if the tadx command is not available in the current terminal.'
fi
