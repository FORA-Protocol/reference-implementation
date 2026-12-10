# Sourced by the e2e stack's one-shots that write certificates and keys. Every
# file is written new: one left by an earlier run would keep its mode under ">".

# install_public <source> <target>: a certificate, readable by everyone.
install_public() {
    rm -f "$2"
    cat "$1" > "$2"
    chmod 0444 "$2"
}

# install_key <source> <target> <owner>: a private key, written owner-only,
# then given to <owner>, then made read-only for that user alone.
install_key() {
    rm -f "$2"
    (umask 077 && cat "$1" > "$2")
    chown "$3" "$2"
    chmod 0400 "$2"
}
