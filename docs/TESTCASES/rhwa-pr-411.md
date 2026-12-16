# self-node-remediation P 411 — SNR honors `SelfNodeRemediation` CRs only in the operator namespace

## 1. Metadata

| Field                        | Value |
| ---------------------------- | ----- |
| Work item                    | [medik8s/self-node-remediation PR #411](https://github.com/medik8s/self-node-remediation/pull/411) |
| `reportxml.ID`               | `411` |
| Polarion (legacy) — OPTIONAL | None |
| Operators                    | SNR candidate build containing PR #411|
| Suite                        | `tests/snr-operator` |
| Spec file                    | `tests/snr-operator/tests/namespace_boundary.go` |
| Author                       | eemcmullan |
| Status                       | draft |

## 2. Summary

A `SelfNodeRemediation` CR must only be honored when it is created in the SNR
operator's deployment namespace. The admission webhook rejects foreign-namespace
creates immediately, and the controller ignores any foreign-namespace CR that
reaches storage despite admission being bypassed or unavailable.

## 3. Scope

- **In scope**:
  - Admission rejection of a `SelfNodeRemediation` CR created outside
    `openshift-workload-availability`.
  - Controller-side rejection of a CR that reaches storage while the webhook is
    deliberately scoped away from one generated test namespace.
  - The target worker remaining Ready, keeping its boot ID and creation
    timestamp, and acquiring neither the
    `remediation.medik8s.io/self-node-remediation` nor the
    `node.kubernetes.io/out-of-service` taint.
  - The foreign CR gaining no finalizer and no status conditions.
  - The controller emitting the `RemediationIgnoredWrongNamespace` warning event.
- **Out of scope**:
  - OLM ClusterRole aggregation and namespace `edit`/`admin` RBAC setup.
  - Peer-health gRPC scoping, which is covered by upstream unit and envtest
    coverage in PR #411.
  - Agent informer-cache scoping, which is not directly externally observable.
  - Terminating foreign-CR finalizer cleanup.
  - Manual cleanup of taints left by pre-fix foreign-namespace CRs.
  - NHC integration with a `SelfNodeRemediationTemplate` outside the operator
    namespace.
  - A separate in-namespace positive-control remediation test; existing
    `worker_remediation.go` and `master_remediation.go` cover the supported
    path.

## 4. Environment

| Requirement  | Value |
| ------------ | ----- |
| Cluster      | OCP ≥ 4.13 with SNR installed; the controller spec requires a multi-node cluster with ≥ 2 Ready workers |
| Topology     | any multi-worker topology; the controller spec skips below 2 Ready workers |
| Platform     | any |
| Storage      | none |
| Network      | connected or disconnected |
| Namespace    | `openshift-workload-availability` (`medik8sparams.OperatorNs`) |
| Destructive? | yes — the controller spec creates a CR that reboots the target worker on a pre-fix build |

Environment variables:

```bash
export KUBECONFIG=/absolute/path/to/kubeconfig
export ECO_TEST_FEATURES=snr-operator
export ECO_TEST_LABELS='operator:snr && stability:candidate'
export WORKLOAD_IMAGE=registry.access.redhat.com/ubi9/ubi-minimal:latest
```

Both specs in this file are the only ones in the SNR suite labeled
`stability:candidate`, so `operator:snr && stability:candidate` selects exactly
these two and nothing else. The webhook spec is `tier:acceptance` and the
controller spec is `tier:resiliency`, so filtering on a single tier runs only one
of them; use the `stability:candidate` filter above to run both.

`WORKLOAD_IMAGE` is required by the suite-wide test bootstrap (the
`medik8sparams` package panics at load time if it is unset); these specs do not
start a workload pod.

## 5. Preconditions

1. The SNR controller-manager deployment is Ready.
2. The cluster has at least 2 Ready, schedulable worker nodes for the
   controller spec; the spec skips below that count.
3. The selected worker is Ready and carries neither
   `remediation.medik8s.io/self-node-remediation` nor
   `node.kubernetes.io/out-of-service`.
4. Any stale `SelfNodeRemediation` CR for the selected worker is removed before
   the test starts.
5. The fake node used by the admission spec does not exist in the cluster.
6. A `ValidatingWebhookConfiguration` containing webhook
   `vselfnoderemediation.kb.io` exists.

## 6. Test steps

Shared setup:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 1 | `Verifying the SNR controller-manager deployment is ready` | The SNR deployment is Ready |

Spec 1 — `Verify the SNR webhook rejects a SelfNodeRemediation outside the operator namespace`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 2 | `Creating a foreign namespace for the admission test` | A generated namespace is created |
| 3 | `Verifying the fake target node name does not belong to a real cluster node` | No `Node` named `incorrect-node-name` exists; this safety check keeps the admission test non-destructive if the webhook unexpectedly fails open |
| 4 | `Attempting to create a SelfNodeRemediation in the foreign namespace` | The API server rejects the create with `SelfNodeRemediation "<name>" is only allowed to be created in trusted namespaces: openshift-workload-availability, openshift-workload-availability* (got namespace "<foreign-namespace>")` |
| 5 | `Verifying the rejected SelfNodeRemediation was not persisted` | The CR remains NotFound for the full observation window |

Spec 2 — `Verify the SNR controller ignores a foreign-namespace SelfNodeRemediation`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 6 | `Verifying the cluster has enough Ready worker nodes` | At least 2 Ready workers are present; otherwise the spec skips |
| 7 | `Selecting a Ready worker node without SNR remediation taints` | A Ready, untainted worker is selected |
| 8 | `Pre-cleaning any stale SelfNodeRemediation for the target worker` | Any stale CR for that worker is gone |
| 9 | `Creating a foreign namespace that bypasses the SNR webhook` | A generated namespace carrying the bypass label is created |
| 10 | `Patching the SNR webhook to exclude only the generated namespace` | The SNR webhook no longer matches that namespace; the original selector is captured for restore |
| 11 | `Creating a foreign-namespace SelfNodeRemediation for the target worker` | The CR is persisted because admission is bypassed |
| 12 | `Waiting for the controller to report that the foreign CR is ignored` | A `RemediationIgnoredWrongNamespace` warning event appears on the CR |
| 13 | `Verifying the target worker is not remediated` | For the full observation window the worker stays Ready, keeps its boot ID and creation timestamp, has neither remediation taint, and the CR has no finalizer or status conditions |

## 7. Pass criteria

- Two specs with `reportxml.ID("411")` run and pass.
- The webhook spec proves that a foreign-namespace create is rejected with the
  exact namespace-boundary message and that no CR is persisted.
- The controller spec proves that a foreign-namespace CR which reaches storage
  is ignored rather than remediated:
  - `RemediationIgnoredWrongNamespace` is emitted as a warning event.
  - The target worker's boot ID and creation timestamp remain unchanged.
  - The target worker remains Ready.
  - Neither `remediation.medik8s.io/self-node-remediation` nor
    `node.kubernetes.io/out-of-service` is applied.
  - The foreign CR gains no finalizer and no status conditions.
- Cleanup finishes: the foreign CR and generated namespace are gone, the SNR
  webhook's original namespace selector is restored, and the target worker is
  Ready.

## 8. Failure / known issues

None

- The webhook spec fails because the foreign-namespace create is **not** rejected
  — the CR is persisted instead of returning the admission error. This is not
  destructive: the CR targets the fake node `incorrect-node-name`, which does not
  exist, so no real node is touched.
- The controller spec fails because the foreign-namespace CR **is** honored: no
  `RemediationIgnoredWrongNamespace` event appears and the controller remediates
  the target worker, which may reboot it.

Run both only against the candidate build; the missing
rejection and the reboot are the regression signals, not flakes.

## 9. Cleanup

- The webhook spec's `DeferCleanup` deletes its generated namespace and waits
  until it is gone.
- The controller spec's `DeferCleanup`:
  1. deletes the foreign-namespace `SelfNodeRemediation` and waits until it is
     gone;
  2. waits for the target worker to return Ready;
  3. restores the original SNR webhook namespace selector;
  4. deletes the generated namespace and waits until it is gone.
- Cleanup runs even when a spec fails midway. Missing resources are treated as
  already clean. A worker that does not return Ready is reported with
  `AddReportEntry` rather than silently ignored.

## 10. Labels

The `Describe` carries:

```go
Label(labels.OperatorSNR, snrparams.Label)
```

The admission spec carries:

```go
Label(
    labels.TierAcceptance,
    labels.DisruptionNonDestructive,
    labels.PlatformAny,
    labels.FrequencyPresubmit,
    labels.ComponentWebhook,
    labels.StabilityCandidate,
)
```

The controller spec carries:

```go
Label(
    labels.TierResiliency,
    labels.DisruptionDestructive,
    labels.PlatformAny,
    labels.FrequencyNightly,
    labels.ComponentController,
    labels.StabilityCandidate,
)
```

## 11. Running it standalone

Run both specs:

```bash
ginkgo -v --label-filter="operator:snr && stability:candidate" \
    --focus="SNR Security - Namespace Boundary" ./tests/snr-operator/...
```

To run only the nondestructive webhook spec (safe on any cluster):

```bash
ginkgo -v --label-filter="operator:snr && tier:acceptance" \
    --focus="rejects a SelfNodeRemediation outside the operator namespace" \
    ./tests/snr-operator/...
```

To run only the destructive controller spec:

```bash
ginkgo -v --label-filter="operator:snr && tier:resiliency" \
    --focus="ignores a foreign-namespace SelfNodeRemediation" \
    ./tests/snr-operator/...
```

### Watching the cluster while it runs

Record the target worker's boot ID before the run, then use:

```bash
tools/watch/snr-watch.sh --loop
```

or:

```bash
watch -n 5 -d tools/watch/snr-watch.sh
```

The target worker's `Ready`, cordon, boot ID and taint keys must not change.
The `SelfNodeRemediation` CR should appear in the generated foreign namespace,
but no reboot or remediation taint may follow it.

For the admission spec, `snr-watch.sh` shows nothing by design: the webhook
rejects the create synchronously, so no CR is persisted and no Event is
emitted. The two live signals for that spec come from
`tools/watch/medik8s-webhook-logs.sh`:

```bash
tools/watch/medik8s-webhook-logs.sh snr
```

It tails every pod behind the SNR controller-manager Deployment (the webhook
Service load-balances across both replicas, so `oc logs deploy/...` can miss
the one that handled the request) and the kube-apiserver audit log on **all
control-plane nodes**, since the request can land on any master behind the API
load balancer. The pod log shows the webhook invocation
(`selfnoderemediation-resource validate create {"name": ...}`); the audit log
is the only place the actual decision is recorded:

```
[audit/ip-10-0-2-62] 2026-12-16T19:41:54Z create snr-namespace-boundary-<suffix>/incorrect-node-name -> 403 Forbidden: admission webhook "vselfnoderemediation.kb.io" denied the request: SelfNodeRemediation "incorrect-node-name" is only allowed to be created in trusted namespaces: openshift-workload-availability, openshift-workload-availability* (got namespace "snr-namespace-boundary-<suffix>")
```

The `403 Forbidden` line with the trusted-namespaces message is the pass
evidence for the admission spec, visible within one `--audit-interval` (5s by
default) of the `Attempting to create a SelfNodeRemediation in the foreign
namespace` step. For the controller spec, the same tool shows the CR being
persisted (`create -> 201`) and `snr-watch.sh` shows the foreign-namespace CR
in its `remediation CRs` block — the two tools together cover both sides of
the boundary. The audit tailer needs `system:node-admins`-level access plus
`curl`, `jq` and `openssl`; without them the tool degrades to pod logs only
(`--no-audit` disables the audit half explicitly).

## 12. Implementation sketch

Implemented in `tests/snr-operator/tests/namespace_boundary.go`.

The two `It` blocks share a `BeforeAll` that verifies the SNR deployment is
Ready. The admission spec creates a generated foreign namespace and attempts to
create a `SelfNodeRemediation` targeting a fake node. The controller spec
selects a real Ready worker, temporarily patches only the
`vselfnoderemediation.kb.io` webhook's `namespaceSelector` to exclude the
generated namespace, persists a foreign-namespace CR, waits for the
controller's warning event while checking the no-remediation invariants, and
then watches those invariants with `Consistently`.

## 13. Documentation to update

- `tests/snr-operator/README.md` — add the two specs to the suite catalog.
- `tools/watch/README.md` — lists both `snr-watch.sh` (reused) and
  `medik8s-webhook-logs.sh` (added for this test case: it is the only live
  signal for the admission spec's webhook rejection).
- `docs/README.md` — no change; this is an operator-specific test case.
