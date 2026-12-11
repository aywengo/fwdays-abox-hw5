# Fwdays Always-on Agents — Homework 5 (`09.12 | Spot, агент always-on`)

**Branch / Worktree:** `feat/temporal-demo` (`den-vasyliev/abox` upgraded in-place to `releases-temporal-demo:1.10.5`)  
**Scope Completed:** Task 1 (Full Lecture 5 Demo Reproduction) + Task 2 **MAX Bonus** (`StatusInWorkflow` `"status in 5 minutes"` + multi-pattern `KafkaSRERemediationWorkflow`) + Task 3 (Kafka SRE Temporal Workflow Pattern Selection across all 35 patterns).  
**Safety & Isolation:** Strictly local, zero host mutations (`~/.kube/config` unchanged, `kafka-sre` context untouched), zero remote GitHub pushes, zero `study.fwdays.com` submissions, all credentials redacted as `<REDACTED>`.

---

## Architecture Overview

```mermaid
flowchart LR
  subgraph Cluster["abox KinD Cluster (v1.37.0, linux/arm64)"]
    subgraph LeaderNS["alwayson namespace"]
      Leader["alwayson leader pod<br/>(Go + ADK v2 + Gemini v1beta)<br/>LeaderQueue: alwayson-leader"]
    end
    subgraph TemporalNS["temporal namespace"]
      Temporal["Temporal Server<br/>Loops + RCA + StatusIn + KafkaSRE"]
    end
    subgraph MatrixNS["matrix namespace"]
      Matrix["Continuwuity + Cinny<br/>#alwayson, #bus-rca,<br/>#bus-reflection, #bus-reasoning"]
    end
    subgraph SubstrateNS["ate-system / ax-system / default"]
      AX["ax-server + WorkerPool/ax-pool (3x gVisor)"]
      Spot["gVisor Spot (ao-rca-* / ao-reflection-*)<br/>Zero-secret sandbox + SpotWorkflow"]
      Egress["atenet-egress + agentgateway-external<br/>Injects Gemini, X-Ray, Temporal, Matrix, Ego keys"]
    end
    subgraph ObsNS["xray / ego / application"]
      XRay["x-ray 2.12.0<br/>map-abox-services + mem.alwayson"]
      Ego["ego 0.10.3<br/>OTLP :4318 + MCP :8001"]
      AppCtrl["app-controller 1.4.6<br/>Application Ready=True/False"]
    end
  end

  AppCtrl -->|"ApplicationNotReady / ApplicationReady"| Leader
  Leader <-->|"Workflows, Queries, Updates, Signals"| Temporal
  Leader <-->|"Team chat & bus rooms"| Matrix
  Leader -->|"Spawn / Suspend AX Task"| AX
  AX -->|"Launch gVisor sandbox"| Spot
  Spot -->|"TLS via Egress Gateway"| Egress
  Egress -->|"x-goog-api-key: <REDACTED>"| Gemini["Gemini API (v1beta)<br/>gemini-3-flash-preview"]
  Egress --> Temporal
  Egress --> Matrix
  Egress --> XRay
  Egress --> Ego
  Leader --> XRay
  Leader --> Ego
```

---

## 0. Host Isolation, Secret Hygiene & Offline Lecture 5 Archive

- **Baseline & Final Host Verification (`~/.kube/config`):**
  - Pre-run `shasum -a 256 ~/.kube/config`: `b9230826190f37c03718756a9251a39cb156690a046737eed1c5dbe9b9d1920a`
  - Active host context: `kafka-sre` (verified untouched before and after all operations; isolated kubeconfig kept at `.local/kubeconfig-abox`).
  - No `sudo` executed; `~/.bashrc`, `~/.zshrc`, and `~/.ax/` untouched.
  - All secrets (`GEMINI_API_KEY`, `GITHUB_PERSONAL_ACCESS_TOKEN`, `MCP_XRAY_TOKEN`, Matrix `as_token`/`spots_token`, `OTLP_TOKEN`, `TEMPORAL_API_KEY`) loaded quietly and stored only in cluster Secrets or `.local/secrets/` (gitignored).
- **Offline Lecture 5 Reference Materials Archived** in the local gitignored course materials archive (never committed or pushed):
  - `files/06-spot-slides.pdf` (4.9 MB)
  - `files/06-temporal-patterns.pdf` (740 KB — 35 *Temporal Design Patterns for Triage*)
  - `files/06-alwayson-demo-report.pdf` (702 KB)
  - `transcripts/09.12-spot.vtt` (200 KB Ukrainian transcript)

---

## 1. In-Place `abox` Upgrade & ARM64 / Gemini Spot Adaptations

### Cluster Upgrade (`releases-ax-studio:1.0.8` → `releases-temporal-demo:1.10.5`)

- Patched `ResourceSetInputProvider/releases-image` (adding `semver: ">=0.0.0"` so `1.10.5` beats `1.9.x`) and `ResourceSet/releases` to reconcile `oci://ghcr.io/den-vasyliev/abox/releases-temporal-demo` (`1.10.5@sha256:feb2ab0242dca37b1b7f3f13616f4bcd756e14f7d6827b6bb016bf372ef0d0af`).
- Verified all platform services `Ready`:
  - `temporal/temporal` (`1/1 Running`)
  - `matrix/continuwuity-0` (`1/1 Running`) + `matrix/cinny` (`1/1 Running`)
  - `ego/ego` (`0.10.3`, `1/1 Running`, OTLP `:4318` + MCP `:8001`)
  - `application/app-controller` (`ghcr.io/den-vasyliev/application:1.4.6`, `1/1 Running`)
  - `xray/xray` (`2/2 Running`, `MemoryCell/map-abox-services` active)
  - `agentgateway`, `substrate` (`1.0.1`), `kagent` (`1.0.1`), `ax-server` (`1/1 Running`), `WorkerPool/ax-pool` (`3/3 Ready`, `gvisor-default`)
- Fixed [scripts/alwayson-xray.py](scripts/alwayson-xray.py) to mint a single shared `alwayson` tenant key (using `xray 2.12+` string `"tenants": "alwayson"` schema) into both `alwayson/alwayson-xray` and `ax-system/alwayson-ate-xray`, enabling leader and spots to share `mem.alwayson`.

### Key Code & Chart Adaptations for Apple Silicon (`linux/arm64`) + Gemini Spots

| Component | Adaptation | File |
| --- | --- | --- |
| Dockerfile | Pre-create mountpoint directories (`0755`) alongside CA certs for UID `65532` read-only rootfs | [alwayson/image/Dockerfile](alwayson/image/Dockerfile) |
| ADK v2 Gemini `v1beta` | Register `geminiModel` with `HTTPOptions{APIVersion: "v1beta"}` so `gemini-3-flash-preview` works natively inside Temporal `googleadk` spots & leader (avoiding ADK default `v1` 404) | [alwayson/src/internal/durable/adk.go](alwayson/src/internal/durable/adk.go), [leader.go](alwayson/src/internal/durable/leader.go), [spot.go](alwayson/src/internal/durable/spot.go) |
| Zero-Secret Spot Egress | Added `generativelanguage.googleapis.com` header injection (`x-goog-api-key` from `ate-secret://k8s.io/default/ax-system/alwayson-gemini/GEMINI_API_KEY`) to `Gateway/alwayson-agent` and `GEMINI_API_KEY=replaced-by-egress` to spot `Task` template | [alwayson/chart/templates/task.yaml](alwayson/chart/templates/task.yaml), [agent.yaml](alwayson/chart/templates/agent.yaml) |
| Claude-Optional Leader | Gate `--anthropic-*` flags, `/identity` mount, and `alwayson-anthropic` ConfigMap on `hasPrefix "claude-" .Values.durable.model`; expose `--github-allow-owners` (empty = unrestricted read-only) | [alwayson/chart/templates/deployment.yaml](alwayson/chart/templates/deployment.yaml), [config.go](alwayson/src/internal/config/config.go) |
| Strict-Schema K8s MCP | Preserved `SchemaHasProperty` + `PinKubeContextForSchema` so single-context `kubernetes-mcp-server` tools do not reject injected `context` arguments | [alwayson/src/internal/mcp/server/gateway.go](alwayson/src/internal/mcp/server/gateway.go) |
| Flux Isolation | Annotated `HelmRelease/alwayson` with `kustomize.toolkit.fluxcd.io/reconcile=disabled` + `spec.suspend=true` so local ARM64 Helm upgrades never conflict with Flux | [scripts/run-hw5.sh](scripts/run-hw5.sh) |

---

## 2. Task 1 — Full Lecture 5 Demo Reproduction (Live Proofs)

### 2.1 Background Loops, 4 Matrix Rooms & Service Map

- **Temporal Loops (`alwayson-leader` queue):**
  ```text
  Status    WorkflowId                Type          StartTime
  Running   alwayson-reasoning-loop   LoopWorkflow  active
  Running   alwayson-reflection-loop  LoopWorkflow  active
  ```
- **Continuwuity 4 Rooms Created:**
  - `#alwayson:abox.local` → `!WprpEYnOH8aB8Hozl0NLmRHJbzzLnqpGEuIi-E9nly8`
  - `#bus-reflection:abox.local` → `!farNNIFiazoZeGntvIm4J5AVYjZc7aUGHA1qZZiUf78`
  - `#bus-reasoning:abox.local` → `!nLBg0kcBCZ02oDN4M1xz8Z2R8tcP4zAAb3TXjcjem2M`
  - `#bus-rca:abox.local` → `!Ln5BaLB5u_H8ic8Y0CbDOdYFbFUpWV2Bjgky37GpuuQ`
- **X-Ray Service Map:** `MemoryCell/map-abox-services` (`mental_map`, `active`).

### 2.2 `make demo` → Live gVisor Spot RCA (`RCAWorkflow` + `SpotWorkflow`)

1. `make demo` deployed `Deployment/demo-web` (`nginx:no-such-tag`) and `Application/demo-web` → `Ready=False (ComponentsNotReady)`, opening critical issue `iss-3` (`service=demo-web, blast=0.6`, confirmed `critical` by `models/gemini-decision-1`).
2. Triggered live `POST /api/durable/rca` (`rca-auto-default-deployment-demo-web`):
   - Leader spawned gVisor spot `ao-rca-7ec802af26` on `WorkerPool/ax-pool` and wrote task to `#bus-rca`.
   - `Update("first_hypothesis")` returned early:
     > *"The demo-web pod is failing because it's trying to pull 'nginx:no-such-tag', which doesn't exist."*
   - `SpotWorkflow` (`ao-rca-7ec802af26-1`) executed 6 `gemini-3-flash-preview` model turns + 4 live K8s MCP tools (`pods_list_in_namespace`, `pods_get`, `resources_get`, `events_list`) and posted its concise 2-sentence finding to `#bus-rca` and `#alwayson`:
     > `[@spot-rca:abox.local]` *"The demo-web Deployment is failing because it is configured with a non-existent image tag, nginx:no-such-tag. A person should update the Deployment to use a valid image tag, such as nginx:latest or a specific version like nginx:1.27.0."*
   - Spot was cleanly checkpointed (`ax get tasks`: `ao-rca-7ec802af26 default Suspended`).
3. **Ego OTLP Telemetry Proof** (via Ego MCP `list_sessions`):
   ```text
   ao-rca-7ec802af26  agent=spot_rca           service=alwayson-spot-rca  spans=13  tokens=196421  errors=0
   otlp-60ca5f538a20  agent=leader_reflection  service=alwayson-leader    spans=1   tokens=26438   errors=0
   otlp-40c11d08e8b0  agent=leader_decision    service=alwayson-leader    spans=1   tokens=1845    errors=0
   ```

### 2.3 `make demo-fix` → `ApplicationReady` Auto-Close & Live `ReflectionWorkflow`

1. `make demo-fix` (`nginx:1.27`) brought `Application/demo-web` to `Ready=True (ComponentsReady)` in ~8s.
2. `alwayson` automatically closed `iss-3`:
   ```json
   {"level":"info","component":"applications","application":"default/demo-web","ready":"True","reason":"ComponentsReady","components":"1/1","was":"False","closed":["iss-3"],"time":"2026-12-11T18:35:12Z","message":"application state"}
   ```
3. `alwayson-reflection-loop` launched child `ReflectionWorkflow` (`reflection-1211-184549`) → gVisor spot `ao-reflection-292a9144cf-1` (`Completed`):
   - Posted in `#bus-reflection`:
     > `[@spot-reflection:abox.local]` *"Multiple services, including demo-web and hw3-demo-api, are failing due to a pattern of invalid image tags causing pull errors. Flux components also report missing manifests. A person should update the manifests and Helm releases with valid image tags and artifact versions."*
   - Saved `Pattern:` note in `x-ray` (`mem.alwayson//memory/default-namespace/pattern-artifact-pull-failure.md::pattern-artifact-pull-failure`):
     > *"Pattern: Multiple services (demo-web, hw3-demo-api, Flux components) are stuck in ErrImagePull or ImagePullBackOff because they reference non-existent image tags or artifact versions (e.g., \"nginx:no-such-tag\", \"atecontroller:v0.4.1\")."*

---

## 3. Task 2 (MAX Bonus) — Real Temporal Workflows (`StatusInWorkflow` + `KafkaSRERemediationWorkflow`)

### 3.1 Workflow 1: `StatusInWorkflow` (`"status in 5 minutes"`)

- **Implementation:** [status_in.go](alwayson/src/internal/durable/status_in.go), [status_in_test.go](alwayson/src/internal/durable/status_in_test.go), HTTP endpoints `/api/durable/status-in*` in [http.go](alwayson/src/internal/durable/http.go), Chat/MCP tools `schedule_status`, `get_status_schedule`, `reschedule_status`, `cancel_status` in [tools.go](alwayson/src/internal/durable/tools.go) + [chat-system-prompt.md](alwayson/chart/files/chat-system-prompt.md).
- **Patterns Composed:** Pattern **#09 Updatable Timer** (`workflow.AwaitWithTimeout` re-evaluated on every `dueAt` change) + Pattern **#05 Request-Response via Updates** (`Update("reschedule")` with validator rejecting negative delays or post-wait updates, supporting extend, shorten, or `"0s"` immediate trigger) + **`Query("status")`** + **`Signal("cancel")`**.

```mermaid
stateDiagram-v2
  [*] --> Waiting: Start (default delay=5m)
  Waiting --> Waiting: Update("reschedule", delay>0)<br/>[validated, updates dueAt]
  Waiting --> Collecting: Timer expires OR<br/>Update("reschedule", "0s")
  Waiting --> Cancelled: Signal("cancel")
  Collecting --> Completed: CollectClusterStatus →<br/>Matrix #alwayson + x-ray snapshot
  Cancelled --> [*]: Notify #alwayson
  Completed --> [*]
```

#### Live `abox` Verification Proof (`status-in-1211-185525`)

1. **Web Chat Trigger (`POST /api/chat` with `"give me cluster status in 5 minutes"`):**
   - `gemini-3-flash-preview` called tool `schedule_status({"delay":"5m","reason":"User requested cluster status in 5 minutes."})`
   - Chat reply: *"OK. I've scheduled a cluster status digest for you in 5 minutes (due at 19:00:25 UTC). Its ID is `status-in-1211-185525`."*
2. **Live Temporal `Query("status")` (HTTP + `temporal workflow query`):**
   ```json
   {"state":"waiting","reason":"User requested cluster status in 5 minutes.","due_at":"2026-12-11T19:00:25.43368171Z","remaining":"5m0s","reschedule_count":0}
   ```
3. **Live Temporal `Update("reschedule")` (`POST /api/durable/status-in/status-in-1211-185525/reschedule` `{"delay":"0s"}`):**
   - Returned `{"state":"waiting","remaining":"0s","reschedule_count":1}` → `WorkflowExecutionUpdateAccepted` (Event 9) → `WorkflowExecutionUpdateCompleted` (Event 10) → immediately executed `CollectClusterStatus`!
4. **Live Output in Matrix `#alwayson` & `x-ray` (`mem.alwayson//memory/20261211T185526.868Z-status-in-report-cluster-status-all.md`):**
   ```text
   Scheduled cluster status (status-in-1211-185525) [User requested cluster status in 5 minutes.]:
   Nodes: 3/3 Ready
   Pods (all namespaces): 53/57 Running+Ready
   Unhealthy pods: default/kafka-connect-orders-588799c787-q6fwz (ImagePullBackOff), ...
   Kafka/Strimzi workloads: default/kafka-connect-orders-588799c787-q6fwz=Pending 0/1 ImagePullBackOff
   AX spots: 0 active, 4 suspended/finished
   ```

---

### 3.2 Workflow 2: `KafkaSRERemediationWorkflow` (5 Composed Temporal Patterns)

- **Implementation:** [kafka_sre.go](alwayson/src/internal/durable/kafka_sre.go), [kafka_sre_test.go](alwayson/src/internal/durable/kafka_sre_test.go), [demo-kafka-sre.yaml](alwayson/demo/demo-kafka-sre.yaml), [services.json](alwayson/services.json), least-privilege `Role/alwayson-kafka-sre-demo` in [rbac.yaml](alwayson/chart/templates/rbac.yaml).
- **Modeled on:** `aywengo/kafka-sre-ontology`, `kafka-sre-verifier-mcp`, `kafka-sre-harness-local`, and `kafka-sre-agents`.

```mermaid
flowchart TD
  Start["POST /api/durable/kafka-sre<br/>or Chat start_kafka_sre"] --> Par

  subgraph Par["Stage 1 — Pattern #02: Parallel Execution"]
    A1["FetchKafkaWorkloadStatus"]
    A2["FetchKafkaEventsLogs"]
    A3["RecallKafkaRunbooks (x-ray)"]
  end

  Par --> Gate["Stage 2 — Pattern #19: Non-Retryable Safety Gate<br/>EvaluateKafkaSafetyGate (ksre ontology + Kafka invariants)"]
  Gate -->|"block (Attempt 1, 0 retries)<br/>KSREOntologyBlocked"| Blocked["Post block to #alwayson + x-ray<br/>WorkflowExecutionFailed"]
  Gate -->|"allow"| Approve["Stage 3 — Pattern #14: HITL Approval<br/>Post Proposal to #alwayson<br/>Wait Update/Signal('decide')"]
  Approve -->|"reject / timeout"| Stop["No cluster change"]
  Approve -->|"approved"| Saga["Stage 4 — Pattern #15: Saga Pattern<br/>1. SnapshotWorkload<br/>2. Push LIFO compensations<br/>3. ApplyKafkaRemediation"]
  Saga --> Poll["Stage 5 — Pattern #10: Polling External Services<br/>Poll ObjectChecker (Deployment + Application)"]
  Poll -->|"Healthy=True"| Recovered["Phase: recovered<br/>Matrix #alwayson + x-ray Knowledge note"]
  Poll -->|"Unhealthy after N polls"| Rollback["Execute LIFO Compensations:<br/>1. RollbackKafkaRemediation (restore image)<br/>2. RollbackKafkaAnnotation (clear annotation)<br/>Phase: rolled_back"]
```

#### All 3 Live `abox` Cluster Verification Proofs

| Scenario | Workflow ID | Patterns Proven | Live Result & Cluster Verification |
| --- | --- | --- | --- |
| **(a) Blocked Unsafe Config** | `kafka-sre-default-deployment-kafka-connect-orders-185528` | **#02** Parallel + **#19** Non-Retryable Error | `min.insync.replicas=3 > replication.factor=2` & `unclean.leader.election.enable=true` → Events 5–7 ran 3 parallel evidence activities; Events 20–22 failed `EvaluateKafkaSafetyGate` on **Attempt 1 with zero retries** (`KSREOntologyBlocked`). Posted block notice to `#alwayson` and saved audit note to `x-ray`. |
| **(b) Approved Fix Failing Health Poll → Saga Rollback** | `kafka-sre-default-deployment-kafka-connect-orders-185533` | **#02** + **#14** Approval + **#15** Saga + **#10** Polling | Candidate image `nginx:still-broken-tag` approved by `roman` → patched Deployment → failed 3 health polls (`0 of 1 ready`) → Saga ran reverse LIFO compensations `restore-image(kafka-connect=nginx:kafka-connect-bad-tag) -> restore-remediation-annotation`. Verified live in K8s: `nginx:kafka-connect-bad-tag \| annot=`. |
| **(c) Approved Valid Fix → Recovery** | `kafka-sre-default-deployment-kafka-connect-orders-185548` | **#02** + **#14** Approval + **#15** Saga + **#10** Polling | Safe config (`min.insync.replicas=2, replication.factor=3, unclean.leader.election.enable=false`) + `nginx:1.27` approved by `roman` → recovered on poll 1 (`Deployment/kafka-connect-orders: 1 of 1 ready; Application/kafka-connect-orders: Ready=True (ComponentsReady)`). Posted `Knowledge:` note to `#alwayson` and `x-ray`. |

### 3.3 Deterministic Unit Tests (`WorkflowTestSuite`) & `go vet`

All packages in `alwayson/src` pass `(cd alwayson/src && GOTOOLCHAIN=auto go test ./... && go vet ./...)`, including:
- `TestStatusInWorkflow_Default5mTimer` (virtual 5m countdown + `Query("status")` at 2m + Matrix/x-ray)
- `TestStatusInWorkflow_UpdatableTimerRescheduleShortenAndExtend` (extend 5m→10m, reject `-5s` via validator, shorten to `0s` immediate fire)
- `TestStatusInWorkflow_CancelSignal` (cancels before firing; confirms `CollectClusterStatus` is never invoked)
- `TestKafkaSREWorkflow_NonRetryableOntologyBlock` (confirms `gateAttempts == 1`, `NonRetryable == true`, `KSREOntologyBlocked`)
- `TestKafkaSREWorkflow_SagaCompensationRollback` (confirms strict LIFO order `["rollback-image", "rollback-annotation"]`)
- `TestKafkaSREWorkflow_ApprovalAndRecovery` (confirms Signal approval, multi-poll convergence, `Knowledge:` note saved)
- `TestRunningJobsSurviveAnUpgrade` (Temporal workflow history replay compatibility preserved)

---

## 4. Task 3 — Selection of Temporal Workflow Patterns for Kafka SRE

Mapping the **35 patterns** from Lecture 5's *Temporal Design Patterns for Triage* onto the owner's Kafka SRE stack:
- **`aywengo/kafka-sre-agents`** (multi-agent Kafka/Strimzi triage, investigation, and remediation orchestration)
- **`aywengo/kafka-sre-harness-local`** (local bastion-only read-only triage harness)
- **`aywengo/kafka-sre-verifier-mcp`** (deterministic external safety/invariant verifier MCP server)
- **`aywengo/kafka-sre-ontology`** (`ksre:` domain ontology — action classes, authority levels, broker/Strimzi/Connect invariants)
- **`OSO Kafka Backup Operator`** (scheduled/PITR Kafka topic backup & restore verification drills)

### 4.1 High-Fit Temporal Patterns for Production Kafka/Strimzi SRE

| Group | Patterns | Concrete Kafka/Strimzi SRE Application |
| --- | --- | --- |
| **Incident Entity Correlation & Signal Storms** | **#01 Child Workflows**, **#04 Signal with Start**, **#06 Event Accumulator**, **#07 Entity Workflow**, **#08 Continue-As-New** | A single broker outage or Strimzi rolling restart triggers dozens of cascading alerts (`UnderReplicatedPartitions`, `OfflinePartitions`, `ConsumerGroupLag`, `KafkaConnectTaskFailed`). Model each Kafka cluster or incident subject as a long-lived **Entity Workflow (#07)** keyed by `ksre:cluster/<id>` or `ksre:incident/<subject>`, woken atomically by **Signal-with-Start (#04)**, coalescing storm bursts over a 30–60s debounce window via **Event Accumulator (#06)** before spawning an isolated **Child Workflow (#01)** for RCA/remediation, and rotating history via **Continue-As-New (#08)** so multi-week cluster entities never hit Temporal's 50k event history limit. |
| **Ontology-Gated Mutations & Rollbacks** | **#02 Parallel Execution**, **#05 Request-Response via Updates**, **#14 Approval**, **#15 Saga Pattern**, **#19 Non-Retryable Errors** | Before proposing any change (`KafkaTopic` config, `KafkaRebalance`, `KafkaConnect` connector restart, Strimzi `Kafka` CR patch), gather broker metadata, Strimzi CR status, Prometheus lag metrics, and `x-ray` runbooks concurrently (**#02**). Pass the candidate action through `kafka-sre-verifier-mcp` + `kafka-sre-ontology`: any invariant or authority violation (`min.insync.replicas > replication.factor`, `unclean.leader.election.enable=true`, `ksre:action-class/destructive` under `observe`) MUST raise a **Non-Retryable Error (#19)** so Temporal fails on Attempt 1 with zero retries. Safe `write` actions require synchronous validated **Approval (#14)** via **Updates (#05)** (`accept`/`reject` with RBAC actor validation) and execute inside a **Saga (#15)** that snapshots CR/config state beforehand and restores it in reverse LIFO order if post-change ISR/lag verification fails. |
| **Timed Watches, Rebalances & PITR Backup Drills** | **#09 Updatable Timer**, **#10 Polling External Services**, **#11 Long-Running Activity**, **#12 Delayed Start**, **#13 Delayed Callback**, **#23 Resumable Activity** | Cruise Control / Strimzi `KafkaRebalance` proposals, broker rolling upgrades, and **OSO Kafka Backup Operator** PITR restore drills span minutes to hours. Use **Updatable Timer (#09)** for maintenance windows, soak timers ("recheck consumer lag in 15m"), and on-call snoozes; **Polling External Services (#10)** for `UnderReplicatedPartitions == 0` and `Kafka.status.conditions[Ready]=True`; **Delayed Start (#12)** for off-peak scheduled rebalance/backup drills; **Long-Running Activity (#11)** with heartbeats and **Resumable Activity (#23)** (offset checkpoints) for OSO Kafka Backup Operator restore validation streams; and **Delayed Callback (#13)** when waiting for external Change Management (ServiceNow/Jira) or CI/GitOps PR merge webhooks. |
| **Fleet Throughput, Broker & LLM Safety** | **#17 Fixed Count Retries**, **#18 Fixed Wall-Time Retries**, **#20 Delayed Retry**, **#21 Fast/Slow Retries**, **#22 Retry Alerting**, **#24 Fan-Out Child Workflows**, **#25 Batch Iterator**, **#26 Sliding Window**, **#28 Downstream Rate Limiting**, **#29 Priority**, **#30 Fairness**, **#34 Worker-Specific Task Queues**, **#35 Activity DI** | Across multi-cluster Kafka fleets: bound LLM/verifier retries with **#17/#18** and **#20/#21** (respecting `429 Retry-After` and broker transient `NotLeaderOrFollower`), alert operators on repeated failures via **#22**; run fleet-wide compliance/backup-drill audits using **#24 Fan-Out** bounded by **#25 Batch Iterator** or **#26 Sliding Window** so a fleet sweep never overloads AdminClient APIs or Gemini quotas (**#28 Downstream Rate Limiting**); isolate `P0 OfflinePartitions` from routine reflection via **#29 Priority** and prevent one noisy dev cluster from starving prod via **#30 Fairness**; pin network-segmented cluster access (bastion/VPC/gVisor spots) using **#34 Worker-Specific Task Queues** and inject read-only vs scoped-write K8s/Kafka clients via **#35 Activity Dependency Injection**. |

### 4.2 Patterns Intentionally NOT Appropriate for `kafka-sre-harness-local` (and Why External Verifiers Remain Essential)

| Pattern(s) | Why NOT Appropriate Here |
| --- | --- |
| **#03 Pick First (Race)** | Dangerous for Kafka SRE write operations (racing two remediation paths or two Cruise Control proposals risks split-brain mutations and broker churn). Acceptable only for read-only multi-source cache lookups, never mutations. |
| **#16 Early Return** & **#32 Early Return + Local Activities** | Returning "done" before post-change ISR/partition health verification finishes creates false operator confidence during Strimzi rollouts. Only appropriate for returning an *acknowledgement + workflow ID* (as `StatusInWorkflow` and `StartKafkaSRE` do), never as a remediation verdict. |
| **#27 MapReduce Tree** | Over-engineered for single-cluster or small-fleet Kafka triage; flat **#02 Parallel** or bounded **#26 Sliding Window** keeps workflow history simple and auditable. |
| **#31 Local Activities** | Local activities skip Temporal's activity scheduling durability and heartbeating; unsuitable for remote Kafka AdminClient, Strimzi API, or LLM calls that can hang or need independent audit events in history. |
| **#33 Eager Workflow Start** | Micro-latency optimization for high-QPS payment paths; irrelevant for seconds-to-minutes SRE triage and local bastion runs (`kafka-sre-harness-local`). |
| **Any stateful Temporal runtime inside `kafka-sre-harness-local`** | `kafka-sre-harness-local` is intentionally a **local, bastion-only, read-only** diagnostic harness with zero server footprint and zero mutation capability. Adding Temporal server + worker infrastructure to a quick read-only CLI harness would add operational weight without needing multi-hour durability; Temporal belongs in the always-on `kafka-sre-agents` control plane, while `kafka-sre-harness-local` remains an ephemeral read-only probe. |

#### Why Deterministic External Gates (`kafka-sre-verifier-mcp` + `kafka-sre-ontology`) Remain Essential Alongside Temporal

Temporal and deterministic verifiers solve **orthogonal** problems:
1. **Temporal guarantees *execution reliability*** (crash recovery, durable timers, deterministic history replay, at-least-once/non-retryable error handling, saga execution, human approval waits). Temporal **does not know** whether `min.insync.replicas=3` on an RF=2 topic will brick producers, or whether an agent has `ksre:authority-level/observe` vs `act-with-approval`.
2. **LLMs are probabilistic** and vulnerable to prompt injection from pod logs or topic names; relying on prompt instructions alone to prevent destructive broker changes is unsafe.
3. **`kafka-sre-verifier-mcp` + `kafka-sre-ontology` provide deterministic, fail-closed domain truth** outside the LLM's reasoning loop. Combining them with Temporal **Pattern #19 (Non-Retryable Errors)** ensures that any policy/invariant violation halts immediately on Attempt 1, leaves an immutable audit trail in Temporal history + `x-ray`, and never reaches Kubernetes/Strimzi write activities.

---

## 5. Reproduction Commands

```bash
# 1. Run full local setup/upgrade/build/deploy (isolated to .local/)
./scripts/run-hw5.sh up

# 2. Verify cluster, Temporal loops, alwayson API, Go WorkflowTestSuite & go vet
./scripts/run-hw5.sh verify

# 3. Start local UI port-forwards (alwayson :18090, Temporal :18233, Cinny :18080, Ego :18001)
./scripts/run-hw5.sh start

# 4. Run smoke demo (demo-web + demo-kafka-sre + StatusInWorkflow + KafkaSRERemediationWorkflow)
./scripts/run-hw5.sh demo

# 5. Stop temporary local port-forwards (keeps abox KinD cluster healthy)
./scripts/run-hw5.sh stop

# 6. Clean demo workloads
./scripts/run-hw5.sh clean
```
