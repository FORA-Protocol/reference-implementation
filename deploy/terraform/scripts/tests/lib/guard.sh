# Helpers the shell guard tests in this directory share. Sourced, not run.

# mode FILE — FILE's permission bits in octal, on GNU and BSD stat alike.
mode() { stat -c '%a' "$1" 2>/dev/null || stat -f '%Lp' "$1"; }

# link_owner_stub CHOWN_DIR [STAT_DIR] — puts lib/owner-stub.py in CHOWN_DIR as
# chown, and in STAT_DIR (CHOWN_DIR when omitted) as stat. A script under test
# gives its credentials files to root:65532, which only root may do; a test that
# runs it as an ordinary user gets chown recorded instead, and reads the
# recorded owner back through that stat (owner-stub.py says how).
link_owner_stub() {
    local stub
    stub="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/owner-stub.py"
    ln -s "${stub}" "$1/chown"
    ln -s "${stub}" "${2:-$1}/stat"
}
