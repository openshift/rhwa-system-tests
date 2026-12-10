#!/usr/bin/env bash
#
# Snapshot of the SNR namespace-restriction ValidatingAdmissionPolicy: whether
# the policy and its binding are found, the CEL expression and deny message
# they carry, and a safety panel of real SelfNodeRemediation CRs across the
# cluster -- which must stay empty, since rhwa-2348 only dry-run creates them.
#
#   watch -n 5 -d tools/watch/snr-vap-watch.sh   # Linux, or macOS with `brew install watch`
#   tools/watch/snr-vap-watch.sh --loop          # anywhere: self-refreshing, marks changes with *
#   tools/watch/snr-vap-watch.sh                 # one snapshot and exit
#
# `watch -d` highlights whatever changed since the last tick: the policy
# going from "not found" to "found" in BeforeAll, or a SelfNodeRemediation CR
# appearing where none should.
#
# Portability: POSIX shell constructs, bash 3.2 (macOS system bash) and bash 5
# alike. Needs only `oc` -- no awk parsing of wide output here, just
# jsonpath. Set SNR_VAP_NAME to watch a differently-named policy/binding.

set -u

VAP_NAME="${SNR_VAP_NAME:-selfnoderemediation-namespace-prefix}"
interval=5
loop=0

usage() {
	cat <<'EOF'
usage: snr-vap-watch.sh [--loop] [-n SECONDS]

  --loop         refresh in-script instead of exiting, marking changed lines
                 with '*' (use when `watch` is unavailable, e.g. on macOS)
  -n SECONDS     refresh interval for --loop (default 5)
  -h, --help     this message

Set SNR_VAP_NAME to watch a policy/binding other than
selfnoderemediation-namespace-prefix.
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
	--loop) loop=1 ;;
	-n | --interval)
		if [ $# -lt 2 ]; then
			echo "snr-vap-watch: $1 needs a value" >&2
			exit 2
		fi
		interval="$2"
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		echo "snr-vap-watch: unknown option: $1" >&2
		usage >&2
		exit 2
		;;
	esac
	shift
done

if ! command -v oc >/dev/null 2>&1; then
	echo "snr-vap-watch: 'oc' not found in PATH" >&2
	exit 2
fi

# policy prints whether the ValidatingAdmissionPolicy is found and, when it
# is, the CEL expression and deny message/reason it carries -- the fields
# that must match the published example verbatim.
policy() {
	if ! oc get validatingadmissionpolicy "$VAP_NAME" >/dev/null 2>&1; then
		echo "  policy $VAP_NAME: NOT FOUND"

		return
	fi

	echo "  policy $VAP_NAME: found"
	expr="$(oc get validatingadmissionpolicy "$VAP_NAME" -o jsonpath='{.spec.validations[0].expression}' 2>/dev/null)"
	reason="$(oc get validatingadmissionpolicy "$VAP_NAME" -o jsonpath='{.spec.validations[0].reason}' 2>/dev/null)"
	msg="$(oc get validatingadmissionpolicy "$VAP_NAME" -o jsonpath='{.spec.validations[0].messageExpression}' 2>/dev/null)"
	echo "    expression: ${expr:-<unset>}"
	echo "    reason:     ${reason:-<unset>}"
	echo "    message:    ${msg:-<unset>}"
}

# binding prints whether the ValidatingAdmissionPolicyBinding is found and,
# when it is, the enforcement mode -- must read "Deny" once the mitigation is
# actually enforcing rather than just observing.
binding() {
	if ! oc get validatingadmissionpolicybinding "$VAP_NAME" >/dev/null 2>&1; then
		echo "  binding $VAP_NAME: NOT FOUND"

		return
	fi

	actions="$(oc get validatingadmissionpolicybinding "$VAP_NAME" \
		-o jsonpath='{.spec.validationActions}' 2>/dev/null)"
	echo "  binding $VAP_NAME: found (validationActions=${actions:-<unset>})"
}

# snrs lists every real SelfNodeRemediation CR in the cluster. rhwa-2348 only
# ever dry-run creates one, so this must stay empty for the whole run -- any
# line here means something else is remediating for real.
snrs() {
	rows="$(oc get selfnoderemediation -A --no-headers 2>/dev/null)"
	if [ -z "$rows" ]; then
		echo "  none"
	else
		printf '%s\n' "$rows" | awk '{ print "  " $0 }'
	fi
}

snapshot() {
	echo "=== namespace-restriction policy ==="
	policy

	echo
	echo "=== namespace-restriction binding ==="
	binding

	echo
	echo "=== real SelfNodeRemediation CRs (must stay empty) ==="
	snrs
}

if [ "$loop" -eq 0 ]; then
	echo "snr-vap-watch $(date +%H:%M:%S)"
	snapshot
	exit 0
fi

prev="$(mktemp "${TMPDIR:-/tmp}/snr-vap-watch.XXXXXX")"
cur="$(mktemp "${TMPDIR:-/tmp}/snr-vap-watch.XXXXXX")"
trap 'rm -f "$prev" "$cur"' EXIT
trap 'rm -f "$prev" "$cur"; exit 130' INT TERM
: >"$prev"

while :; do
	snapshot >"$cur"
	printf '\033[H\033[2J'
	echo "snr-vap-watch $(date +%H:%M:%S) -- every ${interval}s, '*' marks a change (ctrl-c to stop)"
	awk -v prev="$prev" '
		FILENAME == prev { was[$0]++; next }
		{ print (($0 in was) ? "  " : "* ") $0 }
	' "$prev" "$cur"
	cat "$cur" >"$prev"
	sleep "$interval"
done
