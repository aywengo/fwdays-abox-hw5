#!/usr/bin/env bash
# Homework 5 runner for abox (releases-temporal-demo:1.10.5) + alwayson ARM64/Gemini spots
# + Task 2 Temporal workflows (StatusInWorkflow & KafkaSRERemediationWorkflow).
# Strictly isolated to $REPO_ROOT/.local/; never modifies ~/.kube/config, ~/.ax, or shell profiles.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export KUBECONFIG="${KUBECONFIG:-$REPO_ROOT/.local/kubeconfig-abox}"
export PATH="$REPO_ROOT/.local/bin:$REPO_ROOT/.local/ax/bin:$PATH"
export ALWAYSON_IDENTITY="${ALWAYSON_IDENTITY:-$REPO_ROOT/.local/secrets/alwayson-identity}"

CLUSTER="${CLUSTER:-abox}"
IMAGE_TAG="${IMAGE_TAG:-0.14.5-hw5}"
IMAGE_REPO="${IMAGE_REPO:-ghcr.io/triageagent-dev/alwayson}"
IMAGE_LOCAL="${IMAGE_REPO}:${IMAGE_TAG}"
ALWAYSON_LOCAL_PORT="${ALWAYSON_LOCAL_PORT:-18090}"
TEMPORAL_UI_PORT="${TEMPORAL_UI_PORT:-18233}"
CINNY_PORT="${CINNY_PORT:-18080}"
EGO_PORT="${EGO_PORT:-18001}"
ENV_FILE="${ALWAYSON_ENV_FILE:-}"

PID_DIR="$REPO_ROOT/.local/pids"
LOG_DIR="$REPO_ROOT/.local/logs"
mkdir -p "$PID_DIR" "$LOG_DIR"

log() { echo "[$(date '+%H:%M:%S')] run-hw5: $*"; }

load_secrets_quietly() {
  if [ -z "${GEMINI_API_KEY:-}" ]; then
    if [ -r "$REPO_ROOT/.env" ]; then
      set -a
      # shellcheck disable=SC1091
      source "$REPO_ROOT/.env"
      set +a
    elif [ -r "$ENV_FILE" ]; then
      set -a
      # shellcheck disable=SC1091
      source "$ENV_FILE"
      set +a
    fi
  fi
  if [ -z "${GITHUB_PERSONAL_ACCESS_TOKEN:-}" ] && command -v gh >/dev/null 2>&1; then
    GITHUB_PERSONAL_ACCESS_TOKEN="$(gh auth token 2>/dev/null || true)"
    export GITHUB_PERSONAL_ACCESS_TOKEN
  fi
  if [ -z "${XRAY_ADMIN_TOKEN:-}" ] && [ -r "$REPO_ROOT/.local/secrets/xray-admin.token" ]; then
    XRAY_ADMIN_TOKEN="$(tr -d '\r\n' < "$REPO_ROOT/.local/secrets/xray-admin.token")"
    export XRAY_ADMIN_TOKEN
  fi
}

stop_pidfile() {
  local pf="$1" label="$2"
  if [ -f "$pf" ]; then
    local pid
    pid="$(cat "$pf" 2>/dev/null || true)"
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      sleep 0.5
      kill -9 "$pid" 2>/dev/null || true
      log "stopped $label (pid $pid)"
    fi
    rm -f "$pf"
  fi
}

cmd_up() {
  log "checking abox KinD cluster connectivity ($KUBECONFIG)"
  kubectl get nodes >/dev/null

  load_secrets_quietly

  log "seeding Secrets into abox"
  bash "$REPO_ROOT/scripts/seed.sh"

  log "ensuring Flux tracks releases-temporal-demo (1.10.5) with semver sorting"
  local now
  now="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  kubectl -n flux-system patch resourcesetinputprovider releases-image --type=merge -p '{
    "metadata":{"annotations":{"reconcile.fluxcd.io/requestedAt":"'"$now"'"}},
    "spec":{"url":"oci://ghcr.io/den-vasyliev/abox/releases-temporal-demo","filter":{"includeTag":"^\\d+\\.\\d+\\.\\d+$","semver":">=0.0.0","limit":1}}
  }' >/dev/null || true
  kubectl -n flux-system patch resourceset releases --type=json -p '[
    {"op":"replace","path":"/spec/resources/0/spec/url","value":"oci://ghcr.io/den-vasyliev/abox/releases-temporal-demo"},
    {"op":"add","path":"/metadata/annotations/reconcile.fluxcd.io~1requestedAt","value":"'"$now"'"}
  ]' >/dev/null || true

  log "locking HelmRelease/alwayson to local Helm management"
  kubectl -n alwayson annotate helmrelease alwayson kustomize.toolkit.fluxcd.io/reconcile=disabled --overwrite >/dev/null 2>&1 || true
  kubectl -n alwayson patch helmrelease alwayson --type=merge -p '{"spec":{"suspend":true}}' >/dev/null 2>&1 || true

  log "minting shared x-ray tenant key for alwayson leader & spots"
  python3 "$REPO_ROOT/scripts/alwayson-xray.py"

  log "building native linux/arm64 alwayson image ($IMAGE_LOCAL)"
  docker build --platform linux/arm64 \
    --build-context "alwayson=$REPO_ROOT/alwayson/src" \
    -t "$IMAGE_LOCAL" \
    "$REPO_ROOT/alwayson/image"

  log "loading image into KinD ($CLUSTER) and atelet image-cache"
  kind load docker-image "$IMAGE_LOCAL" --name "$CLUSTER"
  local pinned_ref
  pinned_ref="$(python3 "$REPO_ROOT/scripts/ate-load-image.py" "$IMAGE_LOCAL" "$CLUSTER")"
  printf '%s\n' "$pinned_ref" > "$REPO_ROOT/.local/alwayson-task-image.ref"
  log "atelet cached digest ref: $pinned_ref"

  for s in $(kubectl -n alwayson get secrets -l owner=helm,name=alwayson,status=pending-upgrade -o name 2>/dev/null || true); do
    kubectl -n alwayson delete "$s" >/dev/null
  done

  log "deploying alwayson Helm chart (ARM64 + Gemini spots + Task 2 Temporal workflows)"
  helm upgrade --install alwayson "$REPO_ROOT/alwayson/chart" \
    -n alwayson --create-namespace --force-conflicts \
    --set "image.repository=$IMAGE_REPO" \
    --set "image.tag=$IMAGE_TAG" \
    --set "image.digest=" \
    --set "task.image=$pinned_ref" \
    --wait --timeout 5m

  log "up complete"
}

cmd_start() {
  cmd_stop
  nohup kubectl -n alwayson port-forward svc/alwayson "${ALWAYSON_LOCAL_PORT}:8090" > "$LOG_DIR/alwayson-pf.log" 2>&1 &
  echo $! > "$PID_DIR/alwayson-pf.pid"
  nohup kubectl -n temporal port-forward svc/temporal "${TEMPORAL_UI_PORT}:8233" > "$LOG_DIR/temporal-pf.log" 2>&1 &
  echo $! > "$PID_DIR/temporal-pf.pid"
  nohup kubectl -n matrix port-forward svc/cinny "${CINNY_PORT}:80" > "$LOG_DIR/cinny-pf.log" 2>&1 &
  echo $! > "$PID_DIR/cinny-pf.pid"
  nohup kubectl -n ego port-forward svc/ego "${EGO_PORT}:8001" > "$LOG_DIR/ego-pf.log" 2>&1 &
  echo $! > "$PID_DIR/ego-pf.pid"
  sleep 2
  curl -fsS "http://127.0.0.1:${ALWAYSON_LOCAL_PORT}/api/config" >/dev/null
  log "alwayson UI/API: http://127.0.0.1:${ALWAYSON_LOCAL_PORT}"
  log "Temporal UI:     http://127.0.0.1:${TEMPORAL_UI_PORT}"
  log "Matrix Cinny:    http://127.0.0.1:${CINNY_PORT}"
  log "Ego Traces UI:   http://127.0.0.1:${EGO_PORT}"
}

cmd_verify() {
  log "verifying cluster nodes and core releases-temporal-demo:1.10.5 workloads"
  kubectl get nodes -o wide
  for ns in temporal matrix ego application xray ax-system alwayson; do
    echo "--- namespace: $ns ---"
    kubectl -n "$ns" get pods
  done
  kubectl -n default get workerpool ax-pool
  kubectl -n xray get memorycell map-abox-services

  log "verifying Temporal workflows on LeaderQueue"
  kubectl -n temporal exec deploy/temporal -- temporal workflow list

  log "verifying alwayson API via temporary port-forward"
  kubectl -n alwayson port-forward svc/alwayson 18096:8090 >/dev/null 2>&1 &
  local pf_pid=$!
  trap 'kill "$pf_pid" 2>/dev/null || true' RETURN
  sleep 2
  curl -fsS http://127.0.0.1:18096/api/config | jq '{workspace, chat, chat_model, version}'

  log "running Go unit tests (WorkflowTestSuite) and go vet"
  (cd "$REPO_ROOT/alwayson/src" && GOTOOLCHAIN=auto go test ./... && GOTOOLCHAIN=auto go vet ./...)

  log "all checks passed"
}

cmd_demo() {
  log "deploying demo-web and demo-kafka-sre manifests"
  kubectl apply -f "$REPO_ROOT/alwayson/demo/demo-web.yaml"
  kubectl apply -f "$REPO_ROOT/alwayson/demo/demo-kafka-sre.yaml"
  sleep 10
  kubectl -n default get deploy,application -l 'app in (demo-web,kafka-connect-orders)'

  kubectl -n alwayson port-forward svc/alwayson 18097:8090 >/dev/null 2>&1 &
  local pf_pid=$!
  trap 'kill "$pf_pid" 2>/dev/null || true' RETURN
  sleep 2

  log "triggering StatusInWorkflow (5m delay) and immediately rescheduling to 0s"
  local sid
  sid="$(curl -fsS -X POST http://127.0.0.1:18097/api/durable/status-in \
    -H 'Content-Type: application/json' \
    -d '{"delay":"5m","reason":"run-hw5 demo"}' | jq -r .id)"
  log "started StatusInWorkflow: $sid"
  curl -fsS "http://127.0.0.1:18097/api/durable/status-in/${sid}" | jq '{state, remaining, due_at}'
  curl -fsS -X POST "http://127.0.0.1:18097/api/durable/status-in/${sid}/reschedule" \
    -H 'Content-Type: application/json' -d '{"delay":"0s"}' | jq '{state, reschedule_count, remaining}'

  log "triggering KafkaSRERemediationWorkflow blocked safety gate (min.insync.replicas=3 > replication.factor=2)"
  local wfa
  wfa="$(curl -fsS -X POST http://127.0.0.1:18097/api/durable/kafka-sre \
    -H 'Content-Type: application/json' \
    -d '{"subject":"Unsafe ISR config demo","namespace":"default","object":"Deployment/kafka-connect-orders","application":"Application/kafka-connect-orders","container":"kafka-connect","target_image":"nginx:1.27","action_class":"write","authority_level":"act-with-approval","kafka_config":{"min.insync.replicas":"3","replication.factor":"2"}}' | jq -r .id)"
  sleep 4
  curl -fsS "http://127.0.0.1:18097/api/durable/kafka-sre/${wfa}" | jq '{phase, safety_verdict}'
  log "demo complete (use 'run-hw5.sh clean' to remove demo workloads)"
}

cmd_stop() {
  stop_pidfile "$PID_DIR/alwayson-pf.pid" "alwayson port-forward"
  stop_pidfile "$PID_DIR/temporal-pf.pid" "temporal UI port-forward"
  stop_pidfile "$PID_DIR/cinny-pf.pid" "cinny port-forward"
  stop_pidfile "$PID_DIR/ego-pf.pid" "ego port-forward"
  log "local port-forwards stopped (abox KinD cluster left running)"
}

cmd_clean() {
  cmd_stop
  kubectl delete -f "$REPO_ROOT/alwayson/demo/demo-web.yaml" --ignore-not-found >/dev/null 2>&1 || true
  kubectl delete -f "$REPO_ROOT/alwayson/demo/demo-kafka-sre.yaml" --ignore-not-found >/dev/null 2>&1 || true
  log "removed demo-web and demo-kafka-sre demo workloads"
}

usage() {
  cat <<EOF
Usage: $0 <up|start|verify|demo|stop|clean>
  up      Seed secrets, sync releases-temporal-demo:1.10.5, build/load ARM64 image, deploy alwayson
  start   Start local port-forwards for alwayson (:${ALWAYSON_LOCAL_PORT}), Temporal UI (:${TEMPORAL_UI_PORT}), Cinny (:${CINNY_PORT}), Ego (:${EGO_PORT})
  verify  Verify abox workloads, Temporal loops, alwayson API, and run Go WorkflowTestSuite + go vet
  demo    Apply demo-web & demo-kafka-sre and run StatusInWorkflow + KafkaSRERemediationWorkflow smoke checks
  stop    Stop local port-forwards (keeps abox KinD cluster healthy)
  clean   Stop local port-forwards and remove demo-web & demo-kafka-sre workloads
EOF
}

case "${1:-}" in
  up)     cmd_up ;;
  start)  cmd_start ;;
  verify) cmd_verify ;;
  demo)   cmd_demo ;;
  stop)   cmd_stop ;;
  clean)  cmd_clean ;;
  *)      usage; exit 1 ;;
esac
