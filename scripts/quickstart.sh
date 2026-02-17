#!/usr/bin/env bash
# Quickstart script for agent-sandbox-kit.
# Gets you from zero to a running sandbox environment in 30 minutes.
#
# Prerequisites:
#   - kubectl configured with cluster access
#   - helm v3 installed
#   - Docker (for building images)
#
# Usage:
#   ./scripts/quickstart.sh [gcp|azure]

set -euo pipefail

CLOUD="${1:-gcp}"
NAMESPACE="sandbox-system"
REGISTRY="${REGISTRY:-ghcr.io/your-org}"

echo "============================================="
echo "  Agent Sandbox Kit — Quickstart"
echo "  Cloud: ${CLOUD}"
echo "============================================="
echo ""

# Step 1: Validate prerequisites.
echo "→ Checking prerequisites..."
for cmd in kubectl helm docker; do
  if ! command -v "${cmd}" &>/dev/null; then
    echo "ERROR: ${cmd} is required but not installed."
    exit 1
  fi
done

# Verify cluster access.
if ! kubectl cluster-info &>/dev/null; then
  echo "ERROR: Cannot connect to Kubernetes cluster. Configure kubectl first."
  exit 1
fi
echo "  kubectl: $(kubectl version --client -o json | python3 -c 'import sys,json; print(json.load(sys.stdin)["clientVersion"]["gitVersion"])')"
echo "  helm: $(helm version --short)"
echo "  cluster: $(kubectl config current-context)"
echo ""

# Step 2: Install agent-sandbox CRD and controller.
echo "→ Installing agent-sandbox controller..."
echo "  (If this fails, install manually from https://github.com/kubernetes-sigs/agent-sandbox)"
kubectl apply -f https://raw.githubusercontent.com/kubernetes-sigs/agent-sandbox/main/config/crd/bases/agent-sandbox.sigs.k8s.io_sandboxtemplates.yaml 2>/dev/null || \
  echo "  ⚠ CRD installation failed — you may need to install the agent-sandbox controller manually."
kubectl apply -f https://raw.githubusercontent.com/kubernetes-sigs/agent-sandbox/main/config/crd/bases/agent-sandbox.sigs.k8s.io_sandboxclaims.yaml 2>/dev/null || true
kubectl apply -f https://raw.githubusercontent.com/kubernetes-sigs/agent-sandbox/main/config/crd/bases/agent-sandbox.sigs.k8s.io_sandboxwarmpools.yaml 2>/dev/null || true
echo ""

# Step 3: Build and push images.
echo "→ Building container images..."
for svc in orchestrator auth-gateway storage-sync; do
  echo "  Building ${svc}..."
  docker build -t "${REGISTRY}/sandbox-${svc}:latest" -f "services/${svc}/Dockerfile" .
done
echo ""

echo "→ Pushing container images..."
for svc in orchestrator auth-gateway storage-sync; do
  echo "  Pushing ${svc}..."
  docker push "${REGISTRY}/sandbox-${svc}:latest" 2>/dev/null || \
    echo "  ⚠ Push failed for ${svc} — you may need to authenticate with your registry."
done
echo ""

# Step 4: Create namespace.
echo "→ Creating namespace ${NAMESPACE}..."
kubectl create namespace "${NAMESPACE}" 2>/dev/null || echo "  Namespace already exists."
echo ""

# Step 5: Run database migrations (if Postgres is available).
echo "→ Database migrations..."
echo "  To apply migrations, install golang-migrate and run:"
echo "    migrate -path migrations/ -database \$DATABASE_URL up"
echo "  Or apply manually:"
echo "    psql \$DATABASE_URL < migrations/000001_create_file_metadata.up.sql"
echo "    psql \$DATABASE_URL < migrations/000002_create_file_audit_log.up.sql"
echo "    psql \$DATABASE_URL < migrations/000003_create_sandbox_audit_log.up.sql"
echo ""

# Step 6: Deploy with Helm.
echo "→ Deploying with Helm (${CLOUD} values)..."
VALUES_FILE="charts/agent-sandbox-kit/values-${CLOUD}.yaml"
if [[ ! -f "${VALUES_FILE}" ]]; then
  echo "ERROR: Values file not found: ${VALUES_FILE}"
  exit 1
fi

helm upgrade --install agent-sandbox-kit charts/agent-sandbox-kit/ \
  -f "${VALUES_FILE}" \
  --namespace "${NAMESPACE}" \
  --set global.imageRegistry="${REGISTRY}" \
  --wait --timeout 5m

echo ""

# Step 7: Verify deployment.
echo "→ Verifying deployment..."
kubectl get pods -n "${NAMESPACE}" -l app.kubernetes.io/part-of=agent-sandbox-kit
echo ""

# Step 8: Test the API.
echo "→ Testing orchestrator API..."
ORCH_POD=$(kubectl get pods -n "${NAMESPACE}" -l app.kubernetes.io/component=orchestrator \
  -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || echo "")

if [[ -n "${ORCH_POD}" ]]; then
  echo "  Port-forwarding orchestrator..."
  kubectl port-forward -n "${NAMESPACE}" "pod/${ORCH_POD}" 8080:8080 &
  PF_PID=$!
  sleep 2

  echo "  Health check:"
  curl -s http://localhost:8080/health | python3 -m json.tool 2>/dev/null || echo "  (health check failed)"
  echo ""

  echo "  Creating test sandbox:"
  curl -s -X POST http://localhost:8080/sandbox \
    -H "Content-Type: application/json" \
    -d '{"user_id":"quickstart-user","conversation_id":"quickstart-conv"}' | python3 -m json.tool 2>/dev/null || echo "  (sandbox creation failed — controller may not be installed)"
  echo ""

  kill ${PF_PID} 2>/dev/null || true
fi

echo "============================================="
echo "  Quickstart complete!"
echo ""
echo "  Next steps:"
echo "  1. Update values-${CLOUD}.yaml with your NFS server and storage bucket"
echo "  2. Set a real TOKEN_SIGNING_KEY (generate with: openssl rand -hex 32)"
echo "  3. Run security validation: ./tests/security/validate_isolation.sh"
echo "  4. Read the migration guide: docs/migration-guide.md"
echo "============================================="
