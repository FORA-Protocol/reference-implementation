"""The key-file guard's shell cases: each form it refuses and each it passes.

The rules are in the docstring of ``test_guards_key_files``, which reads every
script with the same scanner; these rows hold the scanner to those rules, one
form at a time. This file is one of the guard's own files, which the scan skips,
because its rows spell the forms the guard refuses.
"""

from __future__ import annotations

import pytest

from .chmod_scan_shell import _shell_findings

pytestmark = pytest.mark.stack_isolation("isolated")

_K = 'openssl genpkey -out "$key"\n'
_SHELL_REFUSED = {
    "octal": _K + 'chmod 0600 "$key"',
    "three-digit octal": _K + 'chmod 640 "$key"',
    "symbolic go-rwx": _K + 'chmod go-rwx "$key"',
    "symbolic assignment": _K + 'chmod u=rw,go= "$key"',
    "symbolic without who": _K + 'chmod -r "$key"',
    "a variable mode": _K + 'chmod "$mode" "$key"',
    "a substituted mode": _K + 'chmod "$(get_mode)" "$key"',
    "an option": 'mkdir -p "$dir"\nchmod -R 0700 "$dir"',
    "a substitution made and restricted": 'mkdir -p "$(dirname "$key")"\nchmod 0700 "$(dirname "$key")"',
    "sudo": 'sudo chmod 600 "$key"',
    "find -exec": 'find "$dir" -type f -exec chmod 0640 {} +',
    "find -exec widening": 'find "$dir" -type f -exec chmod 0644 {} +',
    "xargs": "ls | xargs chmod 644",
    "inside a substitution": 'x="$(chmod 644 "$key")"',
    "python3 -c": "python3 -c 'import os; os.chmod(\"k\", 0o600)'",
    "a trailing comment": 'echo hi # chmod 0600 "$key"',
    "a path written on a mkdir line": 'mkdir -p "$d" && echo s > "$key"\nchmod 0600 "$key"',
    "mkdir of a substitution": 'mkdir -p "$(dirname "$key")"\necho s > "$key"\nchmod 0600 "$key"',
    "mkdir inside a string": 'echo "run: mkdir $key"\necho s > "$key"\nchmod 0600 "$key"',
    "mkdir after the chmod": 'chmod 0700 "$dir"\nmkdir -p "$dir"',
    "umask 077 for another file": '(umask 077 && echo s > "$other")\nchmod 0600 "$key"',
    "umask 077 for a longer path": '(umask 077 && echo s > "$key.tmp")\nchmod 0600 "$key"',
    "umask 077 for a longer name": '(umask 077 && echo s > "$key_old")\nchmod 0600 "$key"',
    "umask 077 reading the target": '(umask 077 && cp "$key" "$backup")\nchmod 0600 "$key"',
    "a write after the umask subshell": '(umask 077) && echo s > "$key"\nchmod 0600 "$key"',
    "the chmod before the umask write": 'chmod 0600 "$key"\n(umask 077 && echo s > "$key")',
    "widening a file created owner-only": '(umask 077 && openssl genpkey -out "$key")\nchmod 0644 "$key"',
    "a variable mode after an owner-only write": '(umask 077; printf s | tee "$key")\nchmod "$mode" "$key"',
    "a heredoc that is not Python": 'cat <<EOF\nchmod 0600 "$key"\nEOF',
    "a heredoc with a shell variable": "python3 - <<PY\nimport os\nos.chmod(${KEY}, 0o600)\nPY",
    "a double-quoted delimiter": 'python3 - <<"PY"\nimport os\nos.chmod(k, 0o600)\nPY',
    "a tab-indented <<- heredoc": "f() {\n\tpython3 - <<-'PY'\n\timport os\n\tos.chmod(k, 0o600)\n\tPY\n}",
    "an unclosed heredoc": 'cat <<EOF\nmkdir -p "$dir"\nchmod 0700 "$dir"',
    "a remote command": '"${SSH_CMD[@]}" "sudo chmod 0600 /opt/key"',
    "0611, execute left": _K + 'chmod 0611 "$key"',
    "0622, write left": _K + 'chmod 0622 "$key"',
    "0711": _K + 'chmod 0711 "$key"',
    "go=x": _K + 'chmod go=x "$key"',
    "go=w": _K + 'chmod go=w "$key"',
    "go-r+x": _K + 'chmod go-r+x "$key"',
    "a heredoc opener in a quoted word": _K + 'echo "<<true"\n"chmod" "0600" "$key"\ntrue',
    "a heredoc opener in a comment": _K + 'echo hi # <<true\n"chmod" "0600" "$key"\ntrue',
    "a string statement in a Python heredoc": "python3 - <<'PY'\n\"chmod 0600 key\"\nPY",
    "a quote-split name": _K + "ch''mod 0600 \"$key\"",
    "a path to chmod": _K + '/bin/chmod 0600 "$key"',
    "a here-string": 'bash <<< "chmod 0600 $key"',
    "install -m": 'install -m 0600 "$src" "$key"',
    "install --mode": 'install --mode=0600 "$src" "$key"',
    "setfacl": _K + 'setfacl -m o::--- "$key"',
    "chacl": _K + 'chacl u::rw-,g::---,o::--- "$key"',
    "cp --preserve": 'cp --preserve=mode "$template" "$key"',
    "a mktemp file written to first": 't="$(mktemp)"\nopenssl genpkey -out "$t"\nchmod "$m" "$t"',
    "a mktemp file's second chmod, after a write": (
        't="$(mktemp)"\nchmod 0640 "$t"\necho s > "$t"\nchmod "$m" "$t"'
    ),
    "a name from mktemp -u": 't="$(mktemp -u)"\nchmod "$m" "$t"',
    "a name from mktemp --dry-run": 't="$(mktemp --dry-run)"\nchmod "$m" "$t"',
    "a mktemp in a pipeline": 't="$(mktemp | tee "$log")"\nchmod "$m" "$t"',
    "a mktemp file named by another word": 't="$(mktemp)"\nchmod "$m" "$t.key"',
    "a mktemp file written as ${t}, its mode set as $t": (
        't="$(mktemp)"\necho s > "${t}"\nchmod "$m" "$t"'
    ),
    "a mktemp file written as $t, its mode set as ${t}": (
        't="$(mktemp)"\necho s > "$t"\nchmod "$m" "${t}"'
    ),
    "an owner-only write as ${key}, widened as $key": (
        '(umask 077 && openssl genpkey -out "${key}")\nchmod 0644 "$key"'
    ),
    "an owner-only write to ${key}_old, narrowed as $key_old": (
        '(umask 077 && echo s > "${key}_old")\nchmod 0600 "$key_old"'
    ),
    "a mktemp file widened after a write": 't="$(mktemp)"\nopenssl genpkey -out "$t"\nchmod 0644 "$t"',
    "a name from mktemp --dry": 't="$(mktemp --dry)"\nchmod "$m" "$t"',
    "a name from an unknown mktemp option": 't="$(mktemp -X)"\nchmod "$m" "$t"',
    "mktemp options from a variable": 't="$(mktemp $flags)"\nchmod "$m" "$t"',
    "a name from mktemp -u -d": 'w="$(mktemp -u -d)"\nchmod "$m" "$w"',
    "a mktemp -d in a pipeline": 'w="$(mktemp -d | tee "$log")"\nchmod "$m" "$w"',
    "a mktemp file widened, written, narrowed": (
        't="$(mktemp)"\nchmod 0644 "$t"\necho s > "$t"\nchmod 0600 "$t"'
    ),
    "a mktemp file given a mode, written, narrowed": (
        't="$(mktemp)"\nchmod "$m" "$t"\necho s > "$t"\nchmod 0600 "$t"'
    ),
    "a mktemp file widened, written by openssl, go-r": (
        't="$(mktemp)"\nchmod 0644 "$t"\nopenssl genpkey -out "$t"\nchmod go-r "$t"'
    ),
    "a quoted mktemp -u": 't="$(mktemp "-u")"\nchmod "$m" "$t"',
    "a quoted mktemp --dry-run": 't="$(mktemp \'--dry-run\')"\nchmod "$m" "$t"',
    "mktemp options from a quoted variable": 't="$(mktemp "$flags")"\nchmod "$m" "$t"',
    "mktemp -pd, a file in directory d": 't="$(mktemp -pd)"\nchmod "$m" "$t"',
    "mktemp -td, a file named from d": 't="$(mktemp -td)"\nchmod "$m" "$t"',
    "a mktemp file moved onto": 't="$(mktemp)"\nmv "$src" "$t"\nchmod "$m" "$t"',
    "a mktemp file written by a group": 't="$(mktemp)"\n{ gen; } > "$t"\nchmod "$m" "$t"',
    "a mktemp file written by a subshell": 't="$(mktemp)"\n( gen ) > "$t"\nchmod "$m" "$t"',
    "a mktemp file truncated": 't="$(mktemp)"\n> "$t"\nchmod "$m" "$t"',
    "a mktemp file written by dd": 't="$(mktemp)"\ndd if="$src" of="$t"\nchmod "$m" "$t"',
    "a mktemp file written by --output=": 't="$(mktemp)"\ncurl --output="$t" "$u"\nchmod "$m" "$t"',
    "a mktemp file written in a substitution": 't="$(mktemp)"\nx="$(gen > "$t")"\nchmod "$m" "$t"',
    "a mktemp file passed in the environment": 't="$(mktemp)"\nT="$t" gen\nchmod "$m" "$t"',
    "a mktemp file widened after a group writes it": 't="$(mktemp)"\n{ gen; } > "$t"\nchmod 0644 "$t"',
    "a file from mktemp $opts widened after a write": (
        't="$(mktemp $opts)"\nopenssl genpkey -out "$t"\nchmod 0644 "$t"'
    ),
    "a file from `mktemp` widened after a write": 't=`mktemp`\nopenssl genpkey -out "$t"\nchmod 0644 "$t"',
    "a mktemp piped into another command": 't="$(mktemp | cat)"\nchmod "$m" "$t"',
    "a mktemp file written on the mktemp's line": 't="$(mktemp)"; echo s > "$t"\nchmod "$m" "$t"',
    "a mktemp file written on the mktemp's line, then widened": (
        't="$(mktemp)"; openssl genpkey -out "$t"\nchmod 0644 "$t"'
    ),
    "a mktemp file written on the chmod's line": 't="$(mktemp)"\necho s > "$t"; chmod "$m" "$t"',
    "a mktemp after the chmod on its line": 'chmod "$m" "$t"; t="$(mktemp)"',
    "a file from mktemp -p -d widened after a write": (
        't="$(mktemp -p -d)"\nopenssl genpkey -out "$t"\nchmod 0644 "$t"'
    ),
    "mktemp --tmpdir takes no next word": 't="$(mktemp --tmpdir "$x")"\nchmod "$m" "$t"',
    "mktemp --suffix from a variable": 't="$(mktemp --suffix="$x")"\nchmod "$m" "$t"',
    "a mktemp file narrowed after a write": 't="$(mktemp -q)"\necho s > "$t"\nchmod 0600 "$t"',
    "a mktemp file fetched onto": 't="$(mktemp)"\ncurl -fsS --output "$t" "$url"\nchmod "$m" "$t"',
}
_SHELL_PASSED = {
    "umask 077 first": '(umask 077 && openssl genpkey -out "$key")\nchmod 0640 "$key"',
    "umask 077 with a redirection": '(umask 077 && cat >"$partial") && chown 0:1 "$partial" &&\n'
    'chmod 0640 "$partial"',
    "umask 077 then tee": '(umask 077; printf s | tee "$key" >/dev/null)\nchmod 0640 "$key"',
    "a directory from mkdir": 'mkdir -p "$dir"\nchmod 0700 "$dir"',
    "a directory from mkdir -m": 'mkdir -m 0755 -p "${dir}/x"\nchmod 0700 "${dir}/x"',
    "a directory from mktemp -d": 'work="$(mktemp -d)"\necho s > "$work/k"\nchmod 0700 "${work}"',
    "a mktemp file, before anything is written": (
        'if ! t="$(mktemp "$key.XXXXXX")"; then exit 1; fi\n'
        'chown 0:1 "$t" && chmod "$m" "${t}"\nopenssl genpkey >"$t"'
    ),
    "a directory from mktemp -dt": 'w="$(mktemp -dt x)"\necho s > "$w/k"\nchmod 0700 "$w"',
    "a directory from mktemp --directory": (
        'w="$(mktemp --directory)"\necho s > "$w/k"\nchmod 0700 "$w"'
    ),
    "a directory from mktemp -p DIR -d": (
        'w="$(mktemp -p "$base" -d)"\necho s > "$w/k"\nchmod "$m" "${w}"'
    ),
    "a mktemp -q file": 't="$(mktemp -q)"\nchmod "$m" "$t"',
    "a mktemp file under -p": 't="$(mktemp -p "$base")"\nchmod "$m" "$t"',
    "a mktemp file under --tmpdir=": 't="$(mktemp --tmpdir="$base")"\nchmod "$m" "$t"',
    "a mktemp file with --suffix": 't="$(mktemp --suffix=.pem)"\nchmod "$m" "$t"',
    "a directory from a quoted -d": 'w="$(mktemp "-d")"\necho s > "$w/k"\nchmod 0700 "$w"',
    "a template quoted in two parts": 't="$(mktemp "$d"/k.XXXXXX)"\nchmod "$m" "$t"',
    "a mktemp file given its owner, mode, and only then written": (
        't="$(mktemp)"\nchown 0:1 "$t" || rm -f "$t"\nchmod "$m" "$t"\ngen > "$t"'
    ),
    "a mktemp file again, before anything is written": (
        't="$(mktemp)"\necho s > "$t"\nt="$(mktemp -t key)"\nchmod 0600 "$t"'
    ),
    "a remote directory": '"${SSH_CMD[@]}" "sudo mkdir -p /opt/d \\\n    && sudo chmod 0750 /opt/d"',
    "widening": 'chmod 0644 "$public"\nchmod +x "$tool"\nchmod go+r "$public"\nchmod 0444 "$k"',
    "a comment line": '# chmod 0600 "$key"',
    "a Python heredoc widening": "python3 - <<'PY'\nfrom pathlib import Path\nPath(p).chmod(0o644)\nPY",
    "a heredoc opener in a comment opens none": 'echo hi # <<EOF\nmkdir -p "$d"\nchmod 0700 "$d"',
    "a here-string opens no heredoc": 'cat <<< "x"\nmkdir -p "$d"\nchmod 0700 "$d"',
    "install without a mode": 'apt-get install -y jq\n"${cli}/aws/install"\npip install x',
}


@pytest.mark.parametrize("form", list(_SHELL_REFUSED))
def test_each_shell_form_is_refused(form: str) -> None:
    assert _shell_findings(_SHELL_REFUSED[form]), form


@pytest.mark.parametrize("form", list(_SHELL_PASSED))
def test_each_safe_shell_form_passes(form: str) -> None:
    assert _shell_findings(_SHELL_PASSED[form]) == [], form
