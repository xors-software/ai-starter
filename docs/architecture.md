# Agent Sandbox Infrastructure Starter Kit — Architecture

**Version:** 1.0  
**Audience:** Senior engineers, client teams integrating AI agent sandboxes  
**Last updated:** February 2026

---

## 1. Overview

The **Agent Sandbox Infrastructure Starter Kit** provides a production-ready foundation for running untrusted AI agent code in isolated, ephemeral environments. It is designed for applications where users or AI assistants execute code (e.g., data analysis, file manipulation, API calls) that must be sandboxed from your backend and other users.

The kit is built on three pillars:

| Pillar | Technology |
|--------|------------|
| **Sandbox lifecycle** | [kubernetes-sigs/agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox) — CRDs for templates, warm pools, and claims |
| **Storage** | Cloud-agnostic object storage (GCS / Azure Blob) + NFS + Postgres metadata |
| **Networking** | Zero-trust model with JWT session tokens and gateway-mediated access |

It is **cloud-agnostic**: the same codebase deploys to GCP (GKE) and Azure (AKS) with minimal configuration changes. The storage layer abstracts GCS and Azure Blob behind a common interface; NFS is provided by Cloud Filestore (GCP) or Azure Files (Azure).

---

## 2. System Layers

The architecture is organized into four horizontal layers. Each layer has clear responsibilities and minimal coupling to the layers above and below.

```
┌─────────────────────────────────────────────────────────────────────────────┐
│  Layer 4: Orchestration                                                      │
│  Thin Go service managing lifecycle via K8s API (create/delete SandboxClaim) │
└─────────────────────────────────────────────────────────────────────────────┘
                                      │
┌─────────────────────────────────────────────────────────────────────────────┐
│  Layer 3: Auth & Network                                                     │
│  JWT session tokens • Auth gateway proxy • NetworkPolicy enforcement         │
└─────────────────────────────────────────────────────────────────────────────┘
                                      │
┌─────────────────────────────────────────────────────────────────────────────┐
│  Layer 2: Storage                                                            │
│  Object storage (durable) • NFS (sandbox-local cache) • Postgres (metadata)  │
└─────────────────────────────────────────────────────────────────────────────┘
                                      │
┌─────────────────────────────────────────────────────────────────────────────┐
│  Layer 1: Sandbox Runtime                                                    │
│  SandboxTemplate • SandboxWarmPool • SandboxClaim CRDs on Kubernetes         │
└─────────────────────────────────────────────────────────────────────────────┘
```

### Layer 1: Sandbox Runtime

The lowest layer is the **sandbox runtime**, implemented via the agent-sandbox Kubernetes CRDs:

- **SandboxTemplate** — Defines the base configuration for sandbox pods: container image, resources, security context, volumes, init containers, and runtime class (gVisor or Kata).
- **SandboxWarmPool** — Maintains a pool of pre-warmed pods ready for instant allocation. When a SandboxClaim is created, the controller matches it to a warm pod, eliminating cold-start latency.
- **SandboxClaim** — A user-facing resource representing a sandbox allocation. The application creates a SandboxClaim; the agent-sandbox controller provisions a pod (from the warm pool or on-demand) and binds it to the claim.

The agent-sandbox controller is installed separately (see [Quickstart](#component-details)) and is maintained by the Kubernetes SIG.

### Layer 2: Storage

Storage is split into three components:

- **Object storage (GCS / Azure Blob)** — The durable, authoritative store for user files. The backend can read and write files without mounting volumes; presigned URLs enable direct client-to-storage uploads.
- **NFS** — A sandbox-local cache mounted at `/data/user`. Files are hydrated from object storage into NFS at sandbox start and synced back on teardown. NFS provides low-latency access for the sandbox workload.
- **Postgres** — Metadata database tracking file paths, storage keys, sizes, and content hashes. Enables the backend to list and query user files without touching the sandbox.

### Layer 3: Auth & Network

- **JWT session tokens** — Short-lived tokens scoped to `user_id`, `conversation_id`, and `sandbox_id`. Minted when a sandbox is created and revoked when it is destroyed.
- **Auth gateway** — A reverse proxy that validates tokens, enforces rate limits, sanitizes request bodies (injecting identity from the token), and forwards requests to the backend. All sandbox egress is restricted to this gateway.
- **NetworkPolicy** — Default-deny egress; sandbox pods can only reach the auth gateway and CoreDNS. No internet access, no cross-sandbox communication.

### Layer 4: Orchestration

A thin Go service that exposes a REST API for sandbox lifecycle. It creates and deletes SandboxClaims via the Kubernetes API, mints and revokes session tokens, and injects tokens into sandbox pods. It does not run user code; it only manages the lifecycle.

---

## 3. Data Flow

The following walkthrough describes the end-to-end flow from conversation start to sandbox teardown.

### 3.1 Conversation Starts → Sandbox Creation

```
┌──────────────┐     POST /sandbox      ┌──────────────┐     Create SandboxClaim     ┌─────────────────┐
│  Application │ ────────────────────► │ Orchestrator │ ─────────────────────────► │  K8s API        │
│  (Backend)   │  {user_id, conv_id}   │              │                             │  (agent-sandbox)│
└──────────────┘                       └──────────────┘                             └─────────────────┘
                                              │                                              │
                                              │ Mint JWT                                      │ Warm pool
                                              │ Inject token                                  │ allocates pod
                                              ▼                                              ▼
                                       ┌──────────────┐                             ┌─────────────────┐
                                       │ Token Service│                             │  Sandbox Pod     │
                                       │ (in-memory)  │                             │  (from template) │
                                       └──────────────┘                             └─────────────────┘
```

1. The application calls `POST /sandbox` with `user_id` and `conversation_id`.
2. The orchestrator creates a **SandboxClaim** via the Kubernetes API.
3. The agent-sandbox controller matches the claim to a warm pod (or provisions one on-demand).
4. The orchestrator mints a **session token** (JWT) scoped to the user, conversation, and sandbox.
5. The orchestrator patches the SandboxClaim to inject `SANDBOX_TOKEN` as an environment variable.
6. The orchestrator returns `sandbox_id`, `token`, and `status` to the application.

### 3.2 Storage Hydration

```
┌─────────────────┐   init container    ┌─────────────────┐   List + Get           ┌─────────────────┐
│  Sandbox Pod    │ ─────────────────► │ storage-sync    │ ─────────────────────► │  Object Storage │
│  (starting)     │   SYNC_MODE=hydrate  │ (hydrate)       │   (users/{user_id}/)   │  (GCS/Azure)     │
└─────────────────┘                     └─────────────────┘                        └─────────────────┘
         │                                       │
         │                                       │ Write files
         │                                       ▼
         │                               ┌─────────────────┐
         │                               │  NFS mount       │
         │                               │  /data/user      │
         └──────────────────────────────│  (user files)    │
                                        └─────────────────┘
```

1. The SandboxTemplate defines an **init container** (`storage-sync-hydrate`) that runs before the main sandbox container.
2. The init container lists objects under `users/{user_id}/` in object storage.
3. It downloads each file and writes it to the NFS mount at `/data/user`.
4. When hydration completes, the main sandbox container starts with a populated `/data/user`.

### 3.3 Session Token and Sandbox Execution

```
┌─────────────────┐   Bearer <token>    ┌─────────────────┐   X-Sandbox-* headers   ┌─────────────────┐
│  Sandbox Pod    │ ─────────────────► │  Auth Gateway   │ ─────────────────────► │  Backend        │
│  (agent code)   │   (all egress)      │  (validate,     │   (user_id from token) │  (your app)     │
└─────────────────┘                     │   rate limit)   │                        └─────────────────┘
                                        └─────────────────┘
```

1. The sandbox runs with `SANDBOX_TOKEN` in its environment.
2. All outbound requests from the sandbox go to the **auth gateway** (enforced by NetworkPolicy).
3. The gateway validates the JWT, checks rate limits, and strips/injects `user_id` from the token (preventing impersonation).
4. The gateway forwards the request to the backend with `X-Sandbox-User-ID`, `X-Sandbox-Conversation-ID`, and `X-Sandbox-ID` headers.

### 3.4 Teardown

```
┌──────────────┐     DELETE /sandbox    ┌──────────────┐
│  Application │ ────────────────────► │ Orchestrator │
└──────────────┘                       └──────────────┘
                                              │
                    ┌─────────────────────────┼─────────────────────────┐
                    │                         │                         │
                    ▼                         ▼                         ▼
             Revoke token              Delete SandboxClaim        (controller
             (token service)           (K8s API)                 deletes pod)
                                              │
                                              │ PreStop / sidecar
                                              ▼
                                       ┌─────────────────┐   Put (modified)    ┌─────────────────┐
                                       │ storage-sync     │ ─────────────────► │  Object Storage │
                                       │ SYNC_MODE=sync-back                   │  (GCS/Azure)     │
                                       └─────────────────┘                     └─────────────────┘
```

1. The application calls `DELETE /sandbox/{id}`.
2. The orchestrator **revokes** the session token (subsequent requests with that token are rejected).
3. The orchestrator **deletes the SandboxClaim**.
4. The agent-sandbox controller begins pod termination. The SandboxTemplate's `terminationGracePeriodSeconds: 60` allows time for sync-back.
5. A **sync-back** process (preStop hook or sidecar) uploads modified files from NFS to object storage and updates Postgres metadata.
6. The pod is deleted.

---

## 4. Key Design Decisions

### 4.1 agent-sandbox CRD over Raw Kubernetes Primitives

**Decision:** Use SandboxTemplate, SandboxWarmPool, and SandboxClaim from kubernetes-sigs/agent-sandbox instead of managing raw Pods and Deployments.

**Rationale:**

- **Warm pools** — Pre-warmed pods eliminate cold-start latency. Implementing this with raw K8s would require custom controllers and state machines.
- **Hibernation** — The agent-sandbox project is exploring hibernation (pause/resume) for cost optimization; adopting the CRD future-proofs for that.
- **Community maintenance** — The SIG maintains the controller, CRDs, and compatibility with Kubernetes releases.
- **Declarative model** — SandboxClaim is a clear, auditable representation of "user X has sandbox Y."

### 4.2 NFS + Object Storage over PVC-per-User

**Decision:** Use object storage as the durable store and NFS as a sandbox-local cache, rather than a PersistentVolumeClaim per user.

**Rationale:**

- **Backend access** — The backend can read and write files via the storage API without mounting volumes. With PVC-per-user, the backend would need to run in the same pod or use a shared filesystem.
- **Presigned uploads** — Clients can upload files directly to GCS/Azure via presigned URLs, bypassing the sandbox and backend for large uploads.
- **Durability** — Object storage provides 11 nines durability; NFS is a cache that can be rebuilt from object storage.
- **Multi-sandbox** — The same user can have multiple sandboxes (e.g., different conversations); each gets a copy of the user's files in its NFS mount, avoiding PVC binding conflicts.

### 4.3 gVisor Default over MicroVMs

**Decision:** Use gVisor (runsc) as the default runtime; Kata Containers (microVMs) available for Azure Government and other high-assurance environments.

**Rationale:**

- **Sufficient for trusted code** — For most AI agent workloads (Python, Node, shell scripts), gVisor's user-space kernel provides strong isolation without the overhead of a full VM.
- **One-line GKE config** — GKE supports gVisor via a Sandbox node pool; no additional infrastructure.
- **Kata for gov cloud** — Azure Government and other regulated environments may require hardware-level isolation; Kata is supported on AKS with the Kata Containers add-on.

### 4.4 Gateway Pattern over Direct Sandbox-to-Backend

**Decision:** All sandbox egress flows through an auth gateway; sandboxes cannot reach the backend directly.

**Rationale:**

- **Untrusted environment** — Sandbox code may be malicious or buggy. Direct access would require the backend to trust the sandbox's identity claims.
- **Token scope validation** — The gateway validates JWTs and enforces that `user_id` and `conversation_id` in requests match the token. Request bodies are sanitized to prevent impersonation.
- **Rate limiting** — Per-session rate limits (e.g., 50 RPS) prevent a compromised sandbox from overwhelming the backend.
- **Audit trail** — All sandbox-to-backend traffic is logged at the gateway.

---

## 5. Component Details

### 5.1 Orchestrator

| Attribute | Value |
|-----------|-------|
| **Language** | Go |
| **Size** | ~500 LOC (handler + sandbox client + main) |
| **Port** | 8080 |
| **Endpoints** | `POST /sandbox`, `GET /sandbox/{id}`, `DELETE /sandbox/{id}`, `GET /health` |

The orchestrator is a thin HTTP service that:

- Creates SandboxClaims via the Kubernetes dynamic client (GVR: `agent-sandbox.sigs.k8s.io/v1alpha1/sandboxclaims`).
- Mints JWT session tokens via the token service.
- Patches SandboxClaims to inject `SANDBOX_TOKEN` as an env var.
- Revokes tokens and deletes SandboxClaims on teardown.

It does not run user code. It only manages lifecycle and delegates pod provisioning to the agent-sandbox controller.

**Example request:**

```bash
curl -X POST http://orchestrator:8080/sandbox \
  -H "Content-Type: application/json" \
  -d '{"user_id":"user-123","conversation_id":"conv-456"}'
```

**Example response:**

```json
{
  "sandbox_id": "sandbox-abc123",
  "conversation_id": "conv-456",
  "status": "creating",
  "token": "eyJhbGciOiJIUzI1NiIs..."
}
```

### 5.2 Auth Gateway

| Attribute | Value |
|-----------|-------|
| **Language** | Go |
| **Port** | 8081 |
| **Role** | Reverse proxy + JWT validation + rate limiting |

The auth gateway:

1. **Validates** the `Authorization: Bearer <token>` header using the shared token service.
2. **Rate limits** per sandbox (default 50 RPS).
3. **Sanitizes** POST/PUT/PATCH bodies: replaces `user_id` and `conversation_id` with values from the token (prevents impersonation).
4. **Forwards** to the backend with `X-Sandbox-User-ID`, `X-Sandbox-Conversation-ID`, `X-Sandbox-ID` headers.
5. **Strips** the `Authorization` header before forwarding (the backend receives trusted headers, not the raw token).

NetworkPolicy ensures sandbox pods can only reach this gateway.

### 5.3 Storage-Sync

| Attribute | Value |
|-----------|-------|
| **Language** | Go |
| **Modes** | `hydrate` (init container), `sync-back` (sidecar or preStop), `watch` (periodic sync) |

**Hydrate (init container):**

- Runs before the main sandbox container.
- Lists objects under `users/{user_id}/` in object storage.
- Downloads each file to the NFS mount at `/data/user`.
- Exits; main container starts with populated files.

**Sync-back:**

- Walks the NFS mount, uploads modified files to object storage.
- Updates Postgres `file_metadata` table with path, storage key, size, content hash.
- Invoked on pod shutdown (preStop hook or sidecar receiving SIGTERM).

**Watch (optional):**

- Runs as a sidecar, syncs every 30 seconds.
- Useful for long-running sandboxes where you want incremental backups.

### 5.4 Storage Library

| Attribute | Value |
|-----------|-------|
| **Interface** | `Put`, `Get`, `List`, `Delete`, `PresignUpload` |
| **Backends** | GCS, Azure Blob |
| **Selection** | `STORAGE_BACKEND` env var (`gcs` or `azure`) |

The storage package (`lib/storage`) provides a cloud-agnostic interface. Implementations:

- **GCS** — Uses `cloud.google.com/go/storage` with Application Default Credentials. PresignUpload uses SignedURL with V4 signing.
- **Azure** — Uses `azblob` with DefaultAzureCredential (managed identity, CLI, env vars). PresignUpload requires UserDelegationCredential; the starter kit documents the pattern.

### 5.5 Token Service

| Attribute | Value |
|-----------|-------|
| **Format** | JWT (HS256) |
| **Claims** | `user_id`, `conversation_id`, `sandbox_id`, `allowed_operations` |
| **Operations** | `Mint`, `Validate`, `Revoke`, `RevokeByConversation`, `CleanupExpired` |

The token service mints short-lived JWTs (default 1h TTL). Revocation is in-memory in the starter kit; production deployments should use Redis or Postgres for a shared revocation set. `CleanupExpired` is called periodically to prevent unbounded growth.

---

## 6. Cloud Provider Matrix

| Component | GCP | Azure |
|-----------|-----|-------|
| **Kubernetes** | GKE | AKS |
| **Object storage** | Google Cloud Storage (GCS) | Azure Blob Storage |
| **NFS** | Cloud Filestore | Azure Files (NFS protocol) |
| **Database** | Cloud SQL for PostgreSQL | Azure Database for PostgreSQL |
| **Sandbox runtime** | gVisor (runsc) | Kata Containers (kata-qemu) or runc |
| **Identity** | Workload Identity | Azure Workload Identity |
| **Credentials** | Application Default Credentials | DefaultAzureCredential |

**GCP values file:** `charts/agent-sandbox-kit/values-gcp.yaml`  
**Azure values file:** `charts/agent-sandbox-kit/values-azure.yaml`

---

## 7. Security Model

The kit implements a **zero-trust** security model: no implicit trust of the sandbox environment.

### 7.1 Isolation

| Mechanism | Description |
|-----------|-------------|
| **gVisor / Kata** | Kernel-level isolation. gVisor uses a user-space kernel; Kata runs each pod in a lightweight VM. |
| **Dropped capabilities** | `capabilities.drop: [ALL]` — no `CAP_NET_RAW`, `CAP_SYS_ADMIN`, etc. |
| **Read-only rootfs** | `readOnlyRootFilesystem: true` — prevents modification of the container image. |
| **Non-root** | `runAsUser: 1000`, `runAsGroup: 1000` — no root inside the container. |
| **No privilege escalation** | `allowPrivilegeEscalation: false` |
| **No service account token** | `automountServiceAccountToken: false` — sandbox cannot call the K8s API. |

### 7.2 Token Scope

- JWTs are scoped to `user_id`, `conversation_id`, and `sandbox_id`.
- The auth gateway injects these from the token; the sandbox cannot impersonate another user.
- Tokens are short-lived (default 1h) and revoked on sandbox teardown.

### 7.3 NetworkPolicy

- **Default egress:** DENY ALL.
- **Allowed egress:** Auth gateway (port 8081), CoreDNS (port 53).
- **Ingress:** Sandbox pods accept traffic only from the orchestrator (for health/exec).

Sandboxes cannot reach the internet, other sandboxes, or the backend directly.

### 7.4 Gateway-Mediated Access

All sandbox-to-backend traffic flows through the auth gateway. The gateway:

- Validates the JWT before forwarding.
- Replaces `user_id` in request bodies with the token's `user_id`.
- Enforces per-session rate limits.
- Strips the sandbox token from the request (backend receives `X-Sandbox-*` headers).

### 7.5 Audit

The migrations define `file_audit_log` and `sandbox_audit_log` tables for compliance (GDPR) and debugging. The starter kit provides the schema; application code should write audit entries for file and sandbox lifecycle events.

---

## Appendix A: Quickstart

```bash
# Install agent-sandbox CRDs and controller
kubectl apply -f https://raw.githubusercontent.com/kubernetes-sigs/agent-sandbox/main/config/crd/bases/...

# Deploy the kit (GCP or Azure)
./scripts/quickstart.sh gcp   # or: azure

# Create a sandbox
curl -X POST http://localhost:8080/sandbox \
  -H "Content-Type: application/json" \
  -d '{"user_id":"user-1","conversation_id":"conv-1"}'
```

See `scripts/quickstart.sh` for the full sequence.

---

## Appendix B: File Layout

```
ai-starter/
├── charts/agent-sandbox-kit/     # Helm chart
├── lib/
│   ├── storage/                 # GCS + Azure storage backend
│   └── token/                   # JWT mint/validate/revoke
├── manifests/                   # Raw K8s manifests (sandbox-template, warm-pool, network-policy)
├── migrations/                  # Postgres schema (file_metadata, audit logs)
├── services/
│   ├── orchestrator/            # Lifecycle API
│   ├── auth-gateway/            # Reverse proxy + JWT + rate limit
│   └── storage-sync/            # Hydrate / sync-back
├── scripts/quickstart.sh
└── tests/
    ├── integration/
    └── security/
```

---

*This document is maintained with the Agent Sandbox Infrastructure Starter Kit. For questions or contributions, refer to the project repository.*
