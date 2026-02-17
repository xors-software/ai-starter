# Migration Guide: Daytona, Runloop, or E2B → Agent Sandbox Kit

This guide helps teams currently using managed sandbox platforms (Daytona, Runloop, E2B) migrate to the self-hosted agent-sandbox-kit with minimal code changes.

---

## 1. Overview

The agent-sandbox-kit is a Kubernetes-native, self-hosted alternative to managed sandbox platforms. It provides:

- **REST API** for sandbox lifecycle (create, status, destroy)
- **NFS mounts** for user file storage at `/data/user`
- **Object storage** (GCS/Azure) for sync-back and hydration
- **Session tokens** for sandbox-to-backend authentication
- **Configurable isolation** via gVisor or Kata Containers

The migration effort is concentrated in the **orchestration layer**—the code that creates/destroys sandboxes and executes commands. Agent logic that reads/writes files and makes HTTP calls works identically inside the sandbox.

---

## 2. Concept Mapping Table

| Concept | Daytona | Runloop / E2B | Starter Kit Equivalent |
|---------|----------|----------------|-------------------------|
| **Create sandbox** | `daytona create` | `devbox.create()` | `POST /sandbox` |
| **Destroy sandbox** | `daytona delete` | `devbox.shutdown()` | `DELETE /sandbox/{id}` |
| **File read/write** | Volume mount | `devbox.read_file()` / `devbox.write_file()` | NFS mount at `/data/user` or Storage API (GCS/Azure) |
| **Execute command** | `daytona exec` | `devbox.execute()` | `kubectl exec` or Kubernetes API |
| **Snapshot/restore** | N/A | `devbox.snapshot()` | VolumeSnapshot CRD (Kubernetes-native) |
| **Warm pool** | N/A | Blueprint prebuilds | SandboxWarmPool CRD |
| **Isolation** | Container | MicroVM | gVisor or Kata (configurable via `runtimeClassName`) |

---

## 3. Migration Steps for Daytona Users

### Step 1: Replace Daytona CLI calls with orchestrator API calls

**Before (Daytona):**
```bash
# Create sandbox
daytona create --project my-project

# Delete sandbox
daytona delete
```

**After (Starter Kit):**
```bash
# Create sandbox
curl -X POST https://orchestrator.example.com/sandbox \
  -H "Content-Type: application/json" \
  -d '{"user_id": "user-123", "conversation_id": "conv-456"}'

# Response: {"sandbox_id": "sandbox-abc123", "token": "eyJ...", "status": "creating"}

# Delete sandbox
curl -X DELETE https://orchestrator.example.com/sandbox/sandbox-abc123
```

### Step 2: Update file access patterns

Daytona uses volume mounts. The starter kit mounts user data at `/data/user` via NFS. Ensure your agent code reads/writes under `/data/user` (or `/data/scratch` for ephemeral work).

**Before:** Paths depend on Daytona project layout.

**After:** Use `/data/user` for persistent files, `/data/scratch` for temporary work.

### Step 3: Configure NFS mounts

Deploy an NFS server (or use a managed NFS service) and set `NFS_SERVER` and `NFS_BASE_PATH` in your Helm values. User directories are created at `{basePath}/{user_id}`.

### Step 4: Set up auth tokens

The orchestrator returns a session token in the create response. Pass this token to the sandbox (it is injected as `SANDBOX_TOKEN`). When the agent calls your backend, it must send `Authorization: Bearer <token>`. Route sandbox traffic through the auth-gateway, which validates the token and forwards requests.

---

## 4. Migration Steps for Runloop / E2B Users

### Step 1: Replace SDK calls with HTTP API calls

**Before (Runloop/E2B Python SDK):**
```python
from runloop import RunloopClient

client = RunloopClient(api_key="...")
devbox = client.create()
# ... use devbox
devbox.shutdown()
```

**After (Starter Kit):**
```python
import requests

ORCHESTRATOR_URL = "https://orchestrator.example.com"

def create_sandbox(user_id: str, conversation_id: str) -> dict:
    resp = requests.post(
        f"{ORCHESTRATOR_URL}/sandbox",
        json={"user_id": user_id, "conversation_id": conversation_id},
    )
    resp.raise_for_status()
    return resp.json()

def destroy_sandbox(sandbox_id: str) -> None:
    resp = requests.delete(f"{ORCHESTRATOR_URL}/sandbox/{sandbox_id}")
    resp.raise_for_status()

# Usage
sandbox = create_sandbox("user-123", "conv-456")
sandbox_id = sandbox["sandbox_id"]
token = sandbox["token"]
# ... use sandbox
destroy_sandbox(sandbox_id)
```

### Step 2: Replace `devbox.read_file` / `devbox.write_file` with NFS or Storage API

**Before (Runloop/E2B):**
```python
content = devbox.read_file("/path/to/file.txt")
devbox.write_file("/path/to/output.txt", "hello")
```

**After (Starter Kit):** Files are on a shared NFS mount. If your orchestration layer runs outside the sandbox, use the Storage API (GCS/Azure) to read/write. If your agent runs *inside* the sandbox, use standard file I/O at `/data/user`:

```python
# Inside the sandbox (agent code)
USER_DATA = "/data/user"

def read_file(path: str) -> str:
    with open(f"{USER_DATA}/{path}", "r") as f:
        return f.read()

def write_file(path: str, content: str) -> None:
    with open(f"{USER_DATA}/{path}", "w") as f:
        f.write(content)
```

For external access (e.g., pre-populating files before sandbox start), use the storage backend:

```python
# Outside the sandbox (orchestrator / backend)
from google.cloud import storage  # or azure.storage.blob

def upload_user_file(user_id: str, key: str, content: bytes) -> None:
    client = storage.Client()
    bucket = client.bucket("agent-sandbox-files")
    blob = bucket.blob(f"users/{user_id}/{key}")
    blob.upload_from_string(content)
```

### Step 3: Replace `devbox.execute` with `kubectl exec`

**Before (Runloop/E2B):**
```python
result = devbox.execute("ls -la /workspace")
```

**After (Starter Kit):** Use `kubectl exec` or the Kubernetes API. The sandbox pod name matches the sandbox ID.

```bash
# Via kubectl
kubectl exec -n sandbox-system sandbox-abc123 -- ls -la /data/user
```

```python
# Via Python (using subprocess)
import subprocess

def exec_in_sandbox(sandbox_id: str, command: list[str]) -> tuple[int, str, str]:
    proc = subprocess.run(
        ["kubectl", "exec", "-n", "sandbox-system", sandbox_id, "--"] + command,
        capture_output=True,
        text=True,
    )
    return proc.returncode, proc.stdout, proc.stderr
```

For production, use the Kubernetes Python client:

```python
from kubernetes import client, config

config.load_incluster_config()  # or load_kube_config() for local dev
v1 = client.CoreV1Api()

def exec_in_sandbox(sandbox_id: str, command: list[str]) -> tuple[int, str, str]:
    resp = v1.connect_get_namespaced_pod_exec(
        sandbox_id,
        "sandbox-system",
        command=command,
        stderr=True,
        stdin=False,
        stdout=True,
        tty=False,
    )
    # resp is a stream; wrap with websocket or use exec stream API
    return 0, resp, ""
```

---

## 5. What Doesn't Change

- **Agent code** that reads/writes files under `/data/user` and `/data/scratch` works identically.
- **HTTP calls** from the agent to your backend work the same; you route them through the auth-gateway with the session token.
- **Environment variables** (`USER_ID`, `CONVERSATION_ID`, `SANDBOX_TOKEN`) are injected into the sandbox.
- **Resource limits** and security constraints are configured in SandboxTemplate, similar to how you'd configure a devbox image.

The switching cost is in the **orchestration layer** only: how you create sandboxes, destroy them, and execute commands. The runtime experience inside the sandbox is unchanged.

---

## 6. Code Examples

### Create sandbox (Python)

**Before (Daytona):**
```python
import subprocess
subprocess.run(["daytona", "create", "--project", "my-project"], check=True)
```

**Before (Runloop):**
```python
devbox = client.create(template="python-agent")
```

**After (Starter Kit):**
```python
import requests

resp = requests.post(
    "https://orchestrator.example.com/sandbox",
    json={
        "user_id": "user-123",
        "conversation_id": "conv-456",
        "template": "default",
        "allowed_operations": ["read", "write"],
    },
)
resp.raise_for_status()
data = resp.json()
sandbox_id = data["sandbox_id"]
token = data["token"]
```

### Create sandbox (curl)

```bash
curl -X POST https://orchestrator.example.com/sandbox \
  -H "Content-Type: application/json" \
  -d '{
    "user_id": "user-123",
    "conversation_id": "conv-456",
    "template": "default"
  }'
```

### Get sandbox status (Python)

```python
resp = requests.get(f"https://orchestrator.example.com/sandbox/{sandbox_id}")
resp.raise_for_status()
status = resp.json()  # {"sandbox_id": "...", "status": "running", ...}
```

### Get sandbox status (curl)

```bash
curl https://orchestrator.example.com/sandbox/sandbox-abc123
```

### Destroy sandbox (Python)

```python
resp = requests.delete(f"https://orchestrator.example.com/sandbox/{sandbox_id}")
resp.raise_for_status()  # 204 No Content
```

### Destroy sandbox (curl)

```bash
curl -X DELETE https://orchestrator.example.com/sandbox/sandbox-abc123
```

### Execute command (kubectl)

```bash
# List files in user data
kubectl exec -n sandbox-system sandbox-abc123 -- ls -la /data/user

# Run a script
kubectl exec -n sandbox-system sandbox-abc123 -- python /data/user/script.py

# Interactive shell (for debugging)
kubectl exec -it -n sandbox-system sandbox-abc123 -- /bin/sh
```

### Agent calling backend with token (Python, inside sandbox)

```python
import os
import requests

token = os.environ.get("SANDBOX_TOKEN")
backend_url = os.environ.get("BACKEND_URL", "http://auth-gateway:8081")

resp = requests.post(
    f"{backend_url}/api/action",
    headers={"Authorization": f"Bearer {token}"},
    json={"action": "process", "data": "..."},
)
resp.raise_for_status()
```

---

## 7. Checklist

Use this checklist to validate your migration is complete:

- [ ] **1.** All sandbox create calls use `POST /sandbox` with `user_id` and `conversation_id`.
- [ ] **2.** All sandbox destroy calls use `DELETE /sandbox/{id}`.
- [ ] **3.** File paths in agent code use `/data/user` for persistent data and `/data/scratch` for ephemeral data.
- [ ] **4.** NFS server is deployed and configured; `NFS_SERVER` and `NFS_BASE_PATH` are set in Helm values.
- [ ] **5.** Storage backend (GCS or Azure) is configured for sync-back; `STORAGE_BACKEND` and `STORAGE_BUCKET` are set.
- [ ] **6.** Session token from create response is passed to the sandbox (injected as `SANDBOX_TOKEN`).
- [ ] **7.** Sandbox-to-backend traffic is routed through the auth-gateway with `Authorization: Bearer <token>`.
- [ ] **8.** Command execution uses `kubectl exec` or Kubernetes API; pod name equals sandbox ID, namespace is `sandbox-system`.
- [ ] **9.** SandboxTemplate is configured with desired `runtimeClassName` (gvisor or kata-qemu).
- [ ] **10.** SandboxWarmPool is configured if you need pre-warmed sandboxes (optional).
- [ ] **11.** `TOKEN_SIGNING_KEY` is set to a secure value in production.
- [ ] **12.** Integration tests pass for create, status, destroy, file access, and command execution.

---

## Next Steps

- Deploy the kit: `helm install agent-sandbox-kit charts/agent-sandbox-kit/ -f charts/agent-sandbox-kit/values-gcp.yaml` (or `values-azure.yaml`).
- Run security validation: `make test-security`.
- See `manifests/` and `charts/agent-sandbox-kit/` for configuration options.
