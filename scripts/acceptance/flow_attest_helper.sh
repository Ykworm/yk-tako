#!/usr/bin/env bash
set -euo pipefail
: "${TAKO_ENGINE_BIN:?TAKO_ENGINE_BIN is required}"
: "${TAKO_PG_DSN:?TAKO_PG_DSN is required}"
: "${TAKO_FLOW_ROLE_ADMIN_DSN:?TAKO_FLOW_ROLE_ADMIN_DSN is required}"
: "${TAKO_WS_ROOT:?TAKO_WS_ROOT is required}"
execution=''
host=''
boot=''
pgid=0
confirm=0
reason=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --execution) execution="${2:?}"; shift 2;;
    --host) host="${2:?}"; shift 2;;
    --boot) boot="${2:?}"; shift 2;;
    --pgid) pgid="${2:?}"; shift 2;;
    --confirm) confirm=1; shift;;
    --reason) reason="${2:?}"; shift 2;;
    *) printf 'unknown argument\n' >&2; exit 2;;
  esac
done
[ -n "$execution" ] && [ -n "$host" ] && [ -n "$boot" ] && [ "$pgid" -gt 1 ] && [ "$confirm" = 1 ] && [ -n "$reason" ] || { printf 'explicit execution, host, boot, pgid, confirmation and reason are required\n' >&2; exit 2; }
if "$TAKO_ENGINE_BIN" -dev=false -pg "$TAKO_PG_DSN" -workspace "$TAKO_WS_ROOT" \
  -flow-attest-host-cleared "$execution" -host "$host" -boot "$boot" -pgid "$pgid" -reason "$reason" -confirm; then
  exit 0
else
  code=$?
  printf 'Flow clearance command exited %s\n' "$code" >&2
  exit "$code"
fi
