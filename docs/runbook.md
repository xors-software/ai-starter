# Agent Sandbox Kit — Operational Runbook

This runbook provides procedures for day-to-day operations, troubleshooting, monitoring, incident response, maintenance, and data retention.

---

## 1. Common Operations

### 1.1 Deploy

**Prerequisites:** Kubernetes cluster, Helm 3+, container registry access, NFS server (or equivalent), object storage (GCS/Azure), Postgres (optional, for file metadata).

```bash
# Build and push images
export REGISTRY=ghcr.io/your-org
export VERSION=1.0.0
make docker-build docker-push

# Install CRDs (agent-sandbox controller must be installed separately)
kubectl apply -f manifests/

# Install via Helm (GCP)
helm upgrade --install agent-sandbox-kit charts/agent-sandbox-kit/ \
  -f charts/agent-sandbox-kit/values-gcp.yaml \
  --set orchestrator.env.TOKEN_SIGNING_KEY="$(openssl rand -base64 32)" \
  --set authGateway.env.TOKEN_SIGNING_KEY="<same-as-above>"

# Or Azure
helm upgrade --install agent-sandbox-kit charts/agent-sandbox-kit/ \
  -f charts/agent-sandbox-kit/values-azure.yaml \
  --set orchestrator.env.TOKEN_SIGNING_KEY="<secret>" \
  --set authGateway.env.TOKEN_SIGNING_KEY="<secret>"

# Verify
kubectl get pods -n sandbox-system
kubectl get sandboxclaims -n sandbox-system
```

**Post-deploy:** Ensure `TOKEN_SIGNING_KEY` is identical for orchestrator and auth-gateway. Store in a secret; do not commit.

---

### 1.2 Upgrade

```bash
# Build new images
make docker-build docker-push

# Upgrade Helm release
helm upgrade agent-sandbox-kit charts/agent-sandbox-kit/ \
  -f charts/agent-sandbox-kit/values-gcp.yaml \
  --set orchestrator.image.tag=$VERSION \
  --set authGateway.image.tag=$VERSION \
  --set storageSync.image.tag=$VERSION

# Rolling update will occur; monitor pod status
kubectl rollout status deployment/sandbox-orchestrator -n sandbox-system
kubectl rollout status deployment/sandbox-auth-gateway -n sandbox-system
```

**Note:** Existing sandbox pods are not automatically updated; they will be replaced when sandboxes are destroyed and recreated.

---

### 1.3 Rollback

```bash
# Rollback Helm release to previous revision
helm rollback agent-sandbox-kit -n sandbox-system

# Or rollback Kubernetes deployments directly
kubectl rollout undo deployment/sandbox-orchestrator -n sandbox-system
kubectl rollout undo deployment/sandbox-auth-gateway -n sandbox-system
```

**Caution:** Rollback does not revoke tokens already minted. If rolling back due to a token/key compromise, rotate the signing key and revoke active sessions (see 1.5).

---

### 1.4 Scale Warm Pool

The warm pool is controlled by the `SandboxWarmPool` CR (or equivalent in Helm values).

```bash
# Edit the warm pool size
kubectl edit sandboxwarmpool default-pool -n sandbox-system

# Or patch
kubectl patch sandboxwarmpool default-pool -n sandbox-system --type=merge -p '
{
  "spec": {
    "size": 10,
    "maxSize": 20
  }
}'
```

**Sizing guidance:**
- Dev: 2–3
- Production: ~10–20% of peak concurrent conversations
- Monitor `sandbox_warm_pool_available` to tune

---

### 1.5 Rotate Token Signing Key

**When:** Key compromise, routine rotation (e.g., quarterly), or personnel change.

```bash
# 1. Generate new key
NEW_KEY=$(openssl rand -base64 32)

# 2. Update both orchestrator and auth-gateway with new key
# (Use your secret manager: Vault, K8s Secret, etc.)
kubectl create secret generic sandbox-token-key -n sandbox-system \
  --from-literal=signing-key="$NEW_KEY" --dry-run=client -o yaml | kubectl apply -f -

# 3. Update deployments to use the secret
# Patch env to use valueFrom.secretKeyRef for TOKEN_SIGNING_KEY

# 4. Restart both services to pick up new key
kubectl rollout restart deployment/sandbox-orchestrator -n sandbox-system
kubectl rollout restart deployment/sandbox-auth-gateway -n sandbox-system

# 5. All existing tokens are invalidated immediately (different signing key)
# Active sandboxes will get 401 from gateway; users need to create new sandboxes
```

**Graceful rotation (optional):** Run both old and new keys during a short overlap, then remove old key. Requires gateway/orchestrator support for multiple keys.

---

## 2. Troubleshooting

### 2.1 Sandbox Stuck in Creating

**Symptoms:** SandboxClaim status remains `creating` or `pending`; user never gets a ready sandbox.

**Checks:**

```bash
# Inspect SandboxClaim
kubectl get sandboxclaim -n sandbox-system -o wide
kubectl describe sandboxclaim <name> -n sandbox-system

# Check controller logs (agent-sandbox controller)
kubectl logs -n sandbox-system -l app.kubernetes.io/component=agent-sandbox-controller --tail=100

# Check for pending pods
kubectl get pods -n sandbox-system -l app.kubernetes.io/component=sandbox

# Common causes:
# - ImagePullBackOff: wrong image, missing pull secret
# - Pending: resource quotas, node taints, no warm pool capacity
# - CrashLoopBackOff: init container (storage-sync) failing
```

**Init container (storage-sync) failure:**
- Verify `USER_ID` is set (from pod labels).
- Check `DATABASE_URL` if metadata DB is used.
- Check `STORAGE_BUCKET`, `STORAGE_BACKEND`, and cloud credentials.
- Check NFS mount: `path /users/{user_id}` must exist and be accessible.

**Resolution:** Fix underlying issue; delete SandboxClaim to retry: `kubectl delete sandboxclaim <name> -n sandbox-system`

---

### 2.2 High Startup Latency

**Symptoms:** Sandbox creation takes >30s; users report slow experience.

**Checks:**

```bash
# Check warm pool utilization
kubectl get sandboxwarmpool -n sandbox-system
# If warm pool is empty, new sandboxes are cold-started

# Check init container duration
kubectl get pods -n sandbox-system -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.status.initContainerStatuses[*].state}{"\n"}{end}'

# Check NFS mount latency (from a sandbox pod)
kubectl exec -it <sandbox-pod> -n sandbox-system -- sh -c "time ls /data/user"
```

**Mitigations:**
- Increase warm pool size.
- Optimize storage-sync hydrate: reduce file count, use parallel downloads.
- Use regional NFS or move to object-storage-only with lazy hydration.
- Consider pre-warming with user-specific data on first request.

---

### 2.3 Storage Sync Failures

**Symptoms:** Files not appearing in sandbox after hydration; files not uploaded on sync-back.

**Checks:**

```bash
# Check storage-sync logs (init or sidecar)
kubectl logs <sandbox-pod> -n sandbox-system -c storage-sync-hydrate
kubectl logs <sandbox-pod> -n sandbox-system -c storage-sync-back

# Verify object storage connectivity
kubectl run -it --rm debug --image=google/cloud-sdk --restart=Never -- \
  gsutil ls gs://<bucket>/users/<user_id>/

# Check NFS mount and permissions
kubectl exec <sandbox-pod> -n sandbox-system -- ls -la /data/user
```

**Common causes:**
- Wrong `STORAGE_BUCKET` or `STORAGE_BACKEND`.
- Missing or invalid cloud credentials (GCP ADC, Azure identity).
- NFS path `/users/{user_id}` not writable.
- Database connection failure (metadata tracking optional but may affect behavior).

---

### 2.4 Token Validation Errors

**Symptoms:** Sandbox receives 401 from gateway; "invalid token" or "token revoked".

**Checks:**

```bash
# Verify orchestrator and gateway use same TOKEN_SIGNING_KEY
kubectl get deployment sandbox-orchestrator sandbox-auth-gateway -n sandbox-system -o yaml | grep -A2 TOKEN_SIGNING_KEY

# Check gateway logs
kubectl logs -l app.kubernetes.io/component=auth-gateway -n sandbox-system --tail=50

# Decode JWT (jwt.io or CLI) to verify claims and expiry
```

**Common causes:**
- Key mismatch between orchestrator and gateway.
- Token expired (check `TOKEN_TTL`).
- Token revoked (sandbox deleted).
- Clock skew between components.

---

### 2.5 NetworkPolicy Blocking Legitimate Traffic

**Symptoms:** Sandbox cannot reach gateway; DNS resolution fails; health checks fail.

**Checks:**

```bash
# List NetworkPolicies
kubectl get networkpolicies -n sandbox-system

# Verify pod labels match policy selectors
kubectl get pods -n sandbox-system --show-labels

# Test connectivity from sandbox to gateway
kubectl exec <sandbox-pod> -n sandbox-system -- wget -qO- http://<auth-gateway-svc>:8081/health

# Check if DNS is allowed (kube-dns in kube-system)
kubectl get networkpolicy sandbox-allow-dns -n sandbox-system -o yaml
```

**Resolution:** Ensure sandbox pods have `app.kubernetes.io/component: sandbox`; gateway has `app.kubernetes.io/component: auth-gateway`. Adjust policies if gateway service name or port changed.

---

## 3. Monitoring

### 3.1 Key Metrics

| Metric | Description | Alert Threshold |
|--------|-------------|-----------------|
| `sandbox_startup_latency_seconds` | Time from SandboxClaim create to Ready | p99 > 60s |
| `sandbox_warm_pool_available` | Number of warm pods ready for allocation | < 1 |
| `sandbox_warm_pool_utilization` | Warm pool fill rate | < 50% when demand high |
| `token_mint_total` | Tokens minted per minute | Sudden spike (possible abuse) |
| `token_revoke_total` | Tokens revoked per minute | — |
| `storage_sync_duration_seconds` | Hydrate/sync-back duration | p99 > 120s |
| `gateway_request_total` | Requests by status code | 5xx rate > 1% |
| `gateway_request_duration_seconds` | Request latency | p99 > 5s |
| `gateway_rate_limit_exceeded_total` | Rate limit hits per session | > 10/min per session |

### 3.2 Dashboards

Create dashboards for:
- Sandbox lifecycle: create rate, destroy rate, active count.
- Warm pool: available, in-use, recycle events.
- Gateway: RPS, error rate, latency by endpoint.
- Storage sync: hydrate/sync-back duration, failure rate.

### 3.3 Logging

Ensure structured JSON logs from orchestrator and gateway are collected. Key fields:
- `sandbox_id`, `user_id`, `conversation_id`
- `event`: `sandbox_created`, `sandbox_destroyed`, `token_minted`, `request_proxied`
- `status_code`, `error`

---

## 4. Incident Response

### 4.1 Sandbox Breach (Runtime Compromise)

**Indicators:** Unusual process behavior, unexpected network traffic (if policies bypassed), CVE in runtime.

**Actions:**
1. **Contain:** Delete affected SandboxClaim(s) to terminate sandbox pods.
2. **Revoke:** Ensure tokens for affected conversations are revoked (automatic on delete if `RevokeByConversation` is implemented).
3. **Investigate:** Preserve pod logs, audit logs; determine scope (single user vs. multiple).
4. **Notify:** Per incident policy; notify affected users if data exposure suspected.
5. **Remediate:** Patch runtime, rotate signing key if token exfiltration possible, update NetworkPolicy if bypassed.

---

### 4.2 Data Leak (Cross-Tenant or Exfiltration)

**Indicators:** User reports seeing another user's data; anomalous gateway request volume; alerts on bulk downloads.

**Actions:**
1. **Contain:** Disable affected sandboxes; consider disabling new sandbox creation temporarily.
2. **Assess:** Determine leak vector (NFS misconfig, gateway logic, backend).
3. **Revoke:** Revoke tokens for affected sessions.
4. **Fix:** Correct NFS exports, gateway logic, or backend authorization.
5. **Notify:** Per GDPR/regulatory requirements; document in incident report.

---

### 4.3 Service Outage

**Indicators:** Orchestrator/gateway down; health checks failing; no new sandboxes.

**Actions:**
1. **Check:** `kubectl get pods -n sandbox-system`; check cluster and node health.
2. **Restart:** `kubectl rollout restart deployment/sandbox-orchestrator -n sandbox-system` (and gateway if needed).
3. **Scale:** Increase replicas if load spike.
4. **Dependencies:** Verify NFS, object storage, Postgres, and CRD controller are available.
5. **Communicate:** Status page, user notification per SLA.

---

## 5. Maintenance

### 5.1 Updating Container Images

```bash
# Build and push
make docker-build docker-push

# Update Helm
helm upgrade agent-sandbox-kit charts/agent-sandbox-kit/ \
  -f charts/agent-sandbox-kit/values-gcp.yaml \
  --set orchestrator.image.tag=$VERSION \
  --set authGateway.image.tag=$VERSION \
  --set storageSync.image.tag=$VERSION
```

Use immutable tags (e.g., `1.0.1`) rather than `latest` in production.

---

### 5.2 Rotating Credentials

| Credential | Rotation Frequency | Procedure |
|------------|--------------------|-----------|
| Token signing key | Quarterly or on compromise | See 1.5 |
| Database URL | Per policy | Update secret; restart orchestrator, storage-sync |
| Object storage (GCS/Azure) | Per policy | Rotate service account key; update secret; restart storage-sync |
| NFS credentials | Per policy | Update NFS server; remount may require pod restart |

---

### 5.3 Applying Security Patches

1. Update base images (e.g., `gcr.io/distroless/base` or Alpine).
2. Rebuild and scan images (e.g., Trivy, Snyk).
3. Deploy during maintenance window.
4. Monitor for regressions.

---

### 5.4 Database Maintenance

```bash
# Postgres: vacuum, analyze
kubectl exec -it <postgres-pod> -n sandbox-system -- psql -U sandbox -d sandbox -c "VACUUM ANALYZE file_metadata;"

# Backup before major upgrades
pg_dump $DATABASE_URL > backup_$(date +%Y%m%d).sql
```

---

## 6. Data Retention

### 6.1 Archiving Stale Data

- **Object storage:** Implement lifecycle policies (e.g., GCS Object Lifecycle, Azure Blob lifecycle) to transition or delete objects older than retention period (e.g., 90 days).
- **File metadata DB:** Periodic job to delete rows older than retention.
- **NFS:** Clean up user directories for inactive users per policy.

---

### 6.2 Handling Deletion Requests (GDPR)

**Right to erasure:** User requests deletion of their data.

**Procedure:**
1. Identify user_id from request.
2. Delete user data from object storage: `gsutil -m rm gs://bucket/users/{user_id}/**`
3. Delete from file_metadata: `DELETE FROM file_metadata WHERE user_id = $1`
4. Delete NFS directory: `/users/{user_id}` (if applicable)
5. Revoke any active tokens for that user (if conversation-to-user mapping exists)
6. Document deletion in audit log.

**Note:** Sandbox scratch and ephemeral data are destroyed when sandbox is deleted; no separate retention for scratch.

---

## Document History

| Version | Date | Author | Changes |
|---------|------|--------|---------|
| 1.0 | — | — | Initial runbook |
