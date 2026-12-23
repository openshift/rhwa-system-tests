# tools/watch

Read-only snapshot scripts for watching a cluster while a spec runs.

Specs here are routinely run by hand, one at a time, and the state that matters lives on
the cluster rather than in the Ginkgo log — which reports a step only once it has
finished. Watching live shows an operator rolling out, a CR moving through its conditions,
pods churning through an upgrade, or a node rebooting, and makes a run that is going wrong
obvious minutes before Ginkgo says so. Destructive tests benefit most, because their
evidence often heals before the failure is printed, but these are useful for any spec.

Nothing here changes cluster state, and nothing here is imported by a test suite. They are
for the person running the test, not for the test itself.

## Catalog

| Script | Watches | Written for |
| ------ | ------- | ----------- |
| [`snr-watch.sh`](snr-watch.sh) | Nodes (`Ready`, cordon, boot ID, taint keys), `SelfNodeRemediation` and `NodeHealthCheck` CRs, the live `minPeersForRemediation`, and the agent pods with their ages | [`rhwa-1972`](../../docs/TESTCASES/rhwa-1972.md) — suits any destructive SNR spec |
| [`sbr-watch.sh`](sbr-watch.sh) | Full Node UIDs and boot IDs, storage and rejoin conditions, cordons, rejoin ownership, exact taint values, SBR request conditions and acceptance and OOS confirmation times, and namespace Pods | [RHWA-2092](../../docs/TESTCASES/rhwa-2092.md) |
| [`medik8s-controller-logs.sh`](medik8s-controller-logs.sh) | Live controller-manager logs for the remediation operators (FAR, SNR, SBR, MDR by default), filtered to the trusted-namespace gate's `Ignoring <Kind> in untrusted namespace` denial lines | [`rhwa-2453`](../../docs/TESTCASES/rhwa-2453.md) — the live signal that a controller *ignored* a foreign-namespace CR |
| [`medik8s-webhook-logs.sh`](medik8s-webhook-logs.sh) | Live controller-manager logs for any medik8s operator, filtered to webhook/admission lines, plus the kube-apiserver audit log | [`rhwa-pr-411`](../../docs/TESTCASES/rhwa-pr-411.md) — the only live signal for an admission webhook *rejection*, since a denied create leaves no CR and no Event |

## `snr-watch.sh`

```bash
watch -n 5 -d tools/watch/snr-watch.sh   # Linux, or macOS with `brew install watch`
tools/watch/snr-watch.sh --loop          # anywhere, no `watch` needed
tools/watch/snr-watch.sh                 # one snapshot and exit
```

`-d` is what makes `watch` useful: it highlights whatever changed since the previous tick,
so a boot ID flipping or a taint appearing stands out instead of having to be spotted by
eye. macOS ships no `watch`, so `--loop` does the same job in-script, marking every line
that was not in the previous tick with a leading `*`. Either way the marking only survives
one tick, so for a precise record of *when* something changed, log the diffs instead of
eyeballing them.

| Block | Shows |
| ----- | ----- |
| `nodes` | name, `Ready`, cordon, first 8 chars of `status.nodeInfo.bootID`, taint keys |
| `remediation CRs` | `SelfNodeRemediation` and `NodeHealthCheck` across all namespaces |
| `snrc` | live `spec.minPeersForRemediation` from the default `SelfNodeRemediationConfig` |
| `agent pods` | name, ready, status, age and node for everything in the operator namespace |

Record the boot IDs of the nodes under test **before** starting a run. That is what most
remediation specs actually assert on, and it is the one value that tells a real reboot
apart from a node that merely went briefly unreachable.

A rebooting node appears in three stages, and the last is the slowest:

1. `Ready` becomes **`Unknown`** (not `False`) roughly 40s after the kubelet stops
   heartbeating — the node-lifecycle controller marking a stale status, which is right for
   a node that vanished rather than one reporting itself unhealthy.
2. The taint manager adds `unreachable` and `not-ready`, each twice: once `NoSchedule` and
   once `NoExecute`. The script prints keys only, so the repetition is expected.
3. `bootID` changes — only once the kubelet re-registers, so this marks the node coming
   *back*, not going down.

Requires only `oc` logged in and `awk`; it runs on Fedora Linux and macOS alike. Each tick
is four small reads; raise `-n` to reduce API traffic. `SNR_WATCH_NS` overrides the
namespace.

## `sbr-watch.sh`

```bash
tools/watch/sbr-watch.sh
tools/watch/sbr-watch.sh --loop -n 5
```

The script uses `oc` and POSIX `awk`. Its shell syntax supports Bash 3.2.
Set `SBR_WATCH_NS` to select another namespace. The default is `openshift-workload-availability`.

| Block | Shows |
|---|---|
| Nodes | Name, full UID, Ready, cordon, full API boot ID, `SBRStorageUnhealthy`, `SBRRejoinPending`, `sbr.medik8s.io/rejoin-cordon`, and taint key/value/effect |
| SBR requests | Namespace/name, full UID, target, all conditions, acceptance time, and first OOS confirmation time |
| Namespace Pods | All namespace Pods with full UIDs, Nodes, phases, container readiness, and restart counts |

Record the initial boot IDs before the case. A no-reboot interval must preserve the relevant host boot IDs.
A requested reboot changes the target boot ID. An agent replacement changes its Pod UID.
The API boot ID can remain stale while kubelet cannot report. The display cannot replace the test's direct host observations.
In cases 21 and 22, look for the rejoin ownership annotation, the target cordon, and `SBRRejoinPending=True` after API access returns.
During release, the ownership annotation disappears and the pending condition clears.

The script marks changed lines with `*`. Missing fields appear as `<unset>`, and failed API reads have explicit messages.
The display provides diagnostics. It cannot establish that a transient CR or taint never existed between reads.

## `medik8s-controller-logs.sh`

```bash
tools/watch/medik8s-controller-logs.sh                     # far snr sbr mdr, denials only
tools/watch/medik8s-controller-logs.sh snr sbr             # a subset
tools/watch/medik8s-controller-logs.sh --raw               # all log lines, no filter
tools/watch/medik8s-controller-logs.sh --grep 'incorrect-node-name'
tools/watch/medik8s-controller-logs.sh all                 # every medik8s operator incl. nhc/nmo
```

Follows the controller-manager logs of the workload-availability remediation
operators in one terminal, every line prefixed with its operator. By default
it shows **only the trusted-namespace denials** — the
`Ignoring <Kind> in untrusted namespace` lines every controller's gate logs
before its real reconciler runs — so during a boundary spec run
([rhwa-2453](../../docs/TESTCASES/rhwa-2453.md)) what scrolls by is exactly
the set of controllers acknowledging that they ignored the foreign-namespace
CRs:

```
[snr] [pod/self-node-remediation-controller-manager-5c4d67db59-tdhmr/manager] 2026-12-18T23:50:27Z	INFO	controller.SelfNodeRemediation	Ignoring SelfNodeRemediation in untrusted namespace	{"namespace": "namespace-boundary-x7k2p", "name": "incorrect-node-name"}
```

Silence from an operator whose CR was just created is the regression signal;
`--raw` exposes what the controller did instead (reconcile noise naming the
foreign CR, finalizers, NodeNotFound conditions). It is a log tail, not a
periodic snapshot, so it already follows (`-f`) and has no `--loop` mode.

Tails **every pod** behind each Deployment — SNR and FAR run two replicas,
only the leader reconciles, and leadership can move mid-run, so
`oc logs deploy/x` can silently miss the replica that logged the denial. Pods
are resolved once at startup; a controller pod that restarts mid-run stops
being followed, so re-run the script if that happens. An operator whose
Deployment is missing (not installed) is reported, not silently skipped.

SBR is special: its `StorageBasedRemediation` reconciler — the component with
the gate — does not run in the controller-manager at all; it runs in the
**sbr-agent DaemonSet**, which the SBR config controller creates only when a
`StorageBasedRemediationConfig` CR exists. The agent pods are tailed too,
prefixed `[sbr-agent]`; when no agent DaemonSet exists the tool says so,
because then no SBR component watches `StorageBasedRemediation` CRs and no
denial can ever be logged.

Requires `oc`, `grep` and `awk`; runs on Fedora Linux and macOS (bash 3.2)
alike. `MEDIK8S_WATCH_NS` overrides the namespace.

## `medik8s-webhook-logs.sh`

```bash
tools/watch/medik8s-webhook-logs.sh snr              # filtered, follow
tools/watch/medik8s-webhook-logs.sh snr --raw        # unfiltered, follow
tools/watch/medik8s-webhook-logs.sh all              # every known operator, prefixed
```

An admission webhook rejection is a synchronous response from the apiserver back to the
caller: the denied object never reaches etcd (no CR to `oc get`) and never emits a cluster
Event. So the state-snapshot scripts above have nothing to show for it — this script tails
the operator's controller-manager pod directly instead, which is the only place the
rejection is visible live. It is a log tail, not a periodic snapshot, so it does not pair
with `watch -d` and has no `--loop` mode; it already follows (`-f`).

Accepts one of `snr far mdr nhc nmo sbr all` and maps it to that operator's
controller-manager `Deployment` (all of them currently live in the same
`openshift-workload-availability` namespace — override with `MEDIK8S_WATCH_NS`). By default
it greps for `webhook|admission|denied|rejected|trusted namespace` (case-insensitive) across
all containers in the pod; `--raw` disables the filter. `all` tails every operator in the
background with `[operator]` prefixes and cleans up on Ctrl-C.

### The audit-log half

Pod logs alone cannot show an admission *decision* — a controller-runtime webhook logs only
that validation ran (`validate create {"name": ...}`), never the allow/deny or the rejection
message. That text is recorded in the **kube-apiserver audit log** instead, one file per
control-plane node, and the request can land on any master behind the API load balancer —
so the tool tails all of them, prefixed `[audit/<node>]`:

```
[audit/ip-10-0-2-62] 2026-12-16T19:41:54.256881Z create tool-verify-audit/tool-verify-fake-node -> 403 Forbidden: admission webhook "vselfnoderemediation.kb.io" denied the request: SelfNodeRemediation "tool-verify-fake-node" is only allowed to be created in trusted namespaces: ...
```

Scoped to any apiGroup containing `medik8s.io`, dropping routine `list`/`watch` successes
(the operators' own informer traffic) while keeping every create/update/delete and any
failure. Audit entries appear up to one `--audit-interval` (default 5s) after the event.

`oc adm node-logs --path=` has no follow or tail for file logs, so the tool polls the
kubelet's log endpoint over HTTPS with incremental `Range` requests — a 1-byte probe reads
the current size from the `Content-Range` header, then each poll fetches only the bytes
appended since the last one; the 100MB+ file is never re-downloaded. This needs
`system:node-admins`-level access (the same as `oc adm node-logs`), plus `curl`, `jq` and
`openssl` for the kubeconfig credential extraction; without them the audit half skips with
a message and the pod-log half still works (`--no-audit` disables it explicitly).

## Adding one

Per [`docs/TESTCASES/AGENTS.md`](../../docs/TESTCASES/AGENTS.md), a new test either reuses
a script here or adds its own, and documents the invocation in section 11 of its test case
document. Keep to the same shape:

- **Read-only.** No patches, no deletes, no `oc debug`. Someone will run this against a
  cluster mid-test; it must not perturb what is being measured.
- **Runs on Fedora Linux and on a MacBook.** No `python3` (macOS has none without the
  Xcode command line tools) — `oc -o custom-columns` plus `awk` covers most needs. Stay
  within POSIX `awk` (BSD awk on macOS, gawk on Fedora), target bash 3.2, and avoid
  GNU-only flags on `sed`, `date` and `head`. macOS has no `watch`, so offer a
  self-refreshing `--loop` as well. Test on both: the failure mode is silently wrong
  columns, not an error.
- **Do not let the display churn.** Anything that changes every tick — a pod age in
  seconds, a timestamp inside the diffed body — marks its line as changed on every
  refresh and buries the changes that matter. `snr-watch.sh` trims `6m21s` to `6m` for
  exactly this reason.
- **Show the spec's own subject.** A remediation test wants nodes and CRs; an upgrade test
  wants CSVs, subscriptions and pod ages. Watch what that spec asserts on.
- **One screen per tick, stable line order.** `watch -d` diffs the rendered text, so sort
  output and keep column widths fixed — otherwise every tick looks like it changed.
- **Degrade quietly.** Print a placeholder when the API is unreachable rather than erroring
  out. During a connectivity test, an unreachable API is a result, not a crash.
- **Say what must not change.** The gotchas above (`Unknown` not `False`, doubled taints,
  boot ID arriving last) cost real debugging time to learn. Write yours down.
- **List it in the catalog** above, and document its invocation in section 11 of the test
  case document.
