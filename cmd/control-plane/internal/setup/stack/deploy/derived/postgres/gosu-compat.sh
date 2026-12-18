#!/bin/sh
# gosu-compatible front for su-exec (Alpine package). Same command line as gosu (gosu USER[:GROUP] COMMAND [ARGS...]); like gosu it also sets HOME to the home
# directory of the target user, which su-exec does not do. Used by the official postgres entrypoint once, as root, to drop to the postgres user.
set -eu
[ "$#" -ge 2 ] || { echo "usage: gosu user-spec command [args]" >&2; exit 1; }
user="${1%%:*}"
home="$(getent passwd "$user" 2>/dev/null | cut -d: -f6 || true)"
[ -z "$home" ] || export HOME="$home"
exec /sbin/su-exec "$@"
