#!/usr/bin/env bash
#
# Tail a medik8s operator's controller-manager logs, filtered to
# webhook/admission lines by default -- plus the kube-apiserver audit log,
# which is the only place the actual admission *decision* is recorded.
#
# An admission webhook *rejection* is never recorded as a CR (the denied
# Create never reaches etcd) or as a cluster Event -- it's a synchronous
# response from the apiserver back to the caller. So `oc get`-based tools like
# snr-watch.sh have nothing to show for it.
#
# The operator's own controller-manager log is not enough either: a
# controller-runtime webhook only logs that validation *ran* (e.g.
# `selfnoderemediation-resource validate create {"name": ...}`), never the
# allow/deny decision or the rejection message -- that text exists only in the
# AdmissionReview response. The kube-apiserver audit log is where that
# response is actually recorded, e.g.:
#
#   2026-12-16T19:29:36Z create snr-namespace-boundary-k8gk9/incorrect-node-name
#     -> 403 Forbidden: admission webhook "vselfnoderemediation.kb.io" denied
#     the request: SelfNodeRemediation "incorrect-node-name" is only allowed
#     to be created in trusted namespaces: ...
#
#   tools/watch/medik8s-webhook-logs.sh snr              # filtered, follow
#   tools/watch/medik8s-webhook-logs.sh snr --raw        # unfiltered, follow
#   tools/watch/medik8s-webhook-logs.sh all              # every known operator, prefixed
#   tools/watch/medik8s-webhook-logs.sh all --no-audit   # pod logs only, skip the audit log
#
# Set MEDIK8S_WATCH_NS to override the namespace (default
# openshift-workload-availability).
#
# Tails every pod behind the Deployment, not just one: a multi-replica
# controller-manager has its webhook Service load-balance across all of them,
# so `oc logs deploy/x` -- which only follows a single pod -- can silently miss
# the replica that actually handled the admission request. The audit log has
# the same problem one level up: the request can land on any control-plane
# node behind the API load balancer, so every master is tailed too.
#
# The audit log is tens to hundreds of MB and has no `--follow`/`--tail`
# support via `oc adm node-logs --path=` (those flags are journal-log only),
# so this polls it with HTTP Range requests instead of re-fetching the whole
# file: a 1-byte probe reads the current size from the `Content-Range`
# response header, then each poll fetches only the bytes appended since the
# last one. Requires `curl`, `jq` and `openssl` (for base64, portable across
# GNU and BSD/macOS, unlike `base64 -d`/`-D` which differ) in addition to `oc`;
# skips the audit log with a clear message if any are missing, and still tails
# pod logs.
#
# Portability: bash 3.2 (macOS system bash) and bash 5 alike. Bash arrays are
# used for curl's conditional auth flags, which is still bash-3.2-safe even
# though the rest of this repo's watch scripts stick to POSIX shell.

set -u

NS="${MEDIK8S_WATCH_NS:-openshift-workload-availability}"
since="1m"
raw=0
no_audit=0
audit_interval=5
operator=""

ALL_OPERATORS="snr far mdr nhc nmo sbr"

usage() {
	cat <<'EOF'
usage: medik8s-webhook-logs.sh OPERATOR [--raw] [--since DURATION] [--no-audit] [--audit-interval SECONDS]

  OPERATOR                 one of: snr far mdr nhc nmo sbr all
  --raw                    show unfiltered pod logs (default: grep for
                            webhook/admission lines; does not affect the audit
                            log, which is always formatted)
  --since DURATION         passed through to `oc logs --since` (default 1m)
  --no-audit               skip tailing the kube-apiserver audit log
  --audit-interval SECONDS poll interval for the audit log (default 5)
  -h, --help               this message

Set MEDIK8S_WATCH_NS to watch a namespace other than
openshift-workload-availability. An operator whose Deployment does not exist
in that namespace (not installed on this cluster) is reported, not silently
skipped. The audit log is scoped to any apiGroup containing "medik8s.io", so
it covers every operator regardless of which OPERATOR you pass -- requires
`system:node-admins`-level access (the same access `oc adm node-logs` needs).
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
	--raw) raw=1 ;;
	--no-audit) no_audit=1 ;;
	--since)
		if [ $# -lt 2 ]; then
			echo "medik8s-webhook-logs: --since needs a value" >&2
			exit 2
		fi
		since="$2"
		shift
		;;
	--audit-interval)
		if [ $# -lt 2 ]; then
			echo "medik8s-webhook-logs: --audit-interval needs a value" >&2
			exit 2
		fi
		audit_interval="$2"
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	snr | far | mdr | nhc | nmo | sbr | all)
		operator="$1"
		;;
	*)
		echo "medik8s-webhook-logs: unknown argument: $1" >&2
		usage >&2
		exit 2
		;;
	esac
	shift
done

if [ -z "$operator" ]; then
	echo "medik8s-webhook-logs: missing OPERATOR" >&2
	usage >&2
	exit 2
fi

if ! command -v oc >/dev/null 2>&1; then
	echo "medik8s-webhook-logs: 'oc' not found in PATH" >&2
	exit 2
fi

# deployment_for maps a short operator name to its controller-manager
# Deployment name. All medik8s operators currently share one namespace, so
# only the Deployment name varies.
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

# filter keeps only pod-log lines that look like webhook/admission activity.
# Case insensitive since each operator's logging library/field-casing
# differs. See the file header: this never catches a "denied"/"rejected" line
# because the operators don't log one -- it matches the invocation line
# instead. Use --raw to see everything, or the audit log below for the
# decision itself.
filter() {
	if [ "$raw" -eq 1 ]; then
		awk '{ print; fflush() }'
	else
		grep --line-buffered -iE 'webhook|admission|denied|rejected|trusted namespace|validate (create|update|delete)|-resource[[:space:]]'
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

# pids collects every background PID -- pod-log tailers and audit-log
# tailers alike -- so the EXIT trap can kill all of them, and `wait` can block
# on all of them. watch_one/audit_follow must be invoked directly (not `&` on
# a wrapper), and watch_one feeds its pod list through a here-doc rather than
# a pipe -- a pipe's while-loop runs in a subshell, and `pids="$pids $!"` set
# inside a subshell never reaches here.
pids=""

# watch_one follows every pod behind one Deployment, across all containers in
# each pod (the webhook handler is not always in the container `oc logs` would
# default to), prefixed with the short operator name so `all` output stays
# readable. Reports unmistakably -- never through `filter`, which would
# otherwise swallow an error line that happens to match no keyword -- when the
# Deployment or its pods are missing.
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
			filter |
			awk -v p="$prefix" '{ print "[" p "] " $0; fflush() }' &
		pids="$pids $!"
	done <<EOF
$pods
EOF
}

# --- audit log tailing -------------------------------------------------

# curl_k8s_opts holds whatever curl flags are needed to authenticate to the
# apiserver's node-proxy as the current `oc` user: CA trust plus either a
# bearer token or a client cert/key, however the active kubeconfig context
# authenticates. Populated once by setup_k8s_auth.
curl_k8s_opts=()
AUTH_TMPDIR=""

setup_k8s_auth() {
	API_SERVER="$(oc whoami --show-server 2>/dev/null)"
	if [ -z "$API_SERVER" ]; then
		return 1
	fi

	raw_cfg="$(oc config view --raw --minify -o json 2>/dev/null)"
	if [ -z "$raw_cfg" ]; then
		return 1
	fi

	ca_data="$(printf '%s' "$raw_cfg" | jq -r '.clusters[0].cluster["certificate-authority-data"] // empty')"
	ca_file="$(printf '%s' "$raw_cfg" | jq -r '.clusters[0].cluster["certificate-authority"] // empty')"
	insecure="$(printf '%s' "$raw_cfg" | jq -r '.clusters[0].cluster["insecure-skip-tls-verify"] // false')"
	token="$(printf '%s' "$raw_cfg" | jq -r '.users[0].user.token // empty')"
	cert_data="$(printf '%s' "$raw_cfg" | jq -r '.users[0].user["client-certificate-data"] // empty')"
	key_data="$(printf '%s' "$raw_cfg" | jq -r '.users[0].user["client-key-data"] // empty')"
	cert_file="$(printf '%s' "$raw_cfg" | jq -r '.users[0].user["client-certificate"] // empty')"
	key_file="$(printf '%s' "$raw_cfg" | jq -r '.users[0].user["client-key"] // empty')"

	AUTH_TMPDIR="$(mktemp -d "${TMPDIR:-/tmp}/medik8s-audit-auth.XXXXXX")"
	chmod 700 "$AUTH_TMPDIR"

	if [ -n "$ca_data" ]; then
		printf '%s' "$ca_data" | openssl base64 -d -A >"$AUTH_TMPDIR/ca.pem" 2>/dev/null
		curl_k8s_opts+=(--cacert "$AUTH_TMPDIR/ca.pem")
	elif [ -n "$ca_file" ]; then
		curl_k8s_opts+=(--cacert "$ca_file")
	elif [ "$insecure" = "true" ]; then
		curl_k8s_opts+=(-k)
	fi

	if [ -n "$token" ]; then
		curl_k8s_opts+=(-H "Authorization: Bearer $token")
	elif [ -n "$cert_data" ] && [ -n "$key_data" ]; then
		printf '%s' "$cert_data" | openssl base64 -d -A >"$AUTH_TMPDIR/client.pem" 2>/dev/null
		printf '%s' "$key_data" | openssl base64 -d -A >"$AUTH_TMPDIR/client.key" 2>/dev/null
		chmod 600 "$AUTH_TMPDIR/client.pem" "$AUTH_TMPDIR/client.key"
		curl_k8s_opts+=(--cert "$AUTH_TMPDIR/client.pem" --key "$AUTH_TMPDIR/client.key")
	elif [ -n "$cert_file" ] && [ -n "$key_file" ]; then
		curl_k8s_opts+=(--cert "$cert_file" --key "$key_file")
	else
		return 1
	fi
}

# control_plane_nodes discovers master nodes under either label a cluster
# might use, since node-role.kubernetes.io/master is being phased out in
# favor of .../control-plane upstream.
control_plane_nodes() {
	{
		oc get nodes -l node-role.kubernetes.io/master= -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null
		oc get nodes -l node-role.kubernetes.io/control-plane= -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null
	} | awk '!seen[$0]++ && $0 != ""'
}

# probe_size returns the audit log's current total size via a 1-byte Range
# request's `Content-Range: bytes 0-0/<total>` header -- cheap compared to a
# full GET of a file that is tens to hundreds of MB and growing. HEAD is not
# supported through this proxy (405), so this is the only cheap option.
# Prints "HTTP <code>" instead of a size on any non-2xx response (most likely
# a permissions problem -- this needs the same access as `oc adm node-logs`).
probe_size() {
	url="$1"
	hdrs="$(curl "${curl_k8s_opts[@]}" -s -o /dev/null -D - -H "Range: bytes=0-0" "$url" 2>/dev/null)"
	code="$(printf '%s' "$hdrs" | awk 'NR==1{print $2}')"
	if [ "$code" != "200" ] && [ "$code" != "206" ]; then
		echo "HTTP ${code:-<no response>}"
		return 1
	fi
	printf '%s' "$hdrs" | grep -i '^content-range:' | awk -F/ '{print $NF}' | tr -d '\r\n'
}

# audit_follow polls one control-plane node's kube-apiserver audit log from
# its current end, fetching only newly-appended bytes each round via Range
# requests, and prints a one-line summary for every event whose apiGroup
# contains "medik8s.io" -- this covers any medik8s operator generically,
# without hardcoding each operator's exact apiGroup (not verifiable from this
# script without that operator's CRDs installed). A Range fetch can land
# mid-line if the audit log is written between polls; the trailing partial
# line is held back and prepended to the next fetch rather than parsed early.
audit_follow() {
	node="$1"
	short="$2"
	url="$API_SERVER/api/v1/nodes/$node/proxy/logs/kube-apiserver/audit.log"

	offset="$(probe_size "$url")"
	case "$offset" in
	'')
		echo "[audit/$short] could not determine audit.log size"
		return
		;;
	HTTP\ *)
		echo "[audit/$short] $offset fetching audit.log (needs node-logs-level access)"
		return
		;;
	esac

	pending=""
	while :; do
		tmp="$(mktemp "${TMPDIR:-/tmp}/medik8s-audit.XXXXXX")"
		curl "${curl_k8s_opts[@]}" -s -H "Range: bytes=${offset}-" "$url" -o "$tmp" 2>/dev/null
		got="$(wc -c <"$tmp" | tr -d ' ')"
		if [ "$got" -gt 0 ]; then
			combined="$(mktemp "${TMPDIR:-/tmp}/medik8s-audit.XXXXXX")"
			printf '%s' "$pending" >"$combined"
			cat "$tmp" >>"$combined"

			if [ "$(tail -c1 "$combined")" = "" ]; then
				pending=""
				cat "$combined"
			else
				pending="$(tail -n1 "$combined")"
				sed '$d' "$combined"
			fi | jq -r --arg p "audit/$short" '
				select(
					.stage == "ResponseComplete"
					and ((.objectRef.apiGroup // "") | test("medik8s\\.io"; "i"))
					# Drop the informer noise: controllers list/watch every
					# medik8s resource constantly, which would bury the
					# admission decisions this tool exists to show. Keep every
					# create/update/delete/patch, and any failure of any verb.
					and (((.verb == "list" or .verb == "watch") and ((.responseStatus.code // 200) < 400)) | not)
				) |
				"[\($p)] \(.stageTimestamp) \(.verb) \(.objectRef.namespace // "-")/\(.objectRef.name // "-") -> \(.responseStatus.code // "-") \(.responseStatus.reason // "-"): \(.responseStatus.message // "-")"
			' 2>/dev/null

			rm -f "$combined"
			offset=$((offset + got))
		fi
		rm -f "$tmp"
		sleep "$audit_interval"
	done
}

if [ "$operator" = "all" ]; then
	for op in $ALL_OPERATORS; do
		watch_one "$(deployment_for "$op")" "$op"
	done
else
	watch_one "$(deployment_for "$operator")" "$operator"
fi

if [ "$no_audit" -eq 0 ]; then
	if ! command -v curl >/dev/null 2>&1 || ! command -v jq >/dev/null 2>&1 || ! command -v openssl >/dev/null 2>&1; then
		echo "[audit] skipped: requires curl, jq and openssl"
	elif ! setup_k8s_auth; then
		echo "[audit] skipped: could not determine API server or credentials from the active kubeconfig"
	else
		nodes="$(control_plane_nodes)"
		if [ -z "$nodes" ]; then
			echo "[audit] skipped: no control-plane nodes found (no node-role.kubernetes.io/master or .../control-plane label)"
		else
			while IFS= read -r node; do
				[ -n "$node" ] || continue
				short="$(printf '%s' "$node" | cut -d. -f1)"
				audit_follow "$node" "$short" &
				pids="$pids $!"
			done <<EOF
$nodes
EOF
		fi
	fi
fi

if [ -z "$pids" ]; then
	[ -n "$AUTH_TMPDIR" ] && rm -rf "$AUTH_TMPDIR"
	exit 1
fi

# shellcheck disable=SC2064 -- $pids and $AUTH_TMPDIR must expand now, not at trap time
trap "kill $pids 2>/dev/null; rm -rf '$AUTH_TMPDIR'" INT TERM EXIT
wait
