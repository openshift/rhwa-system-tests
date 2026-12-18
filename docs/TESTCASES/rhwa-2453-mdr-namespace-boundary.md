# machine-deletion-remediation 2453 — MDR webhook rejects `MachineDeletionRemediation` creates outside trusted namespaces

## 1. Metadata

| Field                        | Value |
| ---------------------------- | ----- |
| Jira                         | [RHWA-2453](https://redhat.atlassian.net/browse/RHWA-2453) |
| `reportxml.ID`               | `2453` |
| Polarion (legacy) — OPTIONAL | None |
| Operators                    | MDR candidate build containing [machine-deletion-remediation PR #234](https://github.com/medik8s/machine-deletion-remediation/pull/234) |
| Suite                        | `tests/mdr-operator` |
| Spec file                    | `tests/mdr-operator/tests/namespace_boundary.go` |
| Author                       | whayutin |
| Status                       | implemented |

## 2. Summary

A `MachineDeletionRemediation` CR must only be admitted when it lives in a trusted
namespace — the operator's own deployment namespace plus the
`openshift-workload-availability` prefix, plus `openshift-machine-api` where
MachineHealthCheck creates MDR CRs as part of the supported MHC integration
(CVE-2026-133354 / RHSB-2026-022, the OLMv0 role-aggregation privilege
escalation). PR #234 is a webhook-only fix: the `vmachinedeletionremediation.kb.io`
validating webhook is the enforcement of record and rejects foreign-namespace
creates synchronously, so the CR never reaches etcd. There is deliberately no
controller-side gate behind it. Two specs prove the same admission denial with
different targets: one against a fake node the spec first proves does not exist,
and one against a real, Ready cluster node — the shape MachineHealthCheck would
actually create when it triggers MDR.

## 3. Scope

- **In scope**:
  - A fail-fast check that the deployed build serves the boundary: the
    controller-manager deployment has the `DEPLOYMENT_NAMESPACE` env (the
    webhook's only trust source; pre-boundary builds neither set it nor fail
    without it) and the `vmachinedeletionremediation.kb.io` webhook exists. A
    wrong build or a webhook-disabled deployment fails `BeforeAll` with the
    expected PR instead of confusing spec timeouts.
  - Admission rejection of a `MachineDeletionRemediation` CR created outside the
    trusted namespaces, asserted through the rendering-independent parts of
    the denial (the denying webhook, the boundary message, a trusted namespace
    being named, the rejected namespace) and a not-persisted check — once
    against the fake node `mdr-boundary-fake-node` and once against a real,
    Ready cluster node (a worker when one exists, otherwise any Ready node).
- **Out of scope**:
  - Controller-side enforcement of a CR that reaches storage despite
    admission: PR #234 intentionally has no gate, so a landed foreign CR is
    processed by the pre-existing controller. Testing that behavior would
    test the accepted risk, not the fix.
  - Creates in the trusted `openshift-machine-api` namespace (the MHC
    integration path): the trusted-namespace positive path is not asserted
    here; the operator's own e2e covers the honored path end to end.
  - `MachineDeletionRemediationTemplate` admission: PR #234 registers no
    webhook for templates.
  - The UPDATE-rejection leg.
  - The SBR-side boundary, covered by the sibling spec in
    `tests/sbr-operator/tests/namespace_boundary.go`
    ([rhwa-system-tests PR #171](https://github.com/openshift/rhwa-system-tests/pull/171)),
    and the SNR-side boundary in
    `tests/snr-operator/tests/namespace_boundary.go`.

## 4. Environment

| Requirement  | Value |
| ------------ | ----- |
| Cluster      | OCP with MDR installed; any topology |
| Topology     | any; the fake-node spec targets `mdr-boundary-fake-node`, the real-node spec picks a Ready node at runtime, so neither depends on cluster size, worker roles or storage |
| Platform     | any |
| Storage      | none created by the test |
| Network      | connected or disconnected |
| Namespace    | `openshift-workload-availability` (`medik8sparams.OperatorNs`) |
| Destructive? | no on a fixed build — the webhook denies both creates synchronously and nothing reaches etcd. The fake-node spec is safe even without the webhook (only a `NodeNotFound` error is reachable); the real-node spec is guarded by the `BeforeAll` webhook check, so its create can only be admitted when the boundary logic itself is broken, and `DeferCleanup` removes the generated namespace (and any CR in it) immediately after |

Environment variables:

```bash
export KUBECONFIG=/absolute/path/to/kubeconfig
export ECO_TEST_FEATURES=mdr-operator
export ECO_TEST_LABELS='operator:mdr && stability:candidate'
export WORKLOAD_IMAGE=registry.access.redhat.com/ubi9/ubi-minimal:latest
```

These two specs are the only ones in the MDR suite labeled
`stability:candidate`, so `operator:mdr && stability:candidate` selects
exactly them and nothing else.

`WORKLOAD_IMAGE` is required by the suite-wide test bootstrap (the
`medik8sparams` package panics at load time if it is unset); these specs do not
start a workload pod or read the image.

## 5. Preconditions

1. The MDR controller-manager deployment is Ready.
2. The deployed build carries the trusted-namespace boundary: the deployment
   sets `DEPLOYMENT_NAMESPACE` (asserted in `BeforeAll`; a pre-#234 build fails
   fast with the expected PR).
3. The fake node `mdr-boundary-fake-node` used by the spec does not exist in
   the cluster.
4. Namespaces leaked from a previous hard-killed run are swept before the
   suite starts. The sweep is label-scoped: only namespaces carrying the
   suite label (`test.medik8s.io/mdr-namespace-boundary`) are deleted, so an
   unrelated namespace that happens to share the name prefix is never
   touched.
5. A `ValidatingWebhookConfiguration` containing webhook
   `vmachinedeletionremediation.kb.io` exists and the manager serves it (a
   bundle that ships the boundary image without the webhook carries the fix
   inert and fails `BeforeAll`).

## 6. Test steps

Shared setup (`BeforeAll`):

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 1 | `Verifying the MDR controller-manager deployment is ready` | The MDR deployment is Ready |
| 2 | `Verifying the deployed MDR build enforces the trusted-namespace boundary` | The deployment env contains `DEPLOYMENT_NAMESPACE` and the `vmachinedeletionremediation.kb.io` webhook exists; otherwise `BeforeAll` fails with the expected PR (#234) |
| 3 | `Sweeping leaked namespace-boundary namespaces from previous runs` | Any leftover namespace carrying the suite label is deleted and waited for; unrelated namespaces sharing the prefix are never touched |

Spec 1 — `Verify the MDR webhook rejects a MachineDeletionRemediation outside the operator namespace`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 4 | `Verifying the fake target node name does not belong to a real cluster node` | No `Node` named `mdr-boundary-fake-node` exists; this safety check keeps the admission test non-destructive on a build without the webhook |
| 5 | `Creating a foreign namespace for the admission test` | A generated namespace is created |
| 6 | `Attempting to create a MachineDeletionRemediation in the foreign namespace` | The CR's YAML is dumped to the Ginkgo log before the create; the API server rejects the create; the full admission error and the denial's stable parts are asserted: `vmachinedeletionremediation.kb.io`, the boundary message, a trusted namespace and the rejected namespace (asserted through rendering-independent substrings: the trusted-set rendering lives in PR #234's `api/v1alpha1/boundary_webhook.go` and may change over review) |
| 7 | `Dumping the controller-manager webhook log lines for the denied create` | The validator invocation lines (`machinedeletionremediation-webhook validate create {...}`) and the denial lines (`machinedeletionremediation-webhook Admission denied {... "reason": ...}`) from every controller pod are dumped to the Ginkgo log (best effort, retried up to 15s; never fails the spec) |
| 8 | `Verifying the rejected MachineDeletionRemediation was not persisted` | The CR remains NotFound for the rejection check window (30s — a webhook denial is synchronous) |

Spec 2 — `Verify the MDR webhook rejects a MachineDeletionRemediation for a real node outside the operator namespace`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 9 | `Selecting a real cluster node as the remediation target` | A Ready worker node is picked (deterministic: names sorted, first taken); on clusters without a Ready worker, any Ready node. The pick is logged |
| 10 | `Creating a foreign namespace for the admission test` | A generated namespace is created |
| 11 | `Attempting to create a MachineDeletionRemediation for the real node in the foreign namespace` | Same pre-create YAML dump, denial assertions and webhook-log dump as the fake-node spec, against the real node's name |
| 12 | `Verifying the rejected MachineDeletionRemediation was not persisted` | The CR remains NotFound for the rejection check window |

## 7. Pass criteria

- Both specs with `reportxml.ID("2453")` run and pass.
- The `BeforeAll` build guard passes: the deployment sets
  `DEPLOYMENT_NAMESPACE` and the remediation webhook exists.
- Each spec proves that a foreign-namespace create — for a nonexistent node
  and for a real cluster node alike — is rejected by the remediation webhook
  with the boundary message, that a trusted namespace and the rejected
  namespace are named in the denial, and that no CR is persisted.
- Cleanup finishes: the generated namespaces are gone.

## 8. Failure / known issues

- On a build or deployment without machine-deletion-remediation PR #234 the
  `BeforeAll` build guard fails fast with the expected PR instead of a spec
  timeout: the deployment carries no `DEPLOYMENT_NAMESPACE` env, or no
  `ValidatingWebhookConfiguration` serves the remediation webhook (an OLM CSV
  without webhook definitions, or a manager started with webhooks disabled,
  ships the fix inert).
- On a build without the boundary the fake-node spec fails because the create
  is **not** rejected — the CR is persisted instead of returning the
  admission error. This is not destructive: the CR targets the fake node
  `mdr-boundary-fake-node`, which does not exist.
- The real-node spec is guarded by the `BeforeAll` webhook check and only
  runs where the webhook is registered; if the webhook's boundary logic
  itself is broken (admits a foreign-namespace create for a real node), the
  spec fails and `DeferCleanup` deletes the generated namespace — and the
  persisted CR with it — immediately after. Run it against candidate builds
  where a webhook is verifiably serving.

Run only against the candidate build; the missing rejection is the regression
signal, not a flake.

## 9. Cleanup

- Each spec's `DeferCleanup` deletes its generated namespace — and any CR
  persisted in it, should the webhook ever fail open — and waits until it is
  gone.
- Cleanup runs even when a spec fails midway. Missing resources are treated
  as already clean.

## 10. Labels

The `Describe` carries:

```go
Label(labels.OperatorMDR, mdrparams.Label)
```

Each admission spec carries:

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

## 11. Running it standalone

```bash
ginkgo -v --always-emit-ginkgo-writer \
    --label-filter="operator:mdr && stability:candidate" \
    --focus="MDR Security - Namespace Boundary" ./tests/mdr-operator/...
```

`--always-emit-ginkgo-writer` makes the specs' evidence dumps (the CR YAML
before the admission attempt, the full admission error, the
controller-manager webhook log lines) appear for passing runs too; without
it, GinkgoWriter output is only emitted for failing specs. Prefer invoking
the CLI through `go run github.com/onsi/ginkgo/v2/ginkgo` from the repo root
when the installed `ginkgo` binary lags the library version in `go.mod`
(the CLI/library version mismatch otherwise prints a warning and may cause
flag-parsing errors).

Run the watch script alongside the suite in a second terminal — see
[tools/watch](../../tools/watch/README.md):

```bash
tools/watch/medik8s-webhook-logs.sh mdr
```

- `tools/watch/medik8s-webhook-logs.sh mdr` — tails every
  `machine-deletion-remediation-controller-manager` pod, filtered to
  webhook/admission lines (the `machinedeletionremediation-webhook validate
  create {...}` invocation lines and the `Admission denied {...}` lines), and
  polls the kube-apiserver audit log on every control-plane node for the
  admission decision itself: `create <ns>/<name> -> 403 Forbidden: admission
  webhook "vmachinedeletionremediation.kb.io" denied the request: ...`. An
  admission rejection is never a CR or a cluster Event — the denied create
  never reaches etcd — so the audit log is the only cluster-side record of
  the decision. Requires `curl`, `jq`, `openssl` and node-logs-level access;
  the audit section skips itself with a message when any is missing
  (`--no-audit` runs pod logs only).

## 12. Implementation sketch

Implemented in `tests/mdr-operator/tests/namespace_boundary.go`.

The two `It` blocks share a `BeforeAll` that verifies the MDR deployment is
Ready, guards the deployed build (the `DEPLOYMENT_NAMESPACE` env and the
remediation webhook are boundary-deployment markers) and sweeps leaked
suite-labeled namespaces from previous runs.

Both specs attempt to create a `MachineDeletionRemediation` named after their
target node in a generated foreign namespace; the CR name is the target node
name and the spec is intentionally empty, matching `buildMDR`. The fake-node
spec targets `mdr-boundary-fake-node` (after proving it does not exist); the
real-node spec picks a Ready worker — or any Ready node when no worker is
Ready — via `pickMDRBoundaryRealNodeName`, sorting names for a deterministic
pick. The shared `expectForeignRemediationCreateRejected` helper performs the
create and asserts the denial, only through rendering-independent parts: the
trusted-set rendering of `api/v1alpha1/boundary_webhook.go` (PR #234) may
change over review, so the exact string is deliberately not pinned. A
`Consistently` window then proves the rejected CR was never persisted.

The helper also emits the evidence to the Ginkgo log
(`--always-emit-ginkgo-writer`): `printBoundaryCRYaml` dumps the CR exactly
as submitted before the admission attempt, the raw admission error is
printed verbatim, and `printMDRWebhookDenialLogs` fetches the pod logs of
every controller replica bounded to just before the create — any replica may
have served the webhook — filtered to the validator invocation and denial
lines, retried up to 15s for pod-log API lag. MDR controller pods only carry
the `control-plane=controller-manager` label, which every medik8s operator
shares in `openshift-workload-availability`, so the pods are selected by
their deployment-name prefix instead. All log dumping is reporting evidence
only and never fails the spec; the denial is asserted from the create error.

## 13. Documentation to update

- `tests/mdr-operator/README.md` — the spec is in the suite catalog
  (section 12).
- `tools/watch/README.md` — `medik8s-webhook-logs.sh` is added to the catalog
  (it covers `mdr` alongside the other operators).
- `docs/README.md` — no change; this is an operator-specific test case.
