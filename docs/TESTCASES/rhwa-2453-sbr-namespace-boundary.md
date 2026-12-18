# storage-based-remediation 2453 — SBR honors `StorageBasedRemediation` CRs only in trusted namespaces

## 1. Metadata

| Field                        | Value |
| ---------------------------- | ----- |
| Jira                         | [RHWA-2453](https://redhat.atlassian.net/browse/RHWA-2453) |
| `reportxml.ID`               | `2453` |
| Polarion (legacy) — OPTIONAL | None |
| Operators                    | SBR candidate build containing [storage-based-remediation PR #235](https://github.com/medik8s/storage-based-remediation/pull/235) |
| Suite                        | `tests/sbr-operator` |
| Spec file                    | `tests/sbr-operator/tests/namespace_boundary.go` |
| Author                       | mpryc |
| Status                       | implemented |

## 2. Summary

A `StorageBasedRemediation` or `StorageBasedRemediationConfig` CR must only be
honored when it lives in a trusted namespace — the operator's own namespace
plus the `openshift-workload-availability` prefix (CVE-2026-133354 /
RHSB-2026-022, the OLMv0 role-aggregation privilege escalation). The
remediation admission webhook rejects foreign-namespace creates, and the
controller-side Gate — the enforcement of record — ignores any
foreign-namespace CR that reaches storage despite admission being bypassed or
unavailable. All three specs are **nondestructive by construction**: every
remediation CR they create targets a fake node that the specs first prove does
not exist, and the config CR carries an empty spec, so no build — fixed or
pre-fix — can remediate anything or mint a running agent.

## 3. Scope

- **In scope**:
  - A fail-fast check that the deployed build carries the boundary: the
    controller-manager deployment has the `DEPLOYMENT_NAMESPACE` env (the
    boundary's only trust source; pre-boundary builds neither set it nor fail
    without it) and the `vstoragebasedremediation.kb.io` webhook exists (the
    OLM bundle's only CSV webhook definition). A wrong build fails `BeforeAll`
    with the expected PR head instead of confusing spec timeouts.
  - Admission rejection of a `StorageBasedRemediation` CR created outside
    `openshift-workload-availability` by the `vstoragebasedremediation.kb.io`
    webhook served through the OLM CSV, asserted through the
    rendering-independent parts of the denial (the denying webhook, the
    boundary message, a trusted namespace being named, the rejected
    namespace).
  - Controller-side enforcement against a remediation CR that reaches storage
    while the webhook is temporarily scoped away from one generated test
    namespace: the foreign CR gaining no finalizer and no status conditions,
    during both the acknowledgement wait and the observation window, and the
    controller emitting the `IgnoredUntrustedNamespace` warning event — the
    positive acknowledgement, asserted wherever a running sbr-agent can emit
    it (the gated remediation reconciler lives in the agent, never in the
    manager).
  - Controller-side enforcement against a foreign
    `StorageBasedRemediationConfig` — the CVE's actual RBAC-minting primitive:
    the manager's Gate positively acknowledges ignoring it
    (`IgnoredUntrustedNamespace` on the config CR — observable on every
    cluster, agent or not) and no `sbr-agent` ServiceAccount, DaemonSet,
    ClusterRoleBinding or privileged-SCC binding is ever minted in the tenant
    namespace.
- **Out of scope**:
  - `StorageBasedRemediationConfig` admission: the config webhook
    (`vstoragebasedremediationconfig.kb.io`, `failurePolicy=Fail`) is served
    only by the development overlay, not by the production OLM bundle. The
    config spec detects the webhook and bypasses it only when it is actually
    deployed.
  - The agent's trusted-request self-fence search, covered upstream by the
    agent-level envtest in PR #235.
  - BlockPerNode CRs, which are gated by
    [storage-based-remediation PR #236](https://github.com/medik8s/storage-based-remediation/pull/236).
  - Terminating foreign-CR finalizer release (the Gate removes only SBR-owned
    finalizers) and the startup Preflight report. Covered upstream.
  - Real-node no-remediation assertions: the CR invariants prove the Gate ran
    before the reconciler's node lookup, so a real node can never be reached
    either; the operator's own e2e covers the honored path end to end.
  - The SNR-side boundary, covered by the sibling spec in
    `tests/snr-operator/tests/namespace_boundary.go`
    ([rhwa-system-tests PR #165](https://github.com/openshift/rhwa-system-tests/pull/165)),
    and the MDR-side boundary in
    `tests/mdr-operator/tests/namespace_boundary.go`.
  - A separate in-namespace positive-control remediation; the suite's
    remediation specs cover the supported path.

## 4. Environment

| Requirement  | Value |
| ------------ | ----- |
| Cluster      | OCP with SBR installed via OLM; any topology |
| Topology     | any; the remediation specs target the fake node `sbr-boundary-fake-node`, so none depends on cluster size, worker roles or storage; the config spec needs no agent |
| Platform     | any |
| Storage      | none created by the test; also safe on clusters with an existing `StorageBasedRemediationConfig` and ODF, because the fake node cannot be fenced by any build |
| Network      | connected or disconnected |
| Namespace    | `openshift-workload-availability` (`medik8sparams.OperatorNs`) |
| Destructive? | no — the remediation CRs target the fake node `sbr-boundary-fake-node` (a pre-fix build that honors one can only reach a `NodeNotFound` error, which fails the assertions safely), and the config CR's empty spec cannot schedule anything a pre-fix build mints |

Environment variables:

```bash
export KUBECONFIG=/absolute/path/to/kubeconfig
export ECO_TEST_FEATURES=sbr-operator
export ECO_TEST_LABELS='operator:sbr && stability:candidate'
export WORKLOAD_IMAGE=registry.access.redhat.com/ubi9/ubi-minimal:latest
```

The three specs in this file are the only ones in the SBR suite labeled
`stability:candidate`, so `operator:sbr && stability:candidate` selects exactly
them and nothing else. The webhook spec is `tier:acceptance` and the two
controller specs are `tier:resiliency`, so filtering on a single tier narrows
the selection; use the `stability:candidate` filter above to run all three.

`WORKLOAD_IMAGE` is required by the suite-wide test bootstrap (the
`medik8sparams` package panics at load time if it is unset); these specs do not
start a workload pod or read the image.

## 5. Preconditions

1. The SBR controller-manager deployment is Ready.
2. The deployed build carries the trusted-namespace boundary: the deployment
   sets `DEPLOYMENT_NAMESPACE` (asserted in `BeforeAll`; a pre-#235 build fails
   fast with the expected PR head).
3. The fake node `sbr-boundary-fake-node` used by the specs does not exist in
   the cluster.
4. Namespaces leaked from a previous hard-killed run are swept before the
   suite starts. The sweep is label-scoped: only namespaces carrying the
   suite label (`test.medik8s.io/sbr-namespace-boundary`) are deleted, so an
   unrelated namespace that happens to share the name prefix is never
   touched; a leaked webhook-selector exclusion that names a swept
   namespace is thereby inert.
5. A `ValidatingWebhookConfiguration` containing webhook
   `vstoragebasedremediation.kb.io` exists (OLM creates it from the CSV
   webhook definition; a pre-#235 build has no remediation webhook at all).

## 6. Test steps

Shared setup (`BeforeAll`):

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 1 | `Verifying the SBR controller-manager deployment is ready` | The SBR deployment is Ready |
| 2 | `Verifying the deployed SBR build enforces the trusted-namespace boundary` | The deployment env contains `DEPLOYMENT_NAMESPACE` and the `vstoragebasedremediation.kb.io` webhook exists; otherwise `BeforeAll` fails with the expected PR head (#235, `5327f137`) |
| 3 | `Sweeping leaked namespace-boundary namespaces from previous runs` | Any leftover namespace carrying the suite label is deleted and waited for; unrelated namespaces sharing the prefix are never touched |

Spec 1 — `Verify the SBR webhook rejects a StorageBasedRemediation outside the operator namespace`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 4 | `Verifying the fake target node name does not belong to a real cluster node` | No `Node` named `sbr-boundary-fake-node` exists; this safety check keeps the admission test non-destructive if the webhook unexpectedly fails open |
| 5 | `Creating a foreign namespace for the admission test` | A generated namespace is created |
| 6 | `Attempting to create a StorageBasedRemediation in the foreign namespace` | The API server rejects the create; the denial names `vstoragebasedremediation.kb.io`, the boundary message, a trusted namespace and the rejected namespace (asserted through rendering-independent substrings: the trusted-set rendering changed within medik8s/common#41's review lifetime) |
| 7 | `Verifying the rejected StorageBasedRemediation was not persisted` | The CR remains NotFound for the rejection check window (30s — a webhook denial is synchronous) |

Spec 2 — `Verify the SBR controller ignores a foreign-namespace StorageBasedRemediation`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 8 | `Verifying the fake target node name does not belong to a real cluster node` | No `Node` named `sbr-boundary-fake-node` exists; this safety check keeps the controller test non-destructive on a pre-fix build |
| 9 | `Creating a foreign namespace that bypasses the SBR webhook` | A generated namespace is created |
| 10 | `Patching the SBR webhook to exclude only the generated namespace` | A `kubernetes.io/metadata.name NotIn` expression is appended to the `vstoragebasedremediation.kb.io` namespace selector, excluding only the generated namespace; the original selector is captured for restore |
| 11 | `Creating a foreign-namespace StorageBasedRemediation for the fake node` | The CR is persisted because admission is bypassed; the create retries while any apiserver's admission cache still enforces the old selector (a boundary denial is retried, every other error is terminal), and the created CR is dumped to the Ginkgo log |
| 12 | `Checking whether a running sbr-agent can acknowledge the ignore` | Counts available sbr-agent pods cluster-wide; when none run (no `StorageBasedRemediationConfig`, or no shared storage) the spec skips only the event wait — the CR is ignored by absence, safe but silent, and the skip is logged |
| 13 | `Waiting for the agent's boundary gate to report that the foreign CR is ignored` (agent-bearing clusters) | An `IgnoredUntrustedNamespace` warning event appears on the CR; a finalizer or status condition found during the wait is a terminal failure (a pre-fix build processed the CR), not a retryable state |
| 14 | `Verifying the foreign CR is never processed` | For the full observation window the CR gains no finalizer and no status conditions |
| 15 | `DeferCleanup` teardown | The sbr-agent and controller-manager log lines mentioning the CR are dumped (the manager is expected to stay silent — it never watches remediation CRs), the live CR YAML is dumped, the CR is force-deleted, and the webhook selector is restored |

Spec 3 — `Verify the SBR controller ignores a foreign-namespace StorageBasedRemediationConfig`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 16 | `Creating a foreign namespace that bypasses the SBR admission webhooks` | A generated namespace is created |
| 17 | `Checking whether the SBR config webhook is deployed` | On OLM installs the config webhook is absent (the bundle serves only the remediation webhook): no bypass is needed. On dev-overlay installs the generated namespace is excluded from `vstoragebasedremediationconfig.kb.io` and the original selector is captured for restore |
| 18 | `Creating a foreign-namespace StorageBasedRemediationConfig` | The empty-spec CR named `sbr-boundary-fake-config` is persisted (boundary denials retried while the admission cache catches up, when the webhook is deployed at all) |
| 19 | `Waiting for the manager's boundary gate to report that the foreign config is ignored` | An `IgnoredUntrustedNamespace` warning event appears on the config CR — the manager-side gate, observable on every cluster; condition or finalizer violations are terminal |
| 20 | `Verifying the privileged agent footprint is never minted in the foreign namespace` | For the full observation window no `sbr-agent` ServiceAccount or DaemonSet exists in the namespace, and neither the `sbr-agent-<ns>-<config>` nor the `sbr-operator-sbr-agent-privileged-scc-<ns>` ClusterRoleBinding exists |
| 21 | `DeferCleanup` teardown | The controller-manager log lines mentioning the config are dumped, the live config YAML is dumped, the config is force-deleted, and any cluster-scoped agent RBAC a pre-fix build minted is removed |

## 7. Pass criteria

- Three specs with `reportxml.ID("2453")` run and pass.
- The `BeforeAll` build guard passes: the deployment sets
  `DEPLOYMENT_NAMESPACE` and the remediation webhook exists.
- The webhook spec proves that a foreign-namespace create is rejected by the
  remediation webhook with the boundary message, that a trusted namespace and
  the rejected namespace are named in the denial, and that no CR is persisted.
- The controller spec proves that a foreign-namespace CR which reaches storage
  is ignored rather than honored:
  - Where a sbr-agent runs, `IgnoredUntrustedNamespace` is emitted as a warning
    event; where none runs the event wait is skipped with a logged reason.
  - The foreign CR never gains a finalizer or status conditions, during both
    the acknowledgement wait and the observation window.
- The config spec proves the CVE's escalation primitive is closed:
  - The manager's gate emits `IgnoredUntrustedNamespace` on the foreign config
    (observable on every cluster, with or without a running agent).
  - No privileged agent footprint is ever minted in the tenant namespace.
- Cleanup finishes: the CRs and generated namespaces are gone, any agent RBAC
  a pre-fix build minted is removed, and the SBR webhook's original namespace
  selector is restored.

## 8. Failure / known issues

- On a build without storage-based-remediation PR #235 the `BeforeAll` build
  guard fails fast with the expected PR head instead of the per-spec timeouts:
  the deployment carries no `DEPLOYMENT_NAMESPACE` env and the OLM bundle
  serves no remediation webhook.
- On a build without PR #235 the webhook spec fails because the create is
  **not** rejected — the CR is persisted instead of returning the admission
  error. This is not destructive: the CR targets the fake node
  `sbr-boundary-fake-node`, which does not exist.
- On a build without PR #235 the controller spec fails because the
  foreign-namespace CR **is** honored: no `IgnoredUntrustedNamespace` event
  appears (where an agent can emit it) and the CR gains the operator's
  finalizer and `NodeNotFound` status conditions. This is not destructive
  either — the CR targets the fake node, so there is no node to remediate and
  no agent to fence.
- On a build without PR #235 the config spec fails loudly: the foreign config
  is processed, the manager's acknowledgement never appears, and the agent
  footprint (ServiceAccount, DaemonSet, ClusterRoleBindings) is minted in the
  tenant namespace. The CRB names are deterministic, so cleanup still removes
  them.

Run all three only against the candidate build; the missing rejection, the
processed CR and the minted footprint are the regression signals, not flakes.
No failure mode can touch a real node.

## 9. Cleanup

- The webhook spec's `DeferCleanup` deletes its generated namespace and waits
  until it is gone.
- The controller spec's `DeferCleanup`:
  1. dumps the sbr-agent pod log lines mentioning the CR (when agents run) and
     the controller-manager log lines (expected silent — the manager never
     watches remediation CRs);
  2. dumps the live foreign-namespace CR as YAML to the Ginkgo log (evidence
     of how the controller reacted — emitted on failure only);
  3. force-deletes the foreign-namespace `StorageBasedRemediation` (stripping a
     pre-fix controller's finalizer when present) and waits until it is gone;
  4. restores the original SBR webhook namespace selector;
  5. deletes the generated namespace and waits until it is gone.
- The config spec's `DeferCleanup`:
  1. dumps the controller-manager log lines mentioning the config and the live
     config YAML;
  2. force-deletes the foreign-namespace `StorageBasedRemediationConfig`;
  3. removes the cluster-scoped agent RBAC a pre-fix build may have minted
     (after the config is gone the controller cannot recreate it);
  4. restores the config webhook selector when it was bypassed;
  5. deletes the generated namespace and waits until it is gone.
- Cleanup runs even when a spec fails midway. Missing resources are treated as
  already clean. Cleanup is registered before the first creation attempt, so a
  create that lands during the admission-cache retry window is still removed.

## 10. Labels

The `Describe` carries:

```go
Label(labels.OperatorSBR, sbrparams.Label)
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

The two controller specs (remediation and config) each carry:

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

Run all three specs:

```bash
ginkgo -v --label-filter="operator:sbr && stability:candidate" \
    --focus="SBR Security - Namespace Boundary" ./tests/sbr-operator/...
```

## 12. Implementation sketch

Implemented in `tests/sbr-operator/tests/namespace_boundary.go`.

The three `It` blocks share a `BeforeAll` that verifies the SBR deployment is
Ready, guards the deployed build (the `DEPLOYMENT_NAMESPACE` env and the
remediation webhook are boundary-build markers; the config webhook is
deliberately optional — the OLM bundle serves only the remediation webhook
through the CSV) and sweeps leaked suite-labeled namespaces from
previous runs.

The admission spec attempts to create a `StorageBasedRemediation` named after
a fake node in a generated foreign namespace; the CR name is the target node
name and the spec is intentionally empty, matching `buildSBR`. The controller
spec re-verifies the fake node is absent, temporarily appends a
`kubernetes.io/metadata.name NotIn` expression to the
`vstoragebasedremediation.kb.io` webhook's `namespaceSelector` so only the
generated namespace is excluded from admission, persists a foreign-namespace
CR (retrying only boundary denials while the apiserver's admission cache
catches up), and then asserts the CR invariants with `Consistently`. The
positive acknowledgement — the gate's `IgnoredUntrustedNamespace` warning
event — is asserted only where a running sbr-agent can emit it: the gated
remediation reconciler lives in the agent DaemonSet, never in the manager, so
on agent-less clusters the event wait is skipped with a logged reason while
the negative invariants always run. The config spec needs no agent and no
bypass on OLM installs: it creates an empty-spec
`StorageBasedRemediationConfig` in the generated namespace, waits for the
manager-side gate event, and watches that the privileged agent footprint is
never minted. Cleanup is registered before the first create attempt, dumps the
live CR YAML and the matching pod-log lines for the failure log, force-strips
any pre-fix finalizer, removes cluster-scoped agent RBAC a pre-fix build
minted, and restores the webhook's original selector. All specs assert only
rendering-independent parts of the boundary denial: the trusted-set rendering
of `medik8s/common pkg/boundary` changed during PR #41's review, so the exact
string is deliberately not pinned.

## 13. Documentation to update

- `tests/sbr-operator/README.md` — the three specs are in the suite catalog
  (section 26).
- `tools/watch/README.md` — no change; `medik8s-webhook-logs.sh` already lists
  `sbr` and `sbr-watch.sh` is reused unchanged (it already lists remediation
  CRs across all namespaces).
- `docs/README.md` — no change; this is an operator-specific test case.
