#!/usr/bin/env bash
#
# Follow the controller-manager logs of the workload-availability remediation
# operators -- FAR, SNR, SBR and MDR by default -- showing only the lines
# where a controller denies a remediation CR created outside its trusted
# namespaces, with every line prefixed by its operator:
#
#   [snr] ... Ignoring SelfNodeRemediation in untrusted namespace namespace=... name=...
#   [far] ... Ignoring FenceAgentsRemediation in untrusted namespace namespace=... name=...
#   [sbr-agent] ... Ignoring StorageBasedRemediation in untrusted namespace namespace=... name=...
#   [mdr] ... Ignoring MachineDeletionRemediation in untrusted namespace namespace=... name=...
#
#   tools/watch/medik8s-controller-logs.sh                     # far snr sbr mdr, denials only
#   tools/watch/medik8s-controller-logs.sh snr sbr             # a subset
#   tools/watch/medik8s-controller-logs.sh --raw               # all log lines, no filter
#   tools/watch/medik8s-controller-logs.sh --grep 'incorrect-node-name'
#   tools/watch/medik8s-controller-logs.sh all                 # every medik8s operator incl. nhc/nmo
#
# This is the live signal for the trusted-namespace boundary specs
# (tests/role_admission, RHWA-2453): every controller's gate logs its
# "Ignoring <Kind> in untrusted namespace" denial before the real reconciler
# runs, so seeing one during a boundary run is the controller positively
# acknowledging that it ignored the foreign-namespace CR. Silence from an
# operator whose CR was just created is the regression signal -- and so is
# seeing reconcile noise naming the foreign CR instead (finalizers,
# NodeNotFound conditions), which --raw exposes.
#
# Unlike the state-snapshot scripts (snr-watch.sh, sbr-watch.sh) this is a
# plain log tail, not a periodic snapshot: it already follows (-f), does not
# pair with `watch -d`, and has no --loop mode.
#
# Tails every pod behind each Deployment, not just one: SNR and FAR run two
# replicas, only the leader reconciles, and leadership can move mid-run --
# `oc logs deploy/x` follows a single pod and can silently miss the replica
# that logged the line you are looking for.
#
# SBR is special: its StorageBasedRemediation reconciler -- the component with
# the gate -- does NOT run in the controller-manager Deployment. It runs in
# the sbr-agent DaemonSet (cmd/sbr-agent), which the SBR config controller
# creates only when a StorageBasedRemediationConfig CR exists. So for `sbr`
# the agent pods are tailed too, prefixed [sbr-agent]; if no agent DaemonSet
# exists the tool says so, because then no SBR component watches
# StorageBasedRemediation CRs at all and no denial can ever be logged.
#
# Pods are resolved once at startup. A controller pod that restarts mid-run
# stops being followed (its old pod is gone); re-run the script if that
# happens. Each tail starts at --since before now (default 1m) so recent
# history is replayed before the live lines arrive.
#
# Set MEDIK8S_WATCH_NS to override the namespace (default
# openshift-workload-availability). An operator whose Deployment does not
# exist in that namespace (not installed on this cluster) is reported, not
# silently skipped.
#
# Portability: POSIX shell constructs, bash 3.2 (macOS system bash) and bash 5
# alike. Needs `oc` and `awk` only; `grep --line-buffered` for the filters is
# available on both Fedora (GNU grep) and macOS (BSD grep).

set -u

NS="${MEDIK8S_WATCH_NS:-openshift-workload-availability}"
since="1m"
raw=0
pattern=""
operators=""

# DENIAL_PATTERN matches only the trusted-namespace gate's denial line as
# every controller logs it: "Ignoring <Kind> in untrusted namespace" with the
# kind a single CamelCase word. It deliberately does not match anything else
# (reconcile lines, events, the word "untrusted" in other contexts), so what
# this tool prints by default is exactly the set of denials.
DENIAL_PATTERN='Ignoring [A-Za-z]+ in untrusted namespace'

# The four remediation operators the trusted-namespace boundary specs cycle
# through are the default; `all` widens to every medik8s operator.
DEFAULT_OPERATORS="far snr sbr mdr"
ALL_OPERATORS="far mdr nhc nmo sbr snr"

usage() {
	cat <<'EOF'
usage: medik8s-controller-logs.sh [OPERATOR ...] [--raw] [--grep REGEX]
                                   [--since DURATION]

  OPERATOR ...              zero or more of: far snr sbr mdr nhc nmo all
                            (default: far snr sbr mdr, the four remediation
                            operators the boundary specs exercise)
  --raw                     show unfiltered log lines (default: only the
                            "Ignoring <Kind> in untrusted namespace" denials)
  --grep REGEX              show only lines matching REGEX (case-insensitive)
  --since DURATION          passed through to `oc logs --since` (default 1m)
  -h, --help                this message

Set MEDIK8S_WATCH_NS to watch a namespace other than
openshift-workload-availability. An operator whose Deployment does not exist
in that namespace (not installed on this cluster) is reported, not silently
skipped. This is a follow tail: it runs until Ctrl-C.
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
	--raw)
		raw=1
		;;
	--grep)
		if [ $# -lt 2 ]; then
			echo "medik8s-controller-logs: $1 needs a value" >&2
			exit 2
		fi
		pattern="$2"
		shift
		;;
	--since)
		if [ $# -lt 2 ]; then
			echo "medik8s-controller-logs: $1 needs a value" >&2
			exit 2
		fi
		since="$2"
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	far | snr | sbr | mdr | nhc | nmo)
		operators="$operators $1"
		;;
	all)
		operators="$operators $ALL_OPERATORS"
		;;
	*)
		echo "medik8s-controller-logs: unknown argument: $1" >&2
		usage >&2
		exit 2
		;;
	esac
	shift
done

# Expand the default once, after parsing, so a later `all` can widen an
# explicit list too. Duplicates are harmless (see dedup in the main loop).
[ -z "$operators" ] && operators="$DEFAULT_OPERATORS"

if ! command -v oc >/dev/null 2>&1; then
	echo "medik8s-controller-logs: 'oc' not found in PATH" >&2
	exit 2
fi

if [ "$raw" -eq 1 ] && [ -n "$pattern" ]; then
	echo "medik8s-controller-logs: --raw and --grep are mutually exclusive" >&2
	exit 2
fi

# deployment_for maps a short operator name to its controller-manager
# Deployment name. All medik8s operators currently share one namespace, so
# only the Deployment name varies. Keep in sync with
# tests/role_admission/internal/roleadmissionparams and the operator params
# packages.
deployment_for() {
	case "$1" in
	snr) echo "self-node-remediation-controller-manager" ;;
	far) echo "fence-agents-remediation-controller-manager" ;;
	mdr) echo "machine-deletion-remediation-controller-manager" ;;
	nhc) echo "node-healthcheck-controller-manager" ;;
	nmo) echo "node-maintenance-operator-controller-manager" ;;
	sbr) echo "sbr-operator-controller-manager" ;;
	*) return 1 ;;
	esac
}

# filter keeps only the lines asked for. Error lines from `oc` itself (pod
# not found, api unreachable) must bypass any filter -- a filter that
# swallowed its own tail's error would report a dead tail as silence.
# Everything flushes per line so filtered output stays live under piping.
filter_for() {
	if [ "$raw" -eq 1 ]; then
		awk '{ print; fflush() }'
	elif [ -n "$pattern" ]; then
		grep --line-buffered -iE "$pattern"
	else
		# Default: only the trusted-namespace gate's denial line, exactly as
		# every controller logs it -- see DENIAL_PATTERN above.
		grep --line-buffered -E "$DENIAL_PATTERN"
	fi
}

# pods_for lists the current pod names owned by a Deployment, matched by name
# prefix ("<deployment>-<replicaset-hash>-<suffix>") rather than by re-deriving
# its label selector -- selector values are a Go map rendering under
# jsonpath, not JSON, and not worth parsing here.
pods_for() {
	deploy="$1"
	oc get pods -n "$NS" --no-headers -o custom-columns=NAME:.metadata.name 2>/dev/null |
		awk -v d="$deploy" 'index($0, d "-") == 1'
}

# pids collects every background tail PID so the EXIT trap can kill all of
# them, and `wait` can block on all of them. watch_one must be invoked
# directly (not `&` on a wrapper), and feeds its pod list through a here-doc
# rather than a pipe -- a pipe's while-loop runs in a subshell, and
# `pids="$pids $!"` set inside a subshell never reaches here.
pids=""

# watch_one follows every pod behind one Deployment, across all containers in
# each pod (the controller is not always in the container `oc logs` would
# default to), prefixed with the short operator name. Reports unmistakably
# when the Deployment or its pods are missing.
watch_one() {
	deploy="$1"
	prefix="$2"

	if ! oc get deployment "$deploy" -n "$NS" >/dev/null 2>&1; then
		echo "[$prefix] not installed: deployment/$deploy not found in $NS"
		return
	fi

	pods="$(pods_for "$deploy")"
	if [ -z "$pods" ]; then
		echo "[$prefix] deployment/$deploy has no running pods"
		return
	fi

	while IFS= read -r pod; do
		[ -n "$pod" ] || continue
		oc logs -n "$NS" "pod/$pod" -f --since="$since" --all-containers=true --prefix 2>&1 |
			filter_for |
			awk -v p="$prefix" '{ print "[" p "] " $0; fflush() }' &
		pids="$pids $!"
	done <<EOF
$pods
EOF
}

# watch_sbr_agent follows the sbr-agent DaemonSet pods -- the only SBR
# component that runs the StorageBasedRemediation reconciler and its gate.
# Every agent pod watches StorageBasedRemediation CRs cluster-wide, so every
# agent logs the denial.
watch_sbr_agent() {
	pods="$(oc get pods -n "$NS" -l 'app=sbr-agent' \
		--no-headers -o custom-columns=NAME:.metadata.name 2>/dev/null)"
	if [ -z "$pods" ]; then
		echo "[sbr-agent] no sbr-agent DaemonSet pods found: no StorageBasedRemediationConfig exists, so no SBR remediation controller is running"
		return
	fi

	while IFS= read -r pod; do
		[ -n "$pod" ] || continue
		oc logs -n "$NS" "pod/$pod" -f --since="$since" --all-containers=true --prefix 2>&1 |
			filter_for |
			awk -v p="sbr-agent" '{ print "[" p "] " $0; fflush() }' &
		pids="$pids $!"
	done <<EOF
$pods
EOF
}

# Cycle the operators one at a time, deduplicated, in a stable order, so the
# startup lines and the tail order match the documented default.
seen=""
for op in far mdr nhc nmo sbr snr; do
	case " $operators " in
	*" $op "*) ;;
	*) continue ;;
	esac
	case " $seen " in
	*" $op "*) continue ;;
	esac
	seen="$seen $op"
	watch_one "$(deployment_for "$op")" "$op"
	[ "$op" = "sbr" ] && watch_sbr_agent
done

if [ -z "$pids" ]; then
	echo "medik8s-controller-logs: nothing to follow (no running controller pods found)" >&2
	exit 1
fi

# shellcheck disable=SC2064 -- $pids must expand now, not at trap time
trap "kill $pids 2>/dev/null" INT TERM EXIT
wait
