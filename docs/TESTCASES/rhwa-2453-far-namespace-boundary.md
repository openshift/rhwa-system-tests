# fence-agents-remediation 2453 — FAR honors `FenceAgentsRemediation` CRs only in trusted namespaces

## 1. Metadata

| Field                        | Value |
| ---------------------------- | ----- |
| Jira                         | [RHWA-2453](https://redhat.atlassian.net/browse/RHWA-2453) |
| `reportxml.ID`               | `2453` |
| Polarion (legacy) — OPTIONAL | None |
| Operators                    | FAR candidate build containing [fence-agents-remediation PR #263](https://github.com/medik8s/fence-agents-remediation/pull/263) |
| Suite                        | `tests/far-operator` |
| Spec file                    | `tests/far-operator/tests/namespace_boundary.go` |
| Author                       | mpryc |
| Status                       | implemented |

## 2. Summary

A `FenceAgentsRemediation` or `FenceAgentsRemediationTemplate` CR must only be
honored when it lives in a trusted namespace — the operator's own namespace
plus the `openshift-workload-availability` prefix (CVE-2026-133354 /
RHSB-2026-022, the OLMv0 role-aggregation privilege escalation). FAR executes
fence agents **in-process** against the target node's management interface,
and the template reconciler runs the fence-agent status validation against
sampled nodes, so a tenant-created CR is a node-fencing primitive. The
boundary-validating webhooks (failurePolicy=Fail, served through the OLM CSV)
reject foreign-namespace creates, and the controller-side Gates — the
enforcement of record — ignore any foreign-namespace CR that reaches storage
despite admission being bypassed or unavailable, for both CR kinds. All four
specs are **nondestructive by construction**, for two different reasons. The
three remediation specs: FAR resolves the remediation target from the CR's
name, and every remediation they create targets the fake node
`far-boundary-fake-node`, which the specs first prove does not exist, so the
honored flow deterministically ends at the `RemediationFinishedNodeNotFound`
terminal state before any fence agent can execute — on a fixed and on a
pre-fix build alike. The foreign-template spec: its
`FenceAgentsRemediationTemplate` carries no parameters or secrets, so the
fence-agent parameter map cannot be built for it — even a pre-fix reconciler
records a validation failure instead of executing the template's agent
against sampled nodes; the untouched-invariants assertion is the regression
signal, and the Gate is what must keep the status validation from running at
all.

## 3. Scope

- **In scope**:
  - A fail-fast check that the deployed build carries the boundary: the
    controller-manager deployment has the `DEPLOYMENT_NAMESPACE` env (the
    boundary's only trust source; a pre-boundary binary fails closed without
    it, a pre-boundary manifest never sets it) and both boundary-validating
    webhook entries exist (`vfenceagentsremediation.kb.io`,
    `vfenceagentsremediationtemplate.kb.io`). A wrong build fails `BeforeAll`
    with the expected PR head instead of confusing spec timeouts.
  - Admission rejection of a `FenceAgentsRemediation` CR created outside
    `openshift-workload-availability`, asserted through the
    rendering-independent parts of the denial (the denying webhook, the
    boundary message core, a trusted namespace being named, the rejected
    namespace).
  - Controller-side enforcement against a remediation CR that reaches storage
    while its validating webhook is temporarily scoped away from one generated
    test namespace: the foreign CR gaining no finalizer and no status
    conditions, during both the acknowledgement wait and the observation
    window, and the controller emitting the `IgnoredUntrustedNamespace`
    warning event.
  - Controller-side enforcement against a foreign
    `FenceAgentsRemediationTemplate` that bypasses its own validating
    webhook: the gate event and the untouched invariants — on a pre-fix build
    the template reconciler would run the fence-agent status validation, the
    in-process execution of the template's agent against sampled nodes.
  - The honored path in the trusted platform prefix, proving the boundary
    does not over-block: a remediation CR in a generated
    `openshift-workload-availability-*` namespace passes full admission
    (agent, parameter map and secret validation; the dummy credentials
    suffice because the agent binary check is the only platform-dependent
    part and `fence_aws` ships in the operator image on every platform) and
    is processed through to the deterministic
    `RemediationFinishedNodeNotFound` terminal state with no boundary event.
- **Out of scope**:
  - The mutating webhooks: the defaulters carry no trust, so scoping a
    validating entry away from the generated namespace exercises the whole
    enforcement story for the controller specs.
  - Real-node no-remediation assertions: the CR invariants prove the Gate ran
    before the reconciler's node lookup, so a real node can never be reached
    either; the destructive specs cover the supported fencing path end to
    end.
  - NHC-triggered remediation and the fence-agent executor, covered by the
    destructive and NHC interop suites.
  - Terminating foreign-CR finalizer release (the Gate releases only
    FAR-owned finalizers) and the startup Preflight report. Covered upstream
    by the envtest boundary suite in PR #263.
  - The SNR, SBR and MDR boundaries, covered by the sibling specs in
    `tests/snr-operator/tests/namespace_boundary.go`,
    `tests/sbr-operator/tests/namespace_boundary.go` and
    `tests/mdr-operator/tests/namespace_boundary.go`
    ([rhwa-system-tests PR #165](https://github.com/openshift/rhwa-system-tests/pull/165),
    [#167](https://github.com/openshift/rhwa-system-tests/pull/167) and
    [#169](https://github.com/openshift/rhwa-system-tests/pull/169)).

## 4. Environment

| Requirement  | Value |
| ------------ | ----- |
| Cluster      | OCP with FAR installed via OLM; any topology |
| Topology     | any; every remediation targets the fake node `far-boundary-fake-node`, so no spec depends on cluster size, worker roles or cloud platform |
| Platform     | any — the honored spec's fence agent is `fence_aws`, which ships as a binary in the operator image on every platform |
| Storage      | none |
| Network      | connected or disconnected |
| Namespace    | `openshift-workload-availability` (`medik8sparams.OperatorNs`) |
| Destructive? | no — the honored CR's node lookup fails before the in-process fence-agent executor is reached; the foreign CRs are ignored; no spec can fence a real node on any build |

Environment variables:

```bash
export KUBECONFIG=/absolute/path/to/kubeconfig
export ECO_TEST_FEATURES=far-operator
export ECO_TEST_LABELS='operator:far && stability:candidate'
export WORKLOAD_IMAGE=registry.access.redhat.com/ubi9/ubi-minimal:latest
```

The four specs in this file are the only ones in the FAR suite labeled
`stability:candidate`, so `operator:far && stability:candidate` selects
exactly them and nothing else. The webhook spec is `tier:acceptance` and the
three controller specs are `tier:resiliency`, so filtering on a single tier
narrows the selection; use the `stability:candidate` filter above to run all
four.

`WORKLOAD_IMAGE` is required by the suite-wide test bootstrap (the
`medik8sparams` package panics at load time if it is unset); these specs do not
start a workload pod or read the image.

## 5. Preconditions

1. The FAR controller-manager deployment is Ready.
2. The deployed build carries the trusted-namespace boundary: the deployment
   sets `DEPLOYMENT_NAMESPACE` and both boundary-validating webhooks exist
   (asserted in `BeforeAll`; a pre-#263 build fails fast with the expected PR
   head).
3. The fake node `far-boundary-fake-node` used by the specs does not exist in
   the cluster.
4. Namespaces leaked from a previous hard-killed run are swept before the
   suite starts. The namespace sweep is label-scoped: only namespaces
   carrying the suite label (`test.medik8s.io/far-namespace-boundary`) are
   deleted, so an unrelated namespace that happens to share the name prefix
   is never touched. The selector sweep removes stale `NotIn` exclusion
   terms that run left in the FAR validating webhook selectors - only terms
   whose every value matches a boundary namespace prefix are removed, so a
   legitimate exclusion of some other namespace is never touched either.

## 6. Test steps

Shared setup (`BeforeAll`):

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 1 | `Verifying the FAR controller-manager deployment is ready` | The FAR deployment is Ready |
| 2 | `Verifying the deployed FAR build enforces the trusted-namespace boundary` | The deployment env contains `DEPLOYMENT_NAMESPACE` and both boundary-validating webhook entries exist; otherwise `BeforeAll` fails with the expected PR head (#263, `52cec3cd`) |
| 3 | `Sweeping leaked namespace-boundary namespaces from previous runs` | Any leftover generated namespace is deleted and waited for |
| 4 | `Sweeping stale webhook exclusions from previous runs` | Any leaked `NotIn` exclusion term - every value matching a boundary namespace prefix - is stripped from both FAR validating webhook selectors; mixed or unrelated terms are untouched |

Spec 1 — `Verify the FAR webhook rejects a FenceAgentsRemediation outside the operator namespace`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 5 | `Verifying the fake target node name does not belong to a real cluster node` | No `Node` named `far-boundary-fake-node` exists; this safety check keeps the admission test non-destructive if the webhook unexpectedly fails open |
| 6 | `Creating a foreign namespace for the admission test` | A generated namespace is created |
| 7 | `Attempting to create a FenceAgentsRemediation in the foreign namespace` | The API server rejects the create; the denial names `vfenceagentsremediation.kb.io`, the boundary message core, a trusted namespace and the rejected namespace (asserted through rendering-independent substrings: the trusted-set rendering changed within medik8s/common#41's review lifetime) |
| 8 | `Verifying the rejected FenceAgentsRemediation was not persisted` | The CR remains NotFound for the rejection check window (30s — a webhook denial is synchronous) |

Spec 2 — `Verify the FAR controller ignores a foreign-namespace FenceAgentsRemediation`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 9 | `Verifying the fake target node name does not belong to a real cluster node` | No `Node` named `far-boundary-fake-node` exists; this safety check keeps the controller test non-destructive on a pre-fix build |
| 10 | `Creating a foreign namespace that bypasses the FAR admission` | A generated namespace is created |
| 11 | `Patching the FAR validating webhook to exclude only the generated namespace` | A `kubernetes.io/metadata.name NotIn` expression is appended to the `vfenceagentsremediation.kb.io` namespace selector, excluding only the generated namespace; the original selector is captured for restore. The mutating defaulters carry no trust and stay untouched |
| 12 | `Creating a foreign-namespace FenceAgentsRemediation for the fake node` | The CR is persisted because validation is bypassed; the create retries while any apiserver's admission cache still enforces the old selector (a boundary denial is retried, every other error is terminal) |
| 13 | `Waiting for the controller to report that the foreign CR is ignored` | An `IgnoredUntrustedNamespace` warning event appears on the CR; a finalizer or status condition found during the wait is a terminal failure (a pre-fix build processed the CR), while transient read failures are retried |
| 14 | `Verifying the foreign CR is never processed` | For the full observation window (2 min) the CR gains no finalizer and no status conditions |
| 15 | `DeferCleanup` teardown | The controller-manager log lines mentioning the CR are dumped (both replicas; only the leader reconciles), the live CR YAML is dumped, the CR is force-deleted with finalizer stripping, and the webhook selector is restored |

Spec 3 — `Verify the FAR controller ignores a foreign-namespace FenceAgentsRemediationTemplate`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 16 | `Creating a foreign namespace that bypasses the FAR admission` | A generated namespace is created |
| 17 | `Patching the FAR template validating webhook to exclude only the generated namespace` | Same surgical exclusion on `vfenceagentsremediationtemplate.kb.io` |
| 18 | `Creating a foreign-namespace FenceAgentsRemediationTemplate` | The template asks for one sampled node and maps a node parameter to a Secret the spec never creates, so a reconciler that runs past the Gate records a validation-failure condition but stops before executing the agent — the untouched-invariants assertion catches the condition, proving the Gate blocked the reconciler rather than the reconciler having no work to do |
| 19 | `Waiting for the controller to report that the foreign template is ignored` | An `IgnoredUntrustedNamespace` warning event appears on the template; status-validation conditions or finalizers found during the wait are terminal failures |
| 20 | `Verifying the foreign template is never processed` | For the full observation window the template gains no status conditions and no validation results |
| 21 | `DeferCleanup` teardown | Log lines, CR YAML, force-delete with finalizer stripping, webhook selector restore |

Spec 4 — `Verify the FAR controller honors a FenceAgentsRemediation in a trusted platform prefix namespace`:

| # | Step (`By` text) | Expected result |
| - | ---------------- | --------------- |
| 22 | `Verifying the fake target node name does not belong to a real cluster node` | No `Node` named `far-boundary-fake-node` exists |
| 23 | `Creating a namespace that matches the trusted openshift-workload-availability prefix` | A generated `openshift-workload-availability-boundary-*` namespace is created; the generated suffix cannot break the prefix match |
| 24 | `Creating a dummy credentials Secret beside the remediation` | The Secret `far-boundary-creds` with dummy values is created — admission's parameter-map validation reads it but never executes the agent |
| 25 | `Creating a prefix-trusted FenceAgentsRemediation for the fake node` | The CR (fence_aws, ResourceDeletion, the `--action` parameter, the `--plug` node template and the shared secret) passes full admission validation and is persisted |
| 26 | `Waiting for the controller to process the CR through to the node lookup` | A condition with reason `RemediationFinishedNodeNotFound` — the Gate passed the CR to the reconciler and the fake node ended the flow before the fence-agent executor |
| 27 | `Verifying no boundary event is emitted for the trusted CR` | No `IgnoredUntrustedNamespace` event on the CR for the full no-event window (30s) |
| 28 | `DeferCleanup` teardown | Log lines and CR YAML dumped, the CR and the dummy Secret deleted and waited for, the namespace deleted and waited for |

## 7. Pass criteria

- Four specs with `reportxml.ID("2453")` run and pass.
- The `BeforeAll` build guard passes: the deployment sets
  `DEPLOYMENT_NAMESPACE` and both boundary-validating webhooks exist.
- The webhook spec proves that a foreign-namespace create is rejected by the
  FAR validating webhook with the boundary message, that a trusted namespace
  and the rejected namespace are named in the denial, and that no CR is
  persisted.
- The two foreign controller specs prove that CRs which reach storage are
  ignored rather than honored:
  - `IgnoredUntrustedNamespace` is emitted as a warning event on each CR.
  - Neither the remediation nor the template ever gains a finalizer or status
    conditions, during both the acknowledgement wait and the observation
    window.
- The honored spec proves the boundary does not over-block the trusted
  prefix: the prefix-trusted remediation passes full admission and reaches
  the deterministic `RemediationFinishedNodeNotFound` terminal state with no
  boundary event.
- Cleanup finishes: the CRs, the dummy Secret and the generated namespaces
  are gone, and both validating webhook selectors are restored.

## 8. Failure / known issues

- On a build without fence-agents-remediation PR #263 the `BeforeAll` build
  guard fails fast with the expected PR head instead of per-spec timeouts:
  the deployment carries no `DEPLOYMENT_NAMESPACE` env and the OLM bundle
  serves no boundary-validating webhooks. No spec body runs at all on such a
  build — the bullets below are the signals a **human would observe if the
  guard were removed** and each spec ran against a pre-boundary controller;
  they describe what the assertions are watching for on a boundary build
  where the controller silently regresses, not outcomes a full suite run can
  produce:
  - The webhook spec would see the create **not** rejected — the CR persisted
    instead of returning the admission error. Not destructive: the CR targets
    the fake node `far-boundary-fake-node`, which does not exist.
  - The two foreign controller specs would see the foreign CRs **processed**:
    no `IgnoredUntrustedNamespace` event, the remediation gaining the
    operator's finalizer and status conditions, the template gaining the
    status-validation conditions. Not destructive either — the fake node ends
    the flow before any fence agent can execute.
  - The honored spec still passes on a boundary-regressed build (the
    reconciler processes every namespace), which is why the foreign specs —
    not the honored spec — are the regression signals.

Run all four only against the candidate build; the missing rejection and the
processed foreign CRs are the regression signals, not flakes. No failure mode
can fence a real node.

## 9. Cleanup

- Spec 1's `DeferCleanup` deletes its generated namespace and waits until it
  is gone.
- Specs 2 and 3's `DeferCleanup`:
  1. dumps the controller-manager log lines mentioning the CR (both replicas,
     leader-prefixed) and the live CR YAML (evidence of how the controller
     reacted — emitted on failure only);
  2. force-deletes the foreign CR, stripping a pre-fix controller's finalizer
     when present, retrying the delete inside the wait loop;
  3. restores the original validating webhook namespace selector, retrying
     transient failures within a bounded cleanup window - and the restore
     registration happens before the bypass PATCH is sent, so a PATCH whose
     response is lost still leaves the exclusion rolled back;
  4. deletes the generated namespace and waits until it is gone.
- Spec 4's `DeferCleanup` follows the same shape and also deletes the dummy
  credentials Secret.
- Cleanup runs even when a spec fails midway. Missing resources are treated as
  already clean. Cleanup is registered before the first creation attempt, so a
  create that lands during the admission-cache retry window is still removed.
- A run that is hard-killed before its cleanup leaks the generated namespace
  and the webhook exclusion; the next run's `BeforeAll` sweep removes both
  (the namespace deletion alone cannot remove the exclusion term).

## 10. Labels

The `Describe` carries:

```go
Label(labels.OperatorFAR, farparams.Label)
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

The three controller specs (remediation, template, honored) each carry:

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
ginkgo -v --label-filter="operator:far && stability:candidate" \
    --focus="FAR Security - Namespace Boundary" ./tests/far-operator/...
```

## 12. Implementation sketch

Implemented in `tests/far-operator/tests/namespace_boundary.go`.

The four `It` blocks share a `BeforeAll` that verifies the FAR deployment is
Ready, guards the deployed build (the `DEPLOYMENT_NAMESPACE` env plus both
boundary-validating webhook entries; the defaulters carry no trust, so the
validating entries are the webhook markers) and sweeps leaked generated
namespaces from previous runs. Every spec that creates a remediation first
proves the fake node `far-boundary-fake-node` does not exist — FAR resolves
the remediation target from the CR's name, so the fake name makes the honored
flow terminate at `RemediationFinishedNodeNotFound` on every cluster and
nothing can reach the in-process fence-agent executor.

The admission spec attempts a create in a generated foreign namespace and
asserts the rendering-independent parts of the denial. The two foreign
controller specs temporarily append a `kubernetes.io/metadata.name NotIn`
expression to one validating webhook's `namespaceSelector` so only the
generated namespace is excluded from admission, persist their CRs (retrying
only boundary denials while the apiserver's admission cache catches up), wait
for the Gate's warning event while treating finalizer or condition violations
as terminal and transient read failures as retryable, and then watch the CR
invariants with `Consistently`. The honored spec needs no bypass: it creates
a dummy credentials Secret plus a full-admission-valid remediation CR (the
fence agent is `fence_aws`, which ships as a binary in the operator image on
every platform; the shared parameters carry the `--plug` node template the
parameter-presence check demands; admission's parameter-map validation reads
the secret and renders the template without ever executing the agent) in a
generated `openshift-workload-availability-boundary-*` namespace and asserts
the deterministic terminal condition plus the absence of a boundary event.
Cleanup is registered before the first create attempt, dumps the live CR YAML
and the matching pod-log lines for the failure log, force-strips any pre-fix
finalizer, retries the delete inside its wait loop, and restores the webhook's
original selector. All specs assert only rendering-independent parts of the
boundary denial: the trusted-set rendering of `medik8s/common pkg/boundary`
changed during PR #41's review, so the exact string is deliberately not
pinned.

## 13. Documentation to update

- `tests/far-operator/README.md` — the four specs are in the suite catalog
  (section 26).
- `docs/README.md` — no change; this is an operator-specific test case.
