#!/usr/bin/env bash

# This display does not provide the continuous evidence required by the specs.
set -u

namespace="${MDR_WATCH_NS:-openshift-workload-availability}"
interval=5
loop=0

usage() {
	printf '%s\n' 'usage: mdr-watch.sh [--loop] [-n SECONDS]' \
		'  --loop       Refresh the display. Mark changed lines with *.' \
		'  -n SECONDS   Set the refresh interval. The default is 5.' \
		'  -h, --help   Show this help.' \
		'Set MDR_WATCH_NS to select another operator namespace.'
}

while [ "$#" -gt 0 ]; do
	case "$1" in
	--loop) loop=1 ;;
	-n | --interval)
		if [ "$#" -lt 2 ]; then
			printf '%s\n' 'mdr-watch: the interval needs a value' >&2
			exit 2
		fi
		interval="$2"
		shift
		;;
	-n[0-9]*)
		interval="${1#-n}"
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		printf 'mdr-watch: unknown option: %s\n' "$1" >&2
		usage >&2
		exit 2
		;;
	esac
	shift
done

case "$interval" in
'' | *[!0-9]*)
	printf '%s\n' 'mdr-watch: the interval must be a positive integer' >&2
	exit 2
	;;
esac
if ! awk -v interval="$interval" 'BEGIN { exit !(interval > 0) }'; then
	printf '%s\n' 'mdr-watch: the interval must be a positive integer' >&2
	exit 2
fi

if ! command -v oc >/dev/null 2>&1; then
	printf '%s\n' 'mdr-watch: oc is not available' >&2
	exit 2
fi

nodes() {
	local records
	if ! records=$(oc get nodes --request-timeout=10s -o jsonpath='{range .items[*]}{.metadata.name}{"|"}{.metadata.uid}{"|"}{.status.conditions[?(@.type=="Ready")].status}{"|"}{.spec.unschedulable}{"|"}{.status.nodeInfo.bootID}{"|"}{range .spec.taints[*]}{.key}{"="}{.value}{":"}{.effect}{","}{end}{"\n"}{end}' 2>&1); then
		printf '  <Node read failed: %s>\n' "$records"

		return
	fi
	printf '%s\n' "$records" | awk -F '|' '
		BEGIN { print "  NAME | UID | READY | CORDON | FULL BOOT ID | TAINTS" }
		NF >= 6 {
			for (column = 1; column <= 6; column++) if ($column == "") $column = "<unset>"
			printf "  %s | %s | %s | %s | %s | %s\n", $1, $2, $3, $4, $5, $6
			seen++
		}
		END { if (!seen) print "  <no Nodes>" }
	'
}

remediations() {
	local records
	if ! records=$(oc get machinedeletionremediations -A --request-timeout=10s -o jsonpath='{range .items[*]}{.metadata.namespace}{"/"}{.metadata.name}{"|"}{.metadata.uid}{"|"}{.metadata.name}{"|"}{range .status.conditions[*]}{.type}{"="}{.status}{"("}{.reason}{"),"}{end}{"\n"}{end}' 2>&1); then
		printf '  <MDR request read failed: %s>\n' "$records"

		return
	fi
	printf '%s\n' "$records" | awk -F '|' '
		BEGIN { print "  NAME | UID | TARGET NODE | CONDITIONS" }
		NF >= 4 {
			for (column = 1; column <= 4; column++) if ($column == "") $column = "<unset>"
			printf "  %s | %s | %s | %s\n", $1, $2, $3, $4
			seen++
		}
		END { if (!seen) print "  <no MDR requests>" }
	'
}

machines() {
	local records
	if ! records=$(oc get machines -A --request-timeout=10s -o jsonpath='{range .items[*]}{.metadata.namespace}{"/"}{.metadata.name}{"|"}{.metadata.uid}{"|"}{.status.nodeRef.name}{"|"}{.status.phase}{"|"}{.metadata.deletionTimestamp}{"\n"}{end}' 2>&1); then
		printf '  <Machine read failed: %s>\n' "$records"

		return
	fi
	printf '%s\n' "$records" | awk -F '|' '
		BEGIN { print "  NAME | UID | NODE | PHASE | DELETING SINCE" }
		NF >= 5 {
			for (column = 1; column <= 5; column++) if ($column == "") $column = "<unset>"
			printf "  %s | %s | %s | %s | %s\n", $1, $2, $3, $4, $5
			seen++
		}
		END { if (!seen) print "  <no Machines>" }
	'
}

pods() {
	local records
	if ! records=$(oc get pods -n "$namespace" --request-timeout=10s -o jsonpath='{range .items[*]}{.metadata.name}{"|"}{.metadata.uid}{"|"}{.spec.nodeName}{"|"}{.status.phase}{"|"}{range .status.containerStatuses[*]}{.name}{"="}{.ready}{"(restarts:"}{.restartCount}{"),"}{end}{"\n"}{end}' 2>&1); then
		printf '  <Pod read failed: %s>\n' "$records"

		return
	fi
	printf '%s\n' "$records" | awk -F '|' '
		BEGIN { print "  NAME | UID | NODE | PHASE | CONTAINER READINESS" }
		NF >= 4 {
			for (column = 1; column <= 5; column++) if ($column == "") $column = "<unset>"
			printf "  %s | %s | %s | %s | %s\n", $1, $2, $3, $4, $5
			seen++
		}
		END { if (!seen) print "  <no Pods>" }
	'
}

snapshot() {
	printf '%s\n' '=== Nodes ==='
	nodes
	printf '\n%s\n' '=== MDR requests (all namespaces) ==='
	remediations
	printf '\n%s\n' '=== Machines ==='
	machines
	printf '\n=== Namespace Pods: %s ===\n' "$namespace"
	pods
}

if [ "$loop" -eq 0 ]; then
	snapshot
	exit 0
fi

previous=""
while :; do
	current=$(snapshot)
	printf '\033[H\033[2J'
	printf 'mdr-watch: every %ss. * marks a changed line. Press Ctrl-C to stop.\n' "$interval"
	printf '%s\n' "$previous" '---MDR-WATCH-CURRENT---' "$current" | awk '
		$0 == "---MDR-WATCH-CURRENT---" { current = 1; next }
		!current { previous[$0] = 1; next }
		{ print (($0 in previous) ? "  " : "* ") $0 }
	'
	previous="$current"
	sleep "$interval"
done
