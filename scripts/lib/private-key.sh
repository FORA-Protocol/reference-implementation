# How the repository's shell scripts and its e2e stack write and keep a private
# key.
# Sourced, not run, by each of them, from the checkout or from a container that
# mounts this file at /scripts/lib/private-key.sh, so a script beside it (two or
# three levels down) finds it at the same relative path in both places. POSIX
# sh, for the alpine images that run some of those scripts. On a deployed host
# the Zitadel bootstrap's containers are the ones that source it:
# bootstrap-identity.sh uploads this file to the host and mounts that copy into
# the bootstrap containers it runs, and seat-setup.sh mounts the same copy to
# create a further seat's console client, and stops its setup (exit 2) when the
# copy is missing.
# The Python writers write a key through ed25519_keys.write_kept_key and keep
# one through read_kept_key, by the same rule for a private key.
#
# Two kinds of private key file, each with one owner and one mode:
#   a private key, held by the user who runs the script: owner-only, mode
#   PRIVATE_KEY_MODE;
#   a service key, which a service reads: root owns it and the services' group
#   reads it (SERVICE_KEY_OWNER, mode SERVICE_KEY_MODE), so the service cannot
#   write the key it reads. The production host gives the keys it delivers the
#   same owner and mode, and the e2e seat copies have it too.
#
# write_private_key PATH COMMAND [ARG...]
#   Runs COMMAND, which writes the key to its standard output, into PATH,
#   owner-only from its first byte. The key goes to a new file beside PATH,
#   which mktemp creates exclusively, owner-only, so nothing already at its name
#   can receive the key, and that file is renamed over PATH only once it is
#   whole and of PRIVATE_KEY_MODE. Writing straight to PATH under umask 077
#   does not do this: a umask applies only to a file being created, and openssl
#   keeps the mode of a file it overwrites. The rename replaces whatever was at
#   PATH, a file of another mode or a link included, so no earlier file's mode
#   survives, and an interrupted run never leaves a partial key at PATH. A
#   directory at PATH, or a link to one, is refused: a rename would put the key
#   inside it. The function fails, leaving PATH as it was and no temporary
#   file, when PATH is a directory, COMMAND fails or the key is not of
#   PRIVATE_KEY_MODE.
#
# write_service_key PATH COMMAND [ARG...]
#   write_private_key, for a service key: the new file is given to
#   SERVICE_KEY_OWNER and opened to the group (SERVICE_KEY_MODE) while it is
#   still empty, before the key is written into it, so a key that cannot be
#   given to root and the group never takes the name. Only root can give a file
#   to root, so it fails for anyone else.
#
# private_key_present PATH
# service_key_present PATH
#   Whether a script that keeps its key across runs has one to keep. Returns 0
#   when PATH is a non-empty regular file this user can read, of
#   PRIVATE_KEY_MODE (for a service key, of SERVICE_KEY_MODE and
#   SERVICE_KEY_OWNER instead), and 1 when nothing is at PATH, so the caller
#   writes one. Anything else at PATH stops the script with exit 1 and a
#   message that says what to do: a key of another mode or owner (set them if
#   it is the right key, or remove it), one this user cannot read, an empty
#   file, or something that is not a regular file, a link or a FIFO among them
#   (remove it). A key some run left readable by others is
#   then never kept silently.
#
# service_key_current PATH
#   service_key_present, asked without stopping the script: 0 when the keep
#   check would keep the file at PATH, 1 for anything else, with nothing
#   printed. For a caller that writes the file again when it is not, because it
#   can derive the content again (the Zitadel bootstrap's credentials files),
#   rather than keeping a key.
#
# ensure_private_key PATH COMMAND [ARG...]
# ensure_service_key PATH COMMAND [ARG...]
#   Keep the key at PATH if the keep check accepts it, or write one with
#   COMMAND, and say which on standard output ("kept existing PATH" or "wrote
#   PATH"). The one keep-or-write step every script that keeps its key uses.

PRIVATE_KEY_MODE=600
SERVICE_KEY_OWNER=0:65532
SERVICE_KEY_MODE=640

_private_key_mode() {
    stat -c '%a' "$1" 2>/dev/null || stat -f '%Lp' "$1"
}

_private_key_owner() {
    stat -c '%u:%g' "$1" 2>/dev/null || stat -f '%u:%g' "$1"
}

write_private_key() {
    _write_key write_private_key "" "$PRIVATE_KEY_MODE" "$@"
}

write_service_key() {
    _write_key write_service_key "$SERVICE_KEY_OWNER" "$SERVICE_KEY_MODE" "$@"
}

# _write_key NAME OWNER MODE PATH COMMAND...: the one writer behind both kinds.
# NAME is the public function the caller called, which every message names.
_write_key() {
    _wk_name="$1"
    _wk_owner="$2"
    _wk_mode="$3"
    _wk_path="$4"
    shift 4
    if [ -d "$_wk_path" ]; then
        echo "$_wk_name: $_wk_path is a directory, so no key can be written there: remove it and run again" >&2
        return 1
    fi
    # mktemp creates the new file exclusively (O_EXCL), owner-only, as a regular
    # file of the caller's: nothing already at the name, a link included, can
    # receive the key. While it is still empty it is given its kind's owner and
    # mode; only then is the key written into it.
    if ! _wk_tmp="$(mktemp "$_wk_path.XXXXXX")"; then
        echo "$_wk_name: could not create a file beside $_wk_path" >&2
        return 1
    fi
    if [ -n "$_wk_owner" ] && ! chown "$_wk_owner" "$_wk_tmp"; then
        rm -f "$_wk_tmp"
        echo "$_wk_name: could not give $_wk_path to $_wk_owner, so it is not written" >&2
        return 1
    fi
    if ! chmod "$_wk_mode" "$_wk_tmp"; then
        rm -f "$_wk_tmp"
        echo "$_wk_name: could not set $_wk_path to mode $_wk_mode, so it is not written" >&2
        return 1
    fi
    if ! "$@" >"$_wk_tmp"; then
        rm -f "$_wk_tmp"
        echo "$_wk_name: could not write $_wk_path" >&2
        return 1
    fi
    _wk_made="$(_private_key_mode "$_wk_tmp")"
    if [ "$_wk_made" != "$_wk_mode" ]; then
        rm -f "$_wk_tmp"
        echo "$_wk_name: $_wk_path came out mode $_wk_made, not $_wk_mode" >&2
        return 1
    fi
    mv -f "$_wk_tmp" "$_wk_path"
}

ensure_private_key() {
    if private_key_present "$1"; then
        echo "kept existing $1"
    else
        write_private_key "$@" && echo "wrote $1"
    fi
}

ensure_service_key() {
    if service_key_present "$1"; then
        echo "kept existing $1"
    else
        write_service_key "$@" && echo "wrote $1"
    fi
}

private_key_present() {
    _key_present private_key_present "$1" "$PRIVATE_KEY_MODE" ""
}

service_key_present() {
    _key_present service_key_present "$1" "$SERVICE_KEY_MODE" "$SERVICE_KEY_OWNER"
}

service_key_current() {
    # A subshell, so the keep check's exit on a file it refuses ends only it.
    (service_key_present "$1") 2>/dev/null
}

# _key_present NAME PATH MODE OWNER: the one keep check behind both kinds. NAME is
# the public function the caller called, which every message names.
_key_present() {
    _kp_name="$1"
    shift
    _kp_path="$1"
    if [ ! -e "$_kp_path" ] && [ ! -L "$_kp_path" ]; then
        return 1
    fi
    if [ -L "$_kp_path" ]; then
        echo "$_kp_name: $_kp_path is a link, so it is no key to keep: remove it and run again" >&2
        exit 1
    fi
    if [ ! -f "$_kp_path" ] || [ ! -s "$_kp_path" ]; then
        echo "$_kp_name: $_kp_path is empty or not a regular file, so it is no key to keep: remove it and run again" >&2
        exit 1
    fi
    if [ ! -r "$_kp_path" ]; then
        echo "$_kp_name: $_kp_path cannot be read by this user: make it readable to this user if it is the right key, or remove it, and run again" >&2
        exit 1
    fi
    _kp_mode="$(_private_key_mode "$_kp_path")"
    if [ "$_kp_mode" != "$2" ]; then
        echo "$_kp_name: $_kp_path is mode $(printf '%04d' "$_kp_mode"); this key is kept only at 0$2: set its mode to 0$2 if it is the right key, or remove it, and run again" >&2
        exit 1
    fi
    if [ -n "$3" ] && [ "$(_private_key_owner "$_kp_path")" != "$3" ]; then
        echo "$_kp_name: $_kp_path is owned by $(_private_key_owner "$_kp_path"); this key is kept only as $3: give it to $3 if it is the right key, or remove it, and run again" >&2
        exit 1
    fi
}
