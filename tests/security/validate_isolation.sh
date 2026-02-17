#!/usr/bin/env bash
# Security validation script for agent sandbox isolation.
# Run this after deploying to verify that sandbox pods meet security requirements.
#
# Usage:
#   ./tests/security/validate_isolation.sh [namespace]
#
# The script checks:
#   1. Runtime class (gVisor or Kata) is active
#   2. All capabilities are dropped
#   3. Root filesystem is read-only
#   4. No service account token is mounted
#   5. Egress is blocked except to the auth gateway
#   6. NFS mount is scoped to user directory only

set -euo pipefail

NAMESPACE="${1:-sandbox-system}"
PASS=0
FAIL=0
WARN=0

green()  { printf '\033[32m✓ %s\033[0m\n' "$1"; }
red()    { printf '\033[31m✗ %s\033[0m\n' "$1"; }
yellow() { printf '\033[33m⚠ %s\033[0m\n' "$1"; }

pass() { green "$1"; PASS=$((PASS + 1)); }
fail() { red "$1";   FAIL=$((FAIL + 1)); }
warn() { yellow "$1"; WARN=$((WARN + 1)); }

echo "=== Agent Sandbox Security Validation ==="
echo "Namespace: ${NAMESPACE}"
echo ""

# Find a sandbox pod to test against.
SANDBOX_POD=$(kubectl get pods -n "${NAMESPACE}" -l app.kubernetes.io/component=sandbox \
  --field-selector=status.phase=Running -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)

if [[ -z "${SANDBOX_POD}" ]]; then
  echo "No running sandbox pods found in namespace ${NAMESPACE}."
  echo "Create a sandbox first, then re-run this script."
  exit 1
fi

echo "Testing pod: ${SANDBOX_POD}"
echo ""

# --- Check 1: Runtime class ---
echo "--- Runtime Isolation ---"
RUNTIME_CLASS=$(kubectl get pod -n "${NAMESPACE}" "${SANDBOX_POD}" \
  -o jsonpath='{.spec.runtimeClassName}' 2>/dev/null || echo "")

if [[ "${RUNTIME_CLASS}" == "gvisor" ]] || [[ "${RUNTIME_CLASS}" == "kata-qemu" ]]; then
  pass "Runtime class is '${RUNTIME_CLASS}'"
elif [[ -n "${RUNTIME_CLASS}" ]]; then
  warn "Runtime class is '${RUNTIME_CLASS}' (expected gvisor or kata-qemu)"
else
  fail "No runtime class set (sandbox is using default runc — no kernel isolation)"
fi

# Verify gVisor is actually active (not just configured).
if [[ "${RUNTIME_CLASS}" == "gvisor" ]]; then
  DMESG_OUTPUT=$(kubectl exec -n "${NAMESPACE}" "${SANDBOX_POD}" -- dmesg 2>/dev/null | head -5 || echo "")
  if echo "${DMESG_OUTPUT}" | grep -qi "gvisor\|runsc"; then
    pass "gVisor kernel is active (confirmed via dmesg)"
  else
    warn "gVisor runtime class set but could not confirm via dmesg"
  fi
fi

# --- Check 2: Capabilities ---
echo ""
echo "--- Capabilities ---"
CAPS=$(kubectl get pod -n "${NAMESPACE}" "${SANDBOX_POD}" \
  -o jsonpath='{.spec.containers[0].securityContext.capabilities.drop}' 2>/dev/null || echo "")

if echo "${CAPS}" | grep -q "ALL"; then
  pass "All capabilities dropped"
else
  fail "Capabilities not fully dropped: ${CAPS}"
fi

ADD_CAPS=$(kubectl get pod -n "${NAMESPACE}" "${SANDBOX_POD}" \
  -o jsonpath='{.spec.containers[0].securityContext.capabilities.add}' 2>/dev/null || echo "")

if [[ -z "${ADD_CAPS}" ]] || [[ "${ADD_CAPS}" == "[]" ]]; then
  pass "No capabilities added"
else
  fail "Capabilities added: ${ADD_CAPS}"
fi

# --- Check 3: Root filesystem ---
echo ""
echo "--- Filesystem ---"
READ_ONLY=$(kubectl get pod -n "${NAMESPACE}" "${SANDBOX_POD}" \
  -o jsonpath='{.spec.containers[0].securityContext.readOnlyRootFilesystem}' 2>/dev/null || echo "false")

if [[ "${READ_ONLY}" == "true" ]]; then
  pass "Root filesystem is read-only"
else
  fail "Root filesystem is NOT read-only"
fi

# --- Check 4: Non-root user ---
echo ""
echo "--- User ---"
RUN_AS_NON_ROOT=$(kubectl get pod -n "${NAMESPACE}" "${SANDBOX_POD}" \
  -o jsonpath='{.spec.containers[0].securityContext.runAsNonRoot}' 2>/dev/null || echo "false")

if [[ "${RUN_AS_NON_ROOT}" == "true" ]]; then
  pass "Container runs as non-root"
else
  fail "Container may run as root"
fi

RUN_AS_USER=$(kubectl get pod -n "${NAMESPACE}" "${SANDBOX_POD}" \
  -o jsonpath='{.spec.containers[0].securityContext.runAsUser}' 2>/dev/null || echo "")

if [[ -n "${RUN_AS_USER}" ]] && [[ "${RUN_AS_USER}" != "0" ]]; then
  pass "Container runs as UID ${RUN_AS_USER}"
else
  fail "Container UID is root (0) or not set"
fi

# --- Check 5: Service account token ---
echo ""
echo "--- Service Account ---"
AUTOMOUNT=$(kubectl get pod -n "${NAMESPACE}" "${SANDBOX_POD}" \
  -o jsonpath='{.spec.automountServiceAccountToken}' 2>/dev/null || echo "")

SA_TOKEN_MOUNTED=$(kubectl exec -n "${NAMESPACE}" "${SANDBOX_POD}" -- \
  ls /var/run/secrets/kubernetes.io/serviceaccount/token 2>/dev/null && echo "yes" || echo "no")

if [[ "${SA_TOKEN_MOUNTED}" == "no" ]]; then
  pass "No service account token mounted"
else
  fail "Service account token is mounted (sandbox can access K8s API)"
fi

# --- Check 6: Network egress ---
echo ""
echo "--- Network Egress ---"

# Test: attempt to reach external IP (should be blocked).
EXTERNAL_RESULT=$(kubectl exec -n "${NAMESPACE}" "${SANDBOX_POD}" -- \
  timeout 5 wget -q -O /dev/null http://1.1.1.1 2>&1 || echo "blocked")

if echo "${EXTERNAL_RESULT}" | grep -qi "blocked\|timed out\|connection refused\|network unreachable"; then
  pass "External egress is blocked"
else
  fail "External egress is NOT blocked (sandbox can reach the internet)"
fi

# Test: attempt to resolve external DNS (should be blocked or fail).
DNS_RESULT=$(kubectl exec -n "${NAMESPACE}" "${SANDBOX_POD}" -- \
  timeout 5 nslookup google.com 2>&1 || echo "blocked")

if echo "${DNS_RESULT}" | grep -qi "blocked\|timed out\|SERVFAIL\|can't resolve"; then
  pass "External DNS resolution is blocked"
else
  warn "External DNS may be resolvable (check NetworkPolicy)"
fi

# --- Check 7: NFS mount scoping ---
echo ""
echo "--- Volume Mounts ---"
NFS_PATH=$(kubectl get pod -n "${NAMESPACE}" "${SANDBOX_POD}" \
  -o jsonpath='{.spec.volumes[?(@.name=="user-data")].nfs.path}' 2>/dev/null || echo "")

if [[ -n "${NFS_PATH}" ]]; then
  if echo "${NFS_PATH}" | grep -qE '/users/[^/]+$'; then
    pass "NFS mount is scoped to user directory: ${NFS_PATH}"
  else
    fail "NFS mount path looks too broad: ${NFS_PATH} (expected /users/<user_id>)"
  fi
else
  warn "No NFS volume found (may be using a different storage strategy)"
fi

# --- Summary ---
echo ""
echo "=== Summary ==="
echo "Passed: ${PASS}"
echo "Failed: ${FAIL}"
echo "Warnings: ${WARN}"
echo ""

if [[ ${FAIL} -gt 0 ]]; then
  red "SECURITY VALIDATION FAILED — ${FAIL} check(s) failed."
  exit 1
else
  green "All security checks passed."
  exit 0
fi
