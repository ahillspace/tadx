#!/bin/sh

set -eu

temporary_parent=$(cd -- "${TMPDIR:-/tmp}" && pwd -P)
test_root=$(mktemp -d "${temporary_parent}/tadx-installer-test.XXXXXXXX")
cleanup() {
    case "$test_root" in
        "${temporary_parent}"/tadx-installer-test.*)
            [ "$test_root" != "$temporary_parent" ] && [ -d "$test_root" ] && rm -rf -- "$test_root"
            ;;
        *) printf '%s\n' 'Refusing to remove an unvalidated installer test fixture root.' >&2 ;;
    esac
}
trap cleanup EXIT HUP INT TERM

unset TADX_INSTALL_DIR

CDPATH=''
export CDPATH
repository_root=$(cd -- "$(dirname "$0")/../.." && pwd)
release_directory="${test_root}/releases"
fake_bin="${test_root}/fake-bin"
home_directory="${test_root}/home"
install_directory="${home_directory}/bin space's"
mkdir -p "$release_directory" "$fake_bin" "$home_directory"

# shellcheck disable=SC2016
printf '%s\n' '#!/bin/sh' 'if [ "${1:-}" = agent ]; then printf "%s\n" "$*" >> "$TADX_TEST_GUIDANCE_LOG"; [ "${TADX_TEST_GUIDANCE_FAIL:-0}" = 0 ]; elif [ "${1:-}" = completion ]; then printf "%s\n" "# test completion"; else printf "%s\n" "tadx test 1.2.3"; fi' > "${test_root}/tadx"
chmod 0755 "${test_root}/tadx"
tar -czf "${release_directory}/tadx_1.2.3_linux_amd64.tar.gz" -C "$test_root" tadx
if command -v sha256sum >/dev/null 2>&1; then
    release_hash=$(sha256sum "${release_directory}/tadx_1.2.3_linux_amd64.tar.gz" | awk '{ print $1 }')
else
    release_hash=$(shasum -a 256 "${release_directory}/tadx_1.2.3_linux_amd64.tar.gz" | awk '{ print $1 }')
fi
printf '%s  %s\n' "$release_hash" 'tadx_1.2.3_linux_amd64.tar.gz' > "${release_directory}/checksums.txt"

# The single-quoted lines are the literal source of the fake curl command.
# shellcheck disable=SC2016
printf '%s\n' \
    '#!/bin/sh' \
    'set -eu' \
    'destination=' \
    'url=' \
    'while [ "$#" -gt 0 ]; do' \
    '  case "$1" in' \
    '    -o) shift; destination=$1 ;;' \
    '    https://*) url=$1 ;;' \
    '  esac' \
    '  shift' \
    'done' \
    'printf "%s\n" "$url" >> "${TADX_TEST_CURL_LOG}"' \
    'cp "${TADX_TEST_RELEASES}/$(basename "$url")" "$destination"' > "${fake_bin}/curl"
chmod 0755 "${fake_bin}/curl"

# The single-quoted lines are the literal source of the fake gh command.
# shellcheck disable=SC2016
printf '%s\n' \
    '#!/bin/sh' \
    'set -eu' \
    'printf "%s\n" "$*" >> "${TADX_TEST_GH_LOG}"' \
    'if [ "${1:-}" = auth ]; then' \
    '  [ "${TADX_TEST_GH_AUTH:-success}" = success ]' \
    '  exit' \
    'fi' \
    'pattern=' \
    'destination=' \
    'while [ "$#" -gt 0 ]; do' \
    '  case "$1" in' \
    '    --pattern) shift; pattern=$1 ;;' \
    '    --output) shift; destination=$1 ;;' \
    '  esac' \
    '  shift' \
    'done' \
    'if [ -n "${TADX_TEST_REPLACE_TARGET:-}" ] && [ "${pattern##*.}" = gz ]; then cp "$TADX_TEST_REPLACE_BINARY" "$TADX_TEST_REPLACE_TARGET"; fi' \
    'cp "${TADX_TEST_RELEASES}/${pattern}" "$destination"' > "${fake_bin}/gh"
chmod 0755 "${fake_bin}/gh"

# The single-quoted lines are the literal source of the fake uname command.
# shellcheck disable=SC2016
printf '%s\n' \
    '#!/bin/sh' \
    'case "${1:-}" in' \
    '  -s) printf "%s\n" Linux ;;' \
    '  -m) printf "%s\n" x86_64 ;;' \
    '  *) printf "%s\n" Linux ;;' \
    'esac' > "${fake_bin}/uname"
chmod 0755 "${fake_bin}/uname"

export HOME="$home_directory"
export SHELL='/bin/sh'
export TADX_TEST_RELEASES="$release_directory"
export TADX_TEST_GH_LOG="${test_root}/gh.log"
export TADX_TEST_CURL_LOG="${test_root}/curl.log"
export TADX_TEST_GUIDANCE_LOG="${test_root}/guidance.log"
PATH="${fake_bin}:${PATH}"
export PATH

# This inert fixture stays beside the test binary, outside the system policy path.
mkdir -p "$install_directory"
policy_fixture="${install_directory}/managed-policy.json"
printf '%s\n' '{"version":1,"allowed_capabilities":[],"remote_mutations":false}' > "$policy_fixture"
chmod 0640 "$policy_fixture"
cp "$policy_fixture" "${test_root}/policy-original"
policy_metadata() {
    if stat -c '%a:%u:%g' "$policy_fixture" >/dev/null 2>&1; then
        stat -c '%a:%u:%g' "$policy_fixture"
    else
        stat -f '%Lp:%u:%g' "$policy_fixture"
    fi
    if command -v getfacl >/dev/null 2>&1; then
        if policy_acl=$(getfacl -cn "$policy_fixture" 2>/dev/null); then
            printf '%s\n' "$policy_acl"
        fi
    elif [ -x /usr/bin/sw_vers ]; then
        # Native macOS exposes extended ACL entries through ls.
        /bin/ls -lde "$policy_fixture"
    fi
}
policy_original_metadata=$(policy_metadata)
assert_policy_preserved() {
    cmp "$policy_fixture" "${test_root}/policy-original"
    [ "$(policy_metadata)" = "$policy_original_metadata" ]
}
file_mtime() {
    if stat -c '%y' "$1" >/dev/null 2>&1; then
        stat -c '%y' "$1"
    else
        stat -f '%m' "$1"
    fi
}

# Empty automation inputs must not select the working directory.
(
    mkdir "${test_root}/working"
    cd "${test_root}/working"
    printf '%s\n' original > tadx
    for action in install uninstall; do
        if sh "${repository_root}/scripts/install.sh" "$action" --install-dir '' --no-modify-path --no-completion >"${test_root}/empty-error" 2>&1; then
            printf '%s\n' "$action accepted an empty install directory." >&2
            exit 1
        fi
        grep -Fq -- '--install-dir requires a value' "${test_root}/empty-error"
        [ "$(cat tadx)" = original ]
    done
)

sh "${repository_root}/scripts/install.sh" install --version latest --install-dir "$install_directory" >/dev/null
assert_policy_preserved
[ -x "${install_directory}/tadx" ]
grep -Fq 'agent install --target auto' "$TADX_TEST_GUIDANCE_LOG"
sed 's/tadx test 1.2.3/tadx test 0.9.0/' "${test_root}/tadx" > "${install_directory}/tadx"
cp "${install_directory}/tadx" "${test_root}/prior-tadx"
if cmp -s "${test_root}/prior-tadx" "${test_root}/tadx"; then
    printf '%s\n' 'Rollback requires distinct prior and release binary bytes.' >&2
    exit 1
fi
[ "$("${install_directory}/tadx")" = 'tadx test 0.9.0' ]
# A valid published checksum cannot replace the caller's independently supplied pin.
cp "${home_directory}/.profile" "${test_root}/pin-profile-before"
cp "$TADX_TEST_GUIDANCE_LOG" "${test_root}/pin-guidance-before"
wrong_pin='0000000000000000000000000000000000000000000000000000000000000000'
if sh "${repository_root}/scripts/install.sh" --version 1.2.3 --expected-sha256 "$wrong_pin" --install-dir "$install_directory" >"${test_root}/pin-failure" 2>&1; then
    printf '%s\n' 'An archive different from the caller pin was installed.' >&2
    exit 1
fi
grep -Fq 'expected SHA-256' "${test_root}/pin-failure"
cmp "${install_directory}/tadx" "${test_root}/prior-tadx"
cmp "${home_directory}/.profile" "${test_root}/pin-profile-before"
cmp "$TADX_TEST_GUIDANCE_LOG" "${test_root}/pin-guidance-before"
assert_policy_preserved
for pin_version in latest 1.2.3; do
    pin_value=$release_hash
    [ "$pin_version" != 1.2.3 ] || pin_value='not-a-digest'
    if sh "${repository_root}/scripts/install.sh" --version "$pin_version" --expected-sha256 "$pin_value" --install-dir "$install_directory" >"${test_root}/pin-invalid" 2>&1; then
        printf '%s\n' 'An invalid or unversioned caller pin was accepted.' >&2
        exit 1
    fi
    cmp "${install_directory}/tadx" "${test_root}/prior-tadx"
done
if sh "${repository_root}/scripts/install.sh" --expected-sha256 "$release_hash" --install-dir "$install_directory" >"${test_root}/pin-no-version" 2>&1; then
    printf '%s\n' 'A caller pin without an explicit version was accepted.' >&2
    exit 1
fi
upper_pin=$(printf '%s' "$release_hash" | tr 'a-f' 'A-F')
sh "${repository_root}/scripts/install.sh" --version 1.2.3 --expected-sha256 "$upper_pin" --install-dir "${test_root}/pinned-install" --no-modify-path --no-completion >/dev/null
cmp "${test_root}/pinned-install/tadx" "${test_root}/tadx"

# A second installation can finish during this installer's download, before it takes the replacement lock.
race_install="${test_root}/race-install"
mkdir "$race_install"
sed 's/tadx test 1.2.3/tadx test 9.0.0/' "${test_root}/tadx" > "${test_root}/newer-tadx"
chmod 0755 "${test_root}/newer-tadx"
if command -v sha256sum >/dev/null 2>&1; then
    prior_hash=$(sha256sum "${test_root}/prior-tadx" | awk '{ print $1 }')
else
    prior_hash=$(shasum -a 256 "${test_root}/prior-tadx" | awk '{ print $1 }')
fi
cp "$TADX_TEST_GUIDANCE_LOG" "${test_root}/race-guidance-before"
cp "${home_directory}/.profile" "${test_root}/race-profile-before"
export TADX_TEST_REPLACE_TARGET="${race_install}/tadx"
export TADX_TEST_REPLACE_BINARY="${test_root}/newer-tadx"
for expected_current in "$prior_hash" absent; do
    rm -f "${race_install}/tadx"
    if [ "$expected_current" != absent ]; then cp "${test_root}/prior-tadx" "${race_install}/tadx"; fi
    if sh "${repository_root}/scripts/install.sh" --version 1.2.3 --expected-sha256 "$release_hash" --expected-current-sha256 "$expected_current" --install-dir "$race_install" >"${test_root}/race-error" 2>&1; then
        printf '%s\n' 'Installer replaced an executable created or changed during download.' >&2
        exit 1
    fi
    if ! grep -Fq 'installation target changed after preview' "${test_root}/race-error"; then cat "${test_root}/race-error" >&2; exit 1; fi
    cmp "${race_install}/tadx" "${test_root}/newer-tadx"
    [ "$("${race_install}/tadx")" = 'tadx test 9.0.0' ]
    cmp "$TADX_TEST_GUIDANCE_LOG" "${test_root}/race-guidance-before"
    cmp "${home_directory}/.profile" "${test_root}/race-profile-before"
    [ ! -e "${race_install}/.tadx-install.lock" ]
done
unset TADX_TEST_REPLACE_TARGET TADX_TEST_REPLACE_BINARY

# A conflicting owner wins over a stale precondition: checking the executable must happen under the lock.
mkdir "${race_install}/.tadx-install.lock"
printf '%s %s\n' "$$" "$(uname -n)" > "${race_install}/.tadx-install.lock/owner"
if sh "${repository_root}/scripts/install.sh" --version 1.2.3 --expected-current-sha256 "$prior_hash" --install-dir "$race_install" --no-modify-path --no-completion >"${test_root}/race-lock-error" 2>&1; then exit 1; fi
grep -Fq 'Another installer is using this directory' "${test_root}/race-lock-error"
if sh "${repository_root}/scripts/install.sh" uninstall --install-dir "$race_install" >"${test_root}/uninstall-lock-error" 2>&1; then
    printf '%s\n' 'Uninstall ignored a live installation lock.' >&2
    exit 1
fi
grep -Fq 'Another installer is using this directory' "${test_root}/uninstall-lock-error"
cmp "${race_install}/tadx" "${test_root}/newer-tadx"
cmp "${home_directory}/.profile" "${test_root}/race-profile-before"
rm -f "${race_install}/.tadx-install.lock/owner"
rmdir "${race_install}/.tadx-install.lock"

for invalid_current in '' not-a-digest ABC; do
    if sh "${repository_root}/scripts/install.sh" --expected-current-sha256 "$invalid_current" --install-dir "$race_install" >"${test_root}/current-invalid" 2>&1; then exit 1; fi
    grep -Fq -- '--expected-current-sha256 must be' "${test_root}/current-invalid"
done
if sh "${repository_root}/scripts/install.sh" uninstall --expected-current-sha256 absent --install-dir "$race_install" >"${test_root}/current-invalid" 2>&1; then exit 1; fi
grep -Fq 'applies only to installation' "${test_root}/current-invalid"
cmp "${race_install}/tadx" "${test_root}/newer-tadx"

# Matching existing bytes and explicit absence both allow replacement; uppercase hashes are accepted.
cp "${test_root}/prior-tadx" "${race_install}/tadx"
upper_prior_hash=$(printf '%s' "$prior_hash" | tr 'a-f' 'A-F')
sh "${repository_root}/scripts/install.sh" --version 1.2.3 --expected-current-sha256 "$upper_prior_hash" --install-dir "$race_install" --no-modify-path --no-completion >/dev/null
cmp "${race_install}/tadx" "${test_root}/tadx"
rm "${race_install}/tadx"
sh "${repository_root}/scripts/install.sh" --version 1.2.3 --expected-current-sha256 absent --install-dir "$race_install" --no-modify-path --no-completion >/dev/null
cmp "${race_install}/tadx" "${test_root}/tadx"

# A redirected directory must not satisfy a captured fingerprint through another filesystem location.
ln -s "$race_install" "${test_root}/redirected-install"
if [ -L "${test_root}/redirected-install" ]; then
    if sh "${repository_root}/scripts/install.sh" --version 1.2.3 --expected-current-sha256 "$release_hash" --install-dir "${test_root}/redirected-install" --no-modify-path --no-completion >"${test_root}/redirected-error" 2>&1; then exit 1; fi
    grep -Fq 'installation directory is redirected by a link' "${test_root}/redirected-error"
else
    printf '%s\n' 'Directory link check skipped: this shell copies link targets instead of creating native links.'
fi
cmp "${race_install}/tadx" "${test_root}/tadx"

export TADX_TEST_GUIDANCE_FAIL=1
if sh "${repository_root}/scripts/install.sh" --version 1.2.3 --install-dir "$install_directory" --no-modify-path --no-completion >"${test_root}/guidance-failure" 2>&1; then
    printf '%s\n' 'Guidance failure incorrectly succeeded.' >&2
    exit 1
fi
unset TADX_TEST_GUIDANCE_FAIL
grep -Fq 'Guidance installation failed.' "${test_root}/guidance-failure"
assert_policy_preserved
cmp "${install_directory}/tadx" "${test_root}/prior-tadx"
[ "$("${install_directory}/tadx")" = 'tadx test 0.9.0' ]
[ "$(grep -c '# tadx-installer-path' "${home_directory}/.profile")" -eq 1 ]
grep -Fq 'auth status --hostname github.com' "$TADX_TEST_GH_LOG"
grep -Fq 'release download' "$TADX_TEST_GH_LOG"
[ ! -e "$TADX_TEST_CURL_LOG" ]

export TADX_TEST_GH_AUTH='fail'
PATH="${install_directory}:${PATH}" sh "${repository_root}/scripts/install.sh" install --version 1.2.3 --install-dir "$install_directory" >/dev/null
assert_policy_preserved
[ "$(grep -c '# tadx-installer-path' "${home_directory}/.profile")" -eq 1 ]
[ -s "$TADX_TEST_CURL_LOG" ]

mkdir -p "${home_directory}/.config/tadx" "${home_directory}/.codex/skills/tadx"
printf '%s\n' preserved > "${home_directory}/.config/tadx/config.yaml"
printf '%s\n' preserved > "${home_directory}/.codex/skills/tadx/SKILL.md"
sh "${repository_root}/scripts/install.sh" uninstall --install-dir "$install_directory" >/dev/null
assert_policy_preserved
[ ! -e "${install_directory}/tadx" ]
[ "$(grep -c '# tadx-installer-path' "${home_directory}/.profile" || true)" -eq 0 ]
[ -f "${home_directory}/.config/tadx/config.yaml" ]
[ -f "${home_directory}/.codex/skills/tadx/SKILL.md" ]

if sh "${repository_root}/scripts/install.sh" install --version '../unsafe' --install-dir "$install_directory" >/dev/null 2>&1; then
    printf '%s\n' 'Expected an unsafe version to fail.' >&2
    exit 1
fi

for completion_shell in bash zsh fish; do
    export SHELL="/bin/$completion_shell"
    case "$completion_shell" in
        bash) completion_profile="${home_directory}/.bashrc" ;;
        zsh) export ZDOTDIR="${home_directory}/custom-zsh"; completion_profile="${ZDOTDIR}/.zshrc" ;;
        fish) export XDG_CONFIG_HOME="${home_directory}/custom-config"; completion_profile="${XDG_CONFIG_HOME}/fish/config.fish" ;;
    esac
    mkdir -p "$(dirname "$completion_profile")"
    printf '%s\n' '# user configuration' > "$completion_profile"
    sh "${repository_root}/scripts/install.sh" --install-dir "$install_directory" >/dev/null
    grep -Fq "completion $completion_shell" "$completion_profile"
    [ "$(grep -c '# tadx-installer-completion' "$completion_profile")" -eq 1 ]
    [ "$(cat "${completion_profile}.tadx-backup")" = '# user configuration' ]
    cp "$completion_profile" "${test_root}/first-profile"
    sh "${repository_root}/scripts/install.sh" --install-dir "$install_directory" >/dev/null
    cmp "$completion_profile" "${test_root}/first-profile"
    if [ "$completion_shell" = bash ]; then
        bash -n "$completion_profile"
        bash -c '. "$1"' bash "$completion_profile"
    fi
    sh "${repository_root}/scripts/install.sh" uninstall --install-dir "$install_directory" >/dev/null
    [ "$(cat "$completion_profile")" = '# user configuration' ]
    sh "${repository_root}/scripts/install.sh" --install-dir "$install_directory" --no-modify-path --no-completion >/dev/null
    [ "$(cat "$completion_profile")" = '# user configuration' ]
done

# Replacing either marker must keep a managed dotfile linked to its source.
export SHELL='/bin/bash'
linked_home="${test_root}/linked-home"
mkdir -p "$linked_home/dot files"
linked_source="$linked_home/dot files/bashrc"
printf '%s\n' '# managed configuration' > "$linked_source"
ln -s 'dot files/bashrc' "$linked_home/.bashrc"
if [ -L "$linked_home/.bashrc" ]; then
    for action in install install uninstall; do
        HOME="$linked_home" sh "${repository_root}/scripts/install.sh" "$action" --install-dir "$install_directory" >/dev/null
        if [ ! -L "$linked_home/.bashrc" ]; then
            printf '%s\n' "$action replaced the linked Bash profile." >&2
            exit 1
        fi
        if [ "$action" = install ]; then
            [ "$(grep -c '# tadx-installer-path' "$linked_source")" -eq 1 ]
            [ "$(grep -c '# tadx-installer-completion' "$linked_source")" -eq 1 ]
        fi
    done
    [ "$(cat "$linked_source")" = '# managed configuration' ]
    cmp "$linked_source" "$linked_home/.bashrc.tadx-backup"

    # An existing link chain may point to a profile the installer must create.
    rm "$linked_source"
    ln -s "$linked_home/new profile" "$linked_source"
    HOME="$linked_home" sh "${repository_root}/scripts/install.sh" --install-dir "$install_directory" >/dev/null
    [ -L "$linked_home/.bashrc" ]
    [ -L "$linked_source" ]
    grep -Fq '# tadx-installer-path' "$linked_home/new profile"
else
    printf '%s\n' 'Profile link check skipped: this shell copies link targets instead of creating native links.'
fi

# A failed lookup must leave both hooks intact. A missing installation still allows cleanup.
blocked_parent="${test_root}/blocked"
blocked_install="${blocked_parent}/nested/bin"
lookup_home="${test_root}/lookup-home"
mkdir -p "$blocked_install" "$lookup_home"
cp "${test_root}/tadx" "$blocked_install/tadx"
printf '%s\n' '# user configuration' '# tadx-installer-path' '# tadx-installer-completion' > "$lookup_home/.bashrc"
cp "$lookup_home/.bashrc" "${test_root}/lookup-before"
chmod 000 "$blocked_parent"
if [ ! -x "$blocked_parent" ]; then
    result=0
    HOME="$lookup_home" sh "${repository_root}/scripts/install.sh" uninstall --install-dir "$blocked_install" >"${test_root}/lookup-output" 2>"${test_root}/lookup-error" || result=$?
    chmod 0700 "$blocked_parent"
    if [ "$result" -eq 0 ] || grep -Fq 'TADX was removed' "${test_root}/lookup-output"; then
        printf '%s\n' 'Uninstall reported success for an inaccessible installation.' >&2
        exit 1
    fi
    grep -Fq "$blocked_install" "${test_root}/lookup-error"
    cmp "$blocked_install/tadx" "${test_root}/tadx"
    cmp "$lookup_home/.bashrc" "${test_root}/lookup-before"
else
    chmod 0700 "$blocked_parent"
    printf '%s\n' 'Permission check skipped: this account can traverse mode 000 directories.'
fi
HOME="$lookup_home" sh "${repository_root}/scripts/install.sh" uninstall --install-dir "$lookup_home/missing/bin" >/dev/null
[ ! -e "$lookup_home/missing" ]
[ "$(cat "$lookup_home/.bashrc")" = '# user configuration' ]

# Finish a first install after ls observes absence, before uninstall gets that result.
TADX_TEST_REAL_LS=$(command -v ls)
export TADX_TEST_REAL_LS
export TADX_TEST_INSTALLER="${repository_root}/scripts/install.sh"
cat > "${fake_bin}/ls" <<'EOF'
#!/bin/sh
if "$TADX_TEST_REAL_LS" "$@"; then exit 0; else status=$?; fi
if [ -f "$HOME/defer-install" ]; then
    rm "$HOME/defer-install"
else
    if [ -L "$HOME/.zshrc" ]; then export SHELL=/bin/zsh ZDOTDIR="$HOME"; fi
    sh "$TADX_TEST_INSTALLER" --version 1.2.3 --install-dir "$2" >"$HOME/attempt" 2>&1
fi
exit "$status"
EOF
chmod 0755 "${fake_bin}/ls"
first_install="$lookup_home/missing/bin"
if HOME="$lookup_home" sh "$TADX_TEST_INSTALLER" uninstall --install-dir "$first_install" >"${test_root}/overlap" 2>&1; then
    printf '%s\n' 'Uninstall reported success after a concurrent first install.' >&2
    exit 1
fi
grep -Fq 'appeared during uninstall' "${test_root}/overlap"
[ -x "$first_install/tadx" ]
grep -Fq '# tadx-installer-path' "$lookup_home/.bashrc"
grep -Fq '# tadx-installer-completion' "$lookup_home/.bashrc"
HOME="$lookup_home" sh "$TADX_TEST_INSTALLER" uninstall --install-dir "$first_install" >/dev/null
[ "$(cat "$lookup_home/.bashrc")" = '# user configuration' ]

# If the first install starts after the second lookup, it must respect the profile lock.
check_profile_contention() {
    cp "${test_root}/lookup-before" "$lookup_home/.bashrc"
    rm -f "$lookup_home/attempt"
    touch "$lookup_home/defer-install"
    HOME="$lookup_home" sh "$TADX_TEST_INSTALLER" uninstall --install-dir "$first_install" >/dev/null
    if ! grep -Fq 'Another installer is using this directory' "$lookup_home/attempt"; then
        cat "$lookup_home/attempt" >&2
        exit 1
    fi
    [ ! -e "$first_install/tadx" ]
    [ ! -e "$first_install/.tadx-install.lock" ]
    [ "$(cat "$lookup_home/.bashrc")" = '# user configuration' ]
    HOME="$lookup_home" sh "$TADX_TEST_INSTALLER" --version 1.2.3 --install-dir "$first_install" >/dev/null
    [ -x "$first_install/tadx" ]
    HOME="$lookup_home" sh "$TADX_TEST_INSTALLER" uninstall --install-dir "$first_install" >/dev/null
    [ ! -e "$first_install" ]
}
check_profile_contention
# A different shell can reach that same profile through a relative link.
(cd "$lookup_home" && ln -s .bashrc .zshrc)
if [ -L "$lookup_home/.zshrc" ]; then
    check_profile_contention
else
    printf '%s\n' 'Linked profile contention check skipped: this shell copies link targets.'
fi
rm "${fake_bin}/ls"

# Neither action needs to write beside an unmarked profile when PATH is set
# and the shell has no completion hook.
(
    HOME="${test_root}/read-only-home"
    SHELL=/bin/sh
    bin="${test_root}/on-path"
    PATH="${bin}:$PATH"
    mkdir "$HOME"
    printf '%s\n' '# user configuration' > "$HOME/.profile"
    trap 'chmod 0700 "$HOME"' EXIT
    chmod 0555 "$HOME"
    if [ ! -w "$HOME" ]; then
        sh "$TADX_TEST_INSTALLER" --install-dir "$bin" >"${test_root}/skip-output"
        grep -Fq 'Completion setup skipped' "${test_root}/skip-output"
        [ -x "$bin/tadx" ]
        sh "$TADX_TEST_INSTALLER" uninstall --install-dir "$bin" >/dev/null
        [ ! -e "$bin/tadx" ]
        [ "$(cat "$HOME/.profile")" = '# user configuration' ]
    else
        printf '%s\n' 'Permission check skipped: this account can write to mode 0555 directories.'
    fi
)

# Uninstall with completion disabled must leave even an installer-marked profile byte-for-byte intact.
no_completion_home="${test_root}/no-completion-home"
no_completion_install_directory="${no_completion_home}/install space"
mkdir -p "$no_completion_install_directory"
export HOME="$no_completion_home"
export SHELL='/bin/bash'
no_completion_profile="${HOME}/.bashrc"
no_completion_binary="${no_completion_install_directory}/tadx"
printf '%s\n' '# before' "[ ! -x '${no_completion_binary}' ] || source <('${no_completion_binary}' completion bash) # tadx-installer-completion" '# after' > "$no_completion_profile"
printf '%s\n' '#!/bin/sh' 'exit 0' > "$no_completion_binary"
chmod 0755 "$no_completion_binary"
touch -t 200001010000 "$no_completion_profile"
cp "$no_completion_profile" "${test_root}/no-completion-profile.original"
no_completion_mtime=$(file_mtime "$no_completion_profile")
[ ! -e "${no_completion_profile}.tadx-backup" ]
mkdir "${no_completion_profile}.tadx-install.lock"
sh "${repository_root}/scripts/install.sh" uninstall --install-dir "$no_completion_install_directory" --no-modify-path --no-completion >/dev/null
cmp "$no_completion_profile" "${test_root}/no-completion-profile.original"
[ "$(file_mtime "$no_completion_profile")" = "$no_completion_mtime" ]
[ ! -e "${no_completion_profile}.tadx-backup" ]
[ ! -e "$no_completion_binary" ]
[ ! -d "$no_completion_install_directory" ]
sh "${repository_root}/scripts/install.sh" uninstall --install-dir "$no_completion_install_directory" --no-modify-path --no-completion >/dev/null
[ ! -d "$no_completion_install_directory" ]

rmdir "${no_completion_profile}.tadx-install.lock"

missing_profile_home="${test_root}/no-completion-missing-home"
mkdir -p "$missing_profile_home"
export HOME="$missing_profile_home"
missing_profile="${HOME}/.bashrc"
missing_profile_install="${test_root}/no-completion-missing-install"
mkdir -p "$missing_profile_install"
printf '%s\n' '#!/bin/sh' 'exit 0' > "${missing_profile_install}/tadx"
chmod 0755 "${missing_profile_install}/tadx"
[ ! -e "$missing_profile" ]
sh "${repository_root}/scripts/install.sh" uninstall --install-dir "$missing_profile_install" --no-modify-path --no-completion >/dev/null
[ ! -e "$missing_profile" ]
[ ! -e "${missing_profile}.tadx-backup" ]
[ ! -e "${missing_profile_install}/tadx" ]

# Planted links at the former PID-based staging and backup names must not receive the binary.
planted_install="${test_root}/planted-install"
mkdir -p "$planted_install"
printf '%s\n' '#!/bin/sh' 'exit 0' > "${planted_install}/tadx"
chmod 0755 "${planted_install}/tadx"
printf '%s\n' sentinel > "${test_root}/planted-sentinel"
# The inner shell keeps its PID through exec, so $$ is the installer PID.
# shellcheck disable=SC2016
sh -c 'ln -s "$1" "$2/.tadx.new.$$"; ln -s "$1" "$2/.tadx.backup.$$"; exec sh "$3" --version 1.2.3 --install-dir "$2" --no-modify-path --no-completion' sh "${test_root}/planted-sentinel" "$planted_install" "${repository_root}/scripts/install.sh" >/dev/null
[ "$(cat "${test_root}/planted-sentinel")" = sentinel ]
[ "$("${planted_install}/tadx")" = 'tadx test 1.2.3' ]

lock_install="${test_root}/lock-install"
lock_path="${lock_install}/.tadx-install.lock"
lock_host=$(uname -n)
mkdir -p "$lock_install"
# Installers never move or remove an existing lock; an abandoned one is only diagnosed.
expect_lock_respected() {
    lock_record=$(cat "${lock_path}/owner" 2>/dev/null || printf '%s' missing)
    if sh "${repository_root}/scripts/install.sh" --version 1.2.3 --install-dir "$lock_install" --no-modify-path --no-completion >/dev/null 2>"${test_root}/lock-error"; then
        printf '%s\n' "Installer ignored a lock it must respect: $1" >&2
        exit 1
    fi
    if ! grep -Fq "$2" "${test_root}/lock-error"; then
        printf '%s\n' "Installer reported the wrong lock state for $1:" >&2
        cat "${test_root}/lock-error" >&2
        exit 1
    fi
    [ -d "$lock_path" ]
    [ "$(cat "${lock_path}/owner" 2>/dev/null || printf '%s' missing)" = "$lock_record" ]
    for lock_remnant in "$lock_install"/.tadx-install.stale.*; do
        if [ -e "$lock_remnant" ]; then
            printf '%s\n' "Lock remnants were left behind: $1" >&2
            exit 1
        fi
    done
}
in_use='Another installer is using this directory.'
abandoned='A previous installer exited without releasing this directory.'

# This test shell is a live owner.
mkdir "$lock_path"
printf '%s %s\n' "$$" "$lock_host" > "${lock_path}/owner"
expect_lock_respected 'live owner' "$in_use"
rm -rf "$lock_path"

sh -c 'exit 0' &
exited_pid=$!
wait "$exited_pid"
mkdir "$lock_path"
printf '%s %s\n' "$exited_pid" "$lock_host" > "${lock_path}/owner"
expect_lock_respected 'exited owner' "$abandoned"
rm -rf "$lock_path"

mkdir "$lock_path"
printf '%s %s\n' "$exited_pid" 'another-host' > "${lock_path}/owner"
expect_lock_respected 'owner on another host' "$in_use"
rm -rf "$lock_path"

mkdir "$lock_path"
printf '%s\n' 'not a pid' > "${lock_path}/owner"
expect_lock_respected 'recent lock with an unreadable owner' "$in_use"
rm -rf "$lock_path"

mkdir "$lock_path"
expect_lock_respected 'recent lock without an owner' "$in_use"
touch -t 200001010000 "$lock_path"
expect_lock_respected 'old lock without an owner' "$abandoned"
rm -rf "$lock_path"

# After the lock is removed by hand, the next installer acquires and releases it.
sh "${repository_root}/scripts/install.sh" --version 1.2.3 --install-dir "$lock_install" --no-modify-path --no-completion >/dev/null
[ ! -e "$lock_path" ]

# A signal must enter rollback and exit while the original installation lock
# still excludes a real retry. Exercise both a prior binary and first install.
real_mv=$(command -v mv)
real_rm=$(command -v rm)
export TADX_TEST_REAL_MV="$real_mv" TADX_TEST_REAL_RM="$real_rm"
cat > "${test_root}/tadx" <<'EOF'
#!/bin/sh
if [ "${1:-}" = agent ] && [ "${TADX_TEST_INTERRUPT_SETUP:-0}" = 1 ]; then
    read -r installer_pid ignored_host < "${TADX_TEST_ROLLBACK_DIRECTORY}/.tadx-install.lock/owner"
    kill -TERM "$installer_pid"
    exit 0
fi
printf '%s\n' 'tadx test 1.2.3'
EOF
chmod 0755 "${test_root}/tadx"
tar -czf "${release_directory}/tadx_1.2.3_linux_amd64.tar.gz" -C "$test_root" tadx
if command -v sha256sum >/dev/null 2>&1; then
    signal_hash=$(sha256sum "${release_directory}/tadx_1.2.3_linux_amd64.tar.gz" | awk '{ print $1 }')
else
    signal_hash=$(shasum -a 256 "${release_directory}/tadx_1.2.3_linux_amd64.tar.gz" | awk '{ print $1 }')
fi
printf '%s  %s\n' "$signal_hash" 'tadx_1.2.3_linux_amd64.tar.gz' > "${release_directory}/checksums.txt"
cat > "${fake_bin}/check-rollback-lock" <<'EOF'
#!/bin/sh
set -eu
[ -d "${TADX_TEST_ROLLBACK_DIRECTORY}/.tadx-install.lock" ] || exit 91
if TADX_TEST_INTERRUPT_SETUP=0 sh "$TADX_TEST_INSTALLER" --version 1.2.3 --install-dir "$TADX_TEST_ROLLBACK_DIRECTORY" --no-modify-path --no-completion >"${TADX_TEST_ROLLBACK_DIRECTORY}/retry-output" 2>&1; then
    printf '%s\n' 'A retry overlapped rollback.' >&2
    exit 92
fi
grep -Fq 'Another installer is using this directory.' "${TADX_TEST_ROLLBACK_DIRECTORY}/retry-output"
: > "${TADX_TEST_ROLLBACK_DIRECTORY}/rollback-checked"
EOF
cat > "${fake_bin}/mv" <<'EOF'
#!/bin/sh
case "${2:-}" in
    */.tadx.backup.*) check-rollback-lock || exit $? ;;
esac
exec "$TADX_TEST_REAL_MV" "$@"
EOF
cat > "${fake_bin}/rm" <<'EOF'
#!/bin/sh
if [ "${2:-}" = "${TADX_TEST_ROLLBACK_DIRECTORY}/tadx" ]; then check-rollback-lock || exit $?; fi
exec "$TADX_TEST_REAL_RM" "$@"
EOF
chmod 0755 "${fake_bin}/check-rollback-lock" "${fake_bin}/mv" "${fake_bin}/rm"
for installation in update first; do
    export TADX_TEST_ROLLBACK_DIRECTORY="${test_root}/signal-${installation}"
    mkdir -p "$TADX_TEST_ROLLBACK_DIRECTORY"
    if [ "$installation" = update ]; then
        printf '%s\n' '#!/bin/sh' 'printf "%s\n" prior-version' > "${TADX_TEST_ROLLBACK_DIRECTORY}/tadx"
        chmod 0755 "${TADX_TEST_ROLLBACK_DIRECTORY}/tadx"
    fi
    if TADX_TEST_INTERRUPT_SETUP=1 sh "$TADX_TEST_INSTALLER" --version 1.2.3 --install-dir "$TADX_TEST_ROLLBACK_DIRECTORY" --no-modify-path --no-completion >"${TADX_TEST_ROLLBACK_DIRECTORY}/signal-output" 2>&1; then
        printf '%s\n' 'The interrupted installer continued after its signal.' >&2
        exit 1
    fi
    [ -f "${TADX_TEST_ROLLBACK_DIRECTORY}/rollback-checked" ]
    [ ! -d "${TADX_TEST_ROLLBACK_DIRECTORY}/.tadx-install.lock" ]
    if [ "$installation" = update ]; then
        [ "$("${TADX_TEST_ROLLBACK_DIRECTORY}/tadx")" = prior-version ]
    else
        [ ! -e "${TADX_TEST_ROLLBACK_DIRECTORY}/tadx" ]
    fi
    TADX_TEST_INTERRUPT_SETUP=0 sh "$TADX_TEST_INSTALLER" --version 1.2.3 --install-dir "$TADX_TEST_ROLLBACK_DIRECTORY" --no-modify-path --no-completion >/dev/null
    [ "$("${TADX_TEST_ROLLBACK_DIRECTORY}/tadx")" = 'tadx test 1.2.3' ]
done

printf '%s\n' 'install.sh tests passed'
