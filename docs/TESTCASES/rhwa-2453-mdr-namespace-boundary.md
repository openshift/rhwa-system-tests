# machine-deletion-remediation 2453 — MDR honors `MachineDeletionRemediation` CRs only in trusted namespaces

## 1. Metadata

| Field                        | Value |
| ---------------------------- | ----- |
| Jira                         | [RHWA-2453](https://redhat.atlassian.net/browse/RHWA-2453) |
| `reportxml.ID`               | `2453` |
| Polarion (legacy) — OPTIONAL | None |
| Operators                    | MDR candidate build containing [machine-deletion-remediation PR #233](https://github.com/medik8s/machine-deletion-remediation/pull/233) |
| Suite                        | `tests/mdr-operator` |
| Spec file                    | `tests/mdr-operator/tests/namespace_boundary.go` |
| Author                       | mpryc |
| Status                       | implemented |

## 2. Summary

A `MachineDeletionRemediation` CR must only be honored when it lives in a
trusted namespace — the operator's own namespace, the
`openshift-workload-availability` prefix, and `openshift-machine-api`, where
MachineHealthCheck creates MDR CRs as part of the supported MHC integration
(CVE-2026-133354 / RHSB-2026-022, the OLMv0 role-aggregation privilege
escalation). MDR has no admission webhook — the controller-side Gate is the
enforcement of record and the only enforcement layer — so the specs create
foreign-namespace CRs directly, exactly as a tenant with namespace edit can
on any cluster. The foreign-namespace check runs as a table with two
entries — a tenant namespace and an untrusted `openshift-*` namespace, the
latter catching a trusted prefix accidentally widened to all of
`openshift-*` — and two more specs cover the honored path, for four specs in
all. All four specs are **nondestructive by construction**: MDR
treats a CR's name as the node it targets, and every CR they create targets
the fake node `mdr-boundary-fake-node`, which the specs first prove does not
exist, so no build — fixed or pre-fix — can ever look up or delete a Machine.

## 3. Scope

- **In scope**:
  - A fail-fast check that the deployed build carries the boundary: the
    controller-manager deployment has the `DEPLOYMENT_NAMESPACE` env (the
    boundary's only trust source; a pre-boundary binary fails closed without
    it, a pre-boundary manifest never sets it). A wrong build fails `BeforeAll`
    with the expected PR head instead of confusing spec timeouts.
  - Controller-side enforcement against a foreign-namespace CR, in two
    namespace kinds (a table entry each): a tenant `mdr-namespace-boundary-*`
    namespace and an untrusted `openshift-mdr-boundary-*` namespace — the
    `openshift-*` entry catches a trusted prefix accidentally widened to all of
    `openshift-*`. For each, the Gate's `IgnoredUntrustedNamespace` warning
    event on the CR (the positive acknowledgement — MDR's manager is the only
    CR reader, so it is always observable, agent or not), and the CR never
    gaining a finalizer or status conditions, during both the acknowledgement
    wait and the observation window.
  - The honored path in the two non-default trusted namespaces, proving the
    boundary does not over-block: CRs in a generated
    `openshift-workload-availability-*` namespace and in
    `openshift-machine-api` are processed through to the deterministic
    `RemediationCannotStartNodeNotFound` terminal state
    (`Processing=False`/`Succeeded=False`) and emit no boundary event.
- **Out of scope**:
  - Admission enforcement: MDR has no admission webhook by design; the Gate is
    the only enforcement layer.
  - Real Machine deletion: the fake node ends the reconciler's node lookup
    before the Machine API is reached on every cluster, so no spec can delete
    a Machine on any build. The suite's destructive specs cover the supported
    remediation path end to end.
  - MHC-triggered remediation and Machine owner checks
    (`RemediationCannotStartNoControllerOwner`), covered by the condition
    specs in `tests/mdr-operator/tests/mdr_conditions.go`.
  - Terminating foreign-CR finalizer release (MDR holds no finalizers) and
    the startup Preflight report. Covered upstream by the envtest boundary
    suite in PR #233.
  - The SNR and SBR boundaries, covered by the sibling specs (pending merge) in
    `tests/snr-operator/tests/namespace_boundary.go` and
    `tests/sbr-operator/tests/namespace_boundary.go`
    ([rhwa-system-tests PR #165](https://github.com/openshift/rhwa-system-tests/pull/165)
    and [#167](https://github.com/openshift/rhwa-system-tests/pull/167)).

## 4. Environment

| Requirement  | Value |
| ------------ | ----- |
| Cluster      | OCP with MDR installed (OLM or manifests); any topology |
| Topology     | any; the machine API is never reached — the fake node ends the lookup first, so no spec depends on cluster size, worker roles or the machine API operator |
| Platform     | any |
| Storage      | none |
| Network      | connected or disconnected |
| Namespace    | `openshift-workload-availability` (`medik8sparams.OperatorNs`) |
| Destructive? | no — every CR targets the fake node `mdr-boundary-fake-node`; a pre-fix build that honors any of them can only reach the node-not-found error, which fails the assertions safely |

Environment variables:

```bash
export KUBECONFIG=/absolute/path/to/kubeconfig
export ECO_TEST_FEATURES=mdr-operator
export ECO_TEST_LABELS='operator:mdr && stability:candidate'
export WORKLOAD_IMAGE=registry.access.redhat.com/ubi9/ubi-minimal:latest
```

The four specs in this file are the only ones in the MDR suite labeled
`stability:candidate`, so `operator:mdr && stability:candidate` selects
exactly them and nothing else.

`WORKLOAD_IMAGE` is required by the suite-wide test bootstrap (the
`medik8sparams` package panics at load time if it is unset); these specs do not
start a workload pod or read the image.

## 5. Preconditions

1. The MDR controller-manager deployment is Ready.
2. The deployed build carries the trusted-namespace boundary: the deployment
   sets `DEPLOYMENT_NAMESPACE` (asserted in `BeforeAll`; a pre-#233 build fails
   fast with the expected PR head).
3. The fake node `mdr-boundary-fake-node` used by the specs does not exist in
   the cluster.
4. Namespaces leaked from a previous hard-killed run are swept before the
   suite starts. The sweep selects by the `test.medik8s.io/mdr-namespace-boundary`
   label this suite stamps on every namespace it creates
   (`mdr-namespace-boundary-*`, `openshift-mdr-boundary-*` and
   `openshift-workload-availability-boundary-*`), so it never deletes a
   namespace it does not own regardless of name.
5. The `openshift-machine-api` namespace exists or is created by the spec that
   needs it (it is a platform namespace and is never deleted).

## 6. Test steps

Shared setup (`BeforeAll`):

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 1 | `Verifying the MDR controller-manager deployment is ready` | The MDR deployment is Ready |
| 2 | `Verifying the deployed MDR build enforces the trusted-namespace boundary` | The deployment env contains `DEPLOYMENT_NAMESPACE`; otherwise `BeforeAll` fails with the expected PR head (#233, `7458dc70`) |
| 3 | `Sweeping leaked namespace-boundary namespaces from previous runs` | Any leftover generated namespace is deleted and waited for |

Spec 1 — `Verify the MDR controller ignores a foreign-namespace MachineDeletionRemediation`
(a `DescribeTable` that runs twice: `in a tenant namespace` and `in an untrusted openshift-* namespace`):

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 4 | `Verifying the fake target node name does not belong to a real cluster node` | No `Node` named `mdr-boundary-fake-node` exists; this safety check keeps the spec non-destructive on a pre-fix build |
| 5 | `Creating a foreign namespace` | A generated `mdr-namespace-boundary-*` or `openshift-mdr-boundary-*` namespace is created, one per table entry |
| 6 | `Creating a foreign-namespace MachineDeletionRemediation for the fake node` | The CR is persisted — MDR has no admission webhook, nothing denies the create, exactly like a tenant namespace on any cluster |
| 7 | `Waiting for the controller to report that the foreign CR is ignored` | An `IgnoredUntrustedNamespace` warning event appears on the CR; a finalizer or status condition found during the wait is a terminal failure (a pre-fix build processed the CR), not a retryable state |
| 8 | `Verifying the foreign CR is never processed` | For the full observation window (2 min) the CR gains no finalizer and no status conditions |
| 9 | `DeferCleanup` teardown | The controller-manager log lines mentioning the CR are dumped, the live CR YAML is dumped, and the CR is deleted and waited for |

Spec 2 — `Verify the MDR controller honors a MachineDeletionRemediation in a trusted platform prefix namespace`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 10 | `Verifying the fake target node name does not belong to a real cluster node` | No `Node` named `mdr-boundary-fake-node` exists |
| 11 | `Creating a namespace that matches the trusted openshift-workload-availability prefix` | A generated `openshift-workload-availability-boundary-*` namespace is created; the generated suffix cannot break the prefix match |
| 12 | `Creating a prefix-trusted MachineDeletionRemediation for the fake node` | The CR is persisted |
| 13 | `Waiting for the controller to process the CR through to the node lookup` | Processing=False and Succeeded=False, both with the `RemediationCannotStartNodeNotFound` reason — the Gate passed the CR to the reconciler and the fake node ended the lookup before the Machine API |
| 14 | `Verifying no boundary event is emitted for the trusted CR` | No `IgnoredUntrustedNamespace` event on the CR for the full no-event window (30s) |
| 15 | `DeferCleanup` teardown | Log lines and CR YAML dumped, CR deleted and waited for, namespace deleted and waited for |

Spec 3 — `Verify the MDR controller honors a MachineDeletionRemediation in openshift-machine-api`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 16 | `Verifying the fake target node name does not belong to a real cluster node` | No `Node` named `mdr-boundary-fake-node` exists |
| 17 | `Ensuring the openshift-machine-api namespace exists` | The namespace exists (created when missing on clusters without the machine API operator; never deleted — platform namespace) |
| 18 | `Removing a stale fixture CR from a previous hard-killed run` | A leftover `mdr-boundary-fake-node` CR in `openshift-machine-api` from a hard-killed run is deleted first — the sweep only covers generated namespaces, and the fixed-name create would fail with `AlreadyExists` |
| 19 | `Creating a MachineDeletionRemediation for the fake node in openshift-machine-api` | The CR is persisted in the MHC integration namespace |
| 20 | `Waiting for the controller to process the CR through to the node lookup` | Same terminal conditions as step 13 — the MHC integration namespace is trusted like a platform namespace |
| 21 | `Verifying no boundary event is emitted for the trusted CR` | No `IgnoredUntrustedNamespace` event for the full no-event window |
| 22 | `DeferCleanup` teardown | Log lines and CR YAML dumped, CR deleted and waited for; `openshift-machine-api` itself is left in place |

## 7. Pass criteria

- Four specs with `reportxml.ID("2453")` run and pass (the foreign check is a
  two-entry table: a tenant namespace and an untrusted `openshift-*` namespace).
- The `BeforeAll` build guard passes: the deployment sets
  `DEPLOYMENT_NAMESPACE`.
- Both foreign-namespace entries (tenant and untrusted `openshift-*`) prove
  that a foreign-namespace CR is ignored rather than honored:
  - `IgnoredUntrustedNamespace` is emitted as a warning event on the CR.
  - The CR never gains a finalizer or status conditions, during both the
    acknowledgement wait and the observation window.
- The two honored specs prove the boundary does not over-block:
  - CRs in a `openshift-workload-availability-*` namespace and in
    `openshift-machine-api` reach the deterministic
    `RemediationCannotStartNodeNotFound` terminal state.
  - Neither emits a boundary event.
- Cleanup finishes: the CRs and generated namespaces are gone;
  `openshift-machine-api` is left as it was.

## 8. Failure / known issues

- On a build without machine-deletion-remediation PR #233 the `BeforeAll`
  build guard fails fast with the expected PR head instead of per-spec
  timeouts: the deployment carries no `DEPLOYMENT_NAMESPACE` env.
- On a build without PR #233 the foreign spec fails because the
  foreign-namespace CR **is** processed: no `IgnoredUntrustedNamespace` event
  appears and the CR gains the `RemediationStarted` and then
  `RemediationCannotStartNodeNotFound` status conditions. This is not
  destructive — the CR targets the fake node, so there is no node to look up
  and no Machine to delete.
- On a build without PR #233 the two honored specs still pass (the reconciler
  processes every namespace), which is why the foreign spec — not the honored
  specs — is the regression signal.

Run all four only against the candidate build; the processed foreign CR is
the regression signal, not a flake. No failure mode can touch a real node or
Machine.

## 9. Cleanup

- Spec 1's `DeferCleanup`:
  1. dumps the controller-manager log lines mentioning the CR and the live CR
     YAML (evidence of how the controller reacted — emitted on failure only);
  2. deletes the foreign-namespace CR and waits until it is gone (MDR holds no
     finalizers, so no finalizer stripping is needed);
  3. deletes the generated namespace and waits until it is gone.
- Specs 2 and 3 follow the same shape; spec 3 deletes only the CR — the
  `openshift-machine-api` platform namespace is never deleted.
- Cleanup runs even when a spec fails midway. Missing resources are treated as
  already clean. Cleanup is registered before the first creation attempt, so
  a create that lands late is still removed.

## 10. Labels

The `Describe` carries:

```go
Label(labels.OperatorMDR, mdrparams.Label)
```

All four specs carry:

```go
Label(
    labels.TierResiliency,
    labels.DisruptionNonDestructive,
    labels.PlatformAny,
    labels.FrequencyNightly,
    labels.ComponentController,
    labels.StabilityCandidate,
)
```

## 11. Running it standalone

Run all four specs:

```bash
ginkgo -v --label-filter="operator:mdr && stability:candidate" \
    --focus="MDR Security - Namespace Boundary" ./tests/mdr-operator/...
```

Follow the run from a separate terminal (read-only). On Fedora Linux:

```bash
watch -n 5 -d "oc get mdr -A; \
    oc get events -A --field-selector reason=IgnoredUntrustedNamespace"
```

macOS has no `watch`; use a self-refreshing loop:

```bash
while true; do clear; \
    oc get mdr -A; \
    oc get events -A --field-selector reason=IgnoredUntrustedNamespace; \
    sleep 5; done
```

The first block lists every `MachineDeletionRemediation` and its conditions:
foreign-namespace CRs must stay condition-free; the trusted-namespace CRs must
reach `RemediationCannotStartNodeNotFound`. The second block lists the
`IgnoredUntrustedNamespace` events: one must appear for each foreign CR and none
for the trusted CRs.

## 12. Implementation sketch

Implemented in `tests/mdr-operator/tests/namespace_boundary.go`.

The three `It` blocks share a `BeforeAll` that verifies the MDR deployment is
Ready, guards the deployed build (the `DEPLOYMENT_NAMESPACE` env is the
boundary marker; MDR has no webhook whose existence could be a second marker),
and sweeps leaked generated namespaces from previous runs. Every spec first
proves the fake node `mdr-boundary-fake-node` does not exist, then creates a
`MachineDeletionRemediation` CR named after it — MDR resolves the remediation
target from the CR's name, so the fake name makes the honored path terminate
at `RemediationCannotStartNodeNotFound` on every cluster and nothing can reach
the Machine API.

The foreign spec creates the CR directly in a generated tenant namespace —
no admission bypass is needed because MDR has no webhook — waits for the
Gate's `IgnoredUntrustedNamespace` warning event while treating finalizer or
condition violations as terminal, and then watches the CR invariants with
`Consistently`. The two honored specs create the same CR in a generated
`openshift-workload-availability-boundary-*` namespace (the generated suffix
cannot break the prefix match) and in `openshift-machine-api` (created when
missing, never deleted), and assert the deterministic terminal conditions
through the suite's existing `verifyMDRConditionsByType` helper plus the
absence of a boundary event. Cleanup is registered before the first create
attempt, dumps the live CR YAML and the matching controller-manager pod-log
lines for the failure log, and waits for every generated object to be gone.

## 13. Documentation to update

- `tests/mdr-operator/README.md` — the four specs are in the suite catalog
  (section 12).
- `docs/README.md` — no change; this is an operator-specific test case.
