#!/usr/bin/env bash
# Give the alwayson pod and the alwayson AX Task their shared x-ray tenant, agent
# and key (make alwayson-xray). Reads XRAY_ADMIN_TOKEN from the environment or
# falls back to .local/secrets/xray-admin.token. Running it again replaces both
# keys and restarts deploy/alwayson (if present).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export KUBECONFIG="${KUBECONFIG:-$REPO_ROOT/.local/kubeconfig-abox}"

if [ -z "${XRAY_ADMIN_TOKEN:-}" ] && [ -r "$REPO_ROOT/.local/secrets/xray-admin.token" ]; then
  XRAY_ADMIN_TOKEN="$(tr -d '\r\n' < "$REPO_ROOT/.local/secrets/xray-admin.token")"
  export XRAY_ADMIN_TOKEN
fi
: "${XRAY_ADMIN_TOKEN:?export XRAY_ADMIN_TOKEN or create .local/secrets/xray-admin.token first}"

python3 "$REPO_ROOT/scripts/alwayson-xray.py"

if kubectl -n alwayson get deploy alwayson >/dev/null 2>&1; then
  kubectl -n alwayson rollout restart deploy/alwayson
  kubectl -n alwayson rollout status deploy/alwayson --timeout=3m
fi
