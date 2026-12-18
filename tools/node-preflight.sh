#!/usr/bin/env bash
# Preflight check: verify every node is healthy and free of leftover remediation
# state before running a (destructive) remediation spec. The checker counterpart
# to clear-remediation-state.sh — same taints, labels, annotations and CR kinds,
# but read-only, and it also verifies operator health and records boot IDs.
#
#   tools/node-preflight.sh                # check; exit 0 clean, 1 problems
#   MEDIK8S_NS=other-ns tools/node-preflight.sh
#
# FAIL = leftover remediation state, an unhealthy node or an unhealthy operator:
# things that make a run's results untrustworthy or dangerous. WARN = context
# worth knowing (recent reboots, degraded clusteroperators, stale test
# namespaces, a compact cluster where "workers" are control-plane nodes); WARNs
# alone still exit 0. Boot IDs are printed for the record — capture them before
# any destructive run, they are what distinguishes a real reboot from a node
# that merely went briefly unreachable.
#
# FAIL findings that are medik8s leftovers can be fixed with:
#   scripts/clear-remediation-state.sh --apply
set -u

NS="${MEDIK8S_NS:-openshift-workload-availability}"

# Taints that mean remediation is happening or never finished. The SNR agent
# owns is-reboot-capable / watchdog-timeout ANNOTATIONS and re-adds them within
# a minute, so those are normal and are not checked; these taints are not.
REMEDIATION_TAINTS=(
    "node.kubernetes.io/out-of-service"
    "remediation.medik8s.io/self-node-remediation"
    "medik8s.io/drain"
    "medik8s.io/remediation"
    "node.kubernetes.io/not-ready"
    "node.kubernetes.io/unreachable"
)

# Labels that scope or block remediation; any of these on a node changes what a
# spec under test would actually do.
REMEDIATION_LABELS=(
    "remediation.medik8s.io/exclude-from-remediation"
    "node.kubernetes.io/out-of-service"
    "e2e.medik8s.io/far-nhc-target"
    "test.medik8s.io/fbc-upgrade-run"
    "test.medik8s.io/nhc-upgrade-run"
    "test.medik8s.io/sbr-upgrade-run"
)

# Annotation prefixes that indicate a leftover remediation action or test
# marker. self-node-remediation.medik8s.io/ and is-reboot-capable.* are
# deliberately absent: the SNR agent owns them on a healthy cluster.
DIRTY_ANNOTATION_PREFIXES=(
    "remediation.medik8s.io/"
    "fence-agents-remediation.medik8s.io/"
    "machine-deletion-remediation.medik8s.io/"
    "storage-based-remediation.medik8s.io/"
    "nodemaintenance.medik8s.io/"
    "system-tests.medik8s.io/"
    "test.medik8s.io/"
)

# Only kinds whose CRD may be installed are checked; missing CRDs are skipped.
REMEDIATION_KINDS=(
    "selfnoderemediations.self-node-remediation.medik8s.io"
    "fenceagentsremediations.fence-agents-remediation.medik8s.io"
    "machinedeletionremediations.machine-deletion-remediation.medik8s.io"
    "storagebasedremediations.storage-based-remediation.medik8s.io"
    "nodemaintenances.nodemaintenance.medik8s.io"
)

# Deployments whose unhealthiness makes remediation results untrustworthy.
# Absent = not installed = skipped, not failed.
OPERATOR_DEPLOYMENTS=(
    "self-node-remediation-controller-manager"
    "node-healthcheck-controller-manager"
    "fence-agents-remediation-controller-manager"
    "machine-deletion-remediation-controller-manager"
    "node-maintenance-operator-controller-manager"
    "sbr-operator-controller-manager"
)

# A degraded operator here usually means the control plane itself is
# struggling — today's SNR/FAR/etc. results would be noise (WARN, not FAIL).
CORE_CLUSTEROPERATORS=(
    "etcd" "kube-apiserver" "kube-controller-manager"
    "kube-scheduler" "machine-api" "machine-config"
)

FAILS=0
WARNS=0
fail() { echo "FAIL: $*"; FAILS=$((FAILS + 1)); }
warn() { echo "WARN: $*"; WARNS=$((WARNS + 1)); }
pass() { echo "ok:   $*"; }

command -v oc >/dev/null 2>&1 || { echo "oc not found in PATH" >&2; exit 2; }
oc whoami >/dev/null 2>&1 || { echo "not logged in to a cluster" >&2; exit 2; }

echo "cluster: $(oc whoami --show-server)"
echo "namespace: $NS"
echo

# --- 1. Nodes ---------------------------------------------------------------
echo "== nodes =="
NODES_JSON="$(oc get nodes -o json 2>/dev/null)"
if [ -z "$NODES_JSON" ]; then
    echo "FAIL: could not list nodes (API unreachable?)"
    exit 1
fi

NOW_EPOCH="$(date -u +%s)"
# Process substitution, not a pipe: the loop body increments FAILS/WARNS, which
# a piped while-loop would do in a subshell, silently discarding them.
while IFS= read -r node; do
    [ -n "$node" ] || continue
    node_json="$(jq -c --arg n "$node" '.items[] | select(.metadata.name == $n)' <<<"$NODES_JSON")"

    ready="$(jq -r '.status.conditions[] | select(.type == "Ready") | .status' <<<"$node_json")"
    ready_since="$(jq -r '.status.conditions[] | select(.type == "Ready") | .lastTransitionTime' <<<"$node_json")"
    boot_id="$(jq -r '.status.nodeInfo.bootID' <<<"$node_json")"

    if [ "$ready" != "True" ]; then
        fail "$node Ready=$ready (ready since ${ready_since:-unknown})"
    fi
    if [ "$(jq -r '.spec.unschedulable // false' <<<"$node_json")" = "true" ]; then
        fail "$node is cordoned (unschedulable)"
    fi

    for taint in "${REMEDIATION_TAINTS[@]}"; do
        if jq -e --arg k "$taint" '(.spec.taints // []) | any(.key == $k)' <<<"$node_json" >/dev/null; then
            fail "$node has taint $taint"
        fi
    done
    for label in "${REMEDIATION_LABELS[@]}"; do
        if jq -e --arg k "$label" '(.metadata.labels // {}) | has($k)' <<<"$node_json" >/dev/null; then
            fail "$node has label $label"
        fi
    done

    dirty_annotations="$(
        jq -r --argjson prefixes "$(printf '%s\n' "${DIRTY_ANNOTATION_PREFIXES[@]}" | jq -R . | jq -s .)" '
            (.metadata.annotations // {}) | keys[]
            | select(. as $k | $prefixes | any(. as $p | $k | startswith($p)))' <<<"$node_json"
    )"
    [ -n "$dirty_annotations" ] && fail "$node has leftover annotation(s): $(echo "$dirty_annotations" | tr '\n' ' ')"

    # A node that came Ready minutes ago has operators still recovering on it;
    # running a destructive spec against it conflates two outages.
    if [ -n "$ready_since" ]; then
        since_epoch="$(date -u -d "${ready_since}" +%s 2>/dev/null || date -u -jf "%Y-%m-%dT%H:%M:%SZ" "${ready_since%.*}Z" +%s 2>/dev/null || echo 0)"
        age=$(( NOW_EPOCH - since_epoch ))
        if [ "$age" -lt 600 ]; then
            warn "$node went Ready only $((age/60))m ago — operators may still be recovering"
        fi
    fi

    echo "info: $node Ready=$ready bootID=$boot_id readySince=$ready_since"
done < <(jq -r '.items[] | .metadata.name' <<<"$NODES_JSON")

# Compact clusters: every "worker" is also a control-plane node, so a
# destructive spec that selects a worker can remediate a master.
control_plane_workers="$(
    jq -r '[.items[]
        | select((.metadata.labels | has("node-role.kubernetes.io/control-plane"))
            or (.metadata.labels | has("node-role.kubernetes.io/master")))
        | select(.metadata.labels | has("node-role.kubernetes.io/worker"))
        | .metadata.name] | length' <<<"$NODES_JSON"
)"
total_workers="$(jq -r '[.items[] | select(.metadata.labels | has("node-role.kubernetes.io/worker"))] | length' <<<"$NODES_JSON")"
if [ "$total_workers" -gt 0 ] && [ "$control_plane_workers" = "$total_workers" ]; then
    warn "compact cluster: all $total_workers worker(s) are also control-plane nodes — destructive specs that select 'a worker' can take down a master"
fi

# --- 2. Remediation CRs -----------------------------------------------------
echo
echo "== remediation CRs =="
CRS_FOUND=0
for kind in "${REMEDIATION_KINDS[@]}"; do
    oc get crd "$kind" >/dev/null 2>&1 || continue
    cr_json="$(oc get "$kind" -A -o json 2>/dev/null)" || continue
    cr_list="$(jq -r '.items[] | "\(.metadata.namespace // "-")\t\(.metadata.name)\t\(.metadata.finalizers // [] | length)"' <<<"$cr_json" 2>/dev/null)"
    while IFS="$(printf '\t')" read -r cr_ns cr_name cr_finalizers; do
        [ -n "$cr_name" ] || continue
        CRS_FOUND=$((CRS_FOUND + 1))
        fail "$kind ${cr_ns}/${cr_name} exists"
        if [ "$cr_finalizers" != "0" ]; then
            warn "$kind ${cr_ns}/${cr_name} is held by $cr_finalizers finalizer(s) — plain delete may hang; see clear-remediation-state.sh --force-finalizers"
        fi
    done <<<"$cr_list"
done
[ "$CRS_FOUND" -eq 0 ] && pass "no leftover remediation CRs"

# NHC objects are legitimate standing configuration, not leftovers — list only.
if oc get crd nodehealthchecks.medik8s.io >/dev/null 2>&1; then
    nhc="$(oc get nodehealthcheck -A --no-headers 2>/dev/null | awk '{print $1"/"$2}' | tr '\n' ' ')"
    [ -n "$nhc" ] && echo "info: nodehealthchecks (standing config): $nhc"
fi

# --- 3. Medik8s operators ---------------------------------------------------
echo
echo "== medik8s operators ($NS) =="
for deploy in "${OPERATOR_DEPLOYMENTS[@]}"; do
    if ! oc get deployment "$deploy" -n "$NS" >/dev/null 2>&1; then
        echo "skip: deployment/$deploy not installed"
        continue
    fi
    d_json="$(oc get deployment "$deploy" -n "$NS" -o json 2>/dev/null)" || { warn "could not read deployment/$deploy"; continue; }
    ready_replicas="$(jq -r '.status.readyReplicas // 0' <<<"$d_json")"
    replicas="$(jq -r '.spec.replicas // 1' <<<"$d_json")"
    if [ "$ready_replicas" -lt "$replicas" ]; then
        fail "deployment/$deploy has $ready_replicas/$replicas ready pods"
    else
        pass "deployment/$deploy $ready_replicas/$replicas ready"
    fi
done

# The SNR agent must be running on every node, or self-remediation and the
# peer-health gRPC mesh silently degrade.
if oc get daemonset self-node-remediation-ds -n "$NS" >/dev/null 2>&1; then
    desired="$(oc get daemonset self-node-remediation-ds -n "$NS" -o jsonpath='{.status.desiredNumberScheduled}' 2>/dev/null)"
    ready="$(oc get daemonset self-node-remediation-ds -n "$NS" -o jsonpath='{.status.numberReady}' 2>/dev/null)"
    if [ -n "$desired" ] && [ -n "$ready" ] && [ "$ready" != "$desired" ]; then
        fail "self-node-remediation-ds has $ready/$desired ready pods"
    else
        pass "self-node-remediation-ds $ready/$desired ready"
    fi
fi

# --- 4. Control-plane context ----------------------------------------------
echo
echo "== control plane =="
for co in "${CORE_CLUSTEROPERATORS[@]}"; do
    co_json="$(oc get clusteroperator "$co" -o json 2>/dev/null)" || continue
    degraded="$(jq -r '.status.conditions[]? | select(.type == "Degraded") | .status // "Unknown"' <<<"$co_json")"
    if [ "$degraded" = "True" ]; then
        msg="$(jq -r '.status.conditions[]? | select(.type == "Degraded") | .message // ""' <<<"$co_json" | head -c 140)"
        warn "clusteroperator/$co is Degraded: $msg"
    fi
done

stale_ns="$(oc get ns -o json 2>/dev/null | jq -r '.items[] | select(.metadata.name | test("^(snr-namespace-boundary|sbr-|nhc-|far-|mdr-|nmo-)")) | .metadata.name')"
if [ -n "$stale_ns" ]; then
    warn "stale test namespace(s): $(echo "$stale_ns" | tr '\n' ' ')"
fi

# --- 5. Verdict -------------------------------------------------------------
echo
if [ "$FAILS" -gt 0 ]; then
    echo "PREFLIGHT FAIL: $FAILS problem(s), $WARNS warning(s)."
    echo "Medik8s leftovers can be cleared with: scripts/clear-remediation-state.sh --apply (repo root relative)"

    exit 1
fi
echo "PREFLIGHT PASS: nodes clean, $WARNS warning(s)."
echo "Record the boot IDs above before starting a destructive run."

exit 0
