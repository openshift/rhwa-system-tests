# NHC Operator Post-Deployment Tests

## Standalone operator upgrade through FBC (OpenShift 5.0)

The common six-operator input contract is documented in
[`../../docs/fbc-upgrades.md`](../../docs/fbc-upgrades.md).

The `tier:upgrade-operator` scenario installs GA NHC and SNR from the
cluster's built-in `redhat-operators` catalog. It then creates a test-owned
CatalogSource from the supplied file-based catalog image and switches the
existing NHC Subscription to that catalog. The test requires OLM to install a
new CSV with the exact expected version and controller image, while preserving
and freshly reconciling the existing NodeHealthCheck configuration.

This path does not use a candidate bundle or `operator-sdk bundle-upgrade`.
Provide a pullable FBC image containing a valid upgrade edge from the installed
GA version to the expected candidate:

```bash
: "${KUBECONFIG:?}" "${NHC_FBC_CATALOG_IMAGE:?}"
: "${NHC_FBC_CANDIDATE_VERSION:?}" "${NHC_FBC_CANDIDATE_IMAGE:?}"
export ECO_TEST_FEATURES=nhc-operator
export ECO_TEST_LABELS='tier:upgrade-operator'
export WORKLOAD_IMAGE=unused-by-nhc-fbc-upgrade
make run-tests
```

`NHC_FBC_IDMS_PATH` is optional for source-built catalogs whose image
references are directly pullable. Downstream catalogs supply it when registry
mirroring is required. Cleanup is enabled by default. For debugging only, set
`NHC_FBC_SKIP_CLEANUP=true` to preserve resources. The next run rejects
leftovers, so remove them manually before rerunning.

## OpenShift 4.22 to 5.0 cluster-upgrade scenario

`tier:upgrade-cluster` is a separate destructive scenario. It installs released
NHC and SNR from the OpenShift 4.22 `redhat-operators` catalog, records the NHC
CSV and controller image, performs the real OpenShift update to the supplied 5.0
release payload, requires the same NHC CSV and image afterward, and completes a
real NHC/SNR node-remediation cycle. The test owns its setup and does not require
another Ginkgo spec or a hand-installed SNR prerequisite.

Select only this scenario with:

```bash
export KUBECONFIG=/absolute/path/to/the/disposable-4.22-cluster-kubeconfig
export ECO_TEST_FEATURES=nhc-operator
export ECO_TEST_LABELS='tier:upgrade-cluster'
export MEDIK8S_OPERATOR_PACKAGE=node-healthcheck-operator
export OPENSHIFT_UPGRADE_RELEASE_IMAGE_OVERRIDE='the-approved-5.0-release-payload-pullspec'
export MEDIK8S_SKIP_DOWNSTREAM_OPERATOR_UPGRADE=true
export ECO_SSH_KEY_PATH=/absolute/path/to/the-cluster-private-key
make run-tests
```

This invocation does not simulate the update: the test changes the cluster's
`ClusterVersion` desired payload and waits for the update to finish healthy. It
requires a disposable multi-node 4.22 cluster and reboots one worker during the
functional check. If SSH is unavailable, set
`MEDIK8S_KUBELET_STOP_OCDEBUG=true`; automatic SNR recovery still performs the
reboot, but SSH provides the safer failure-recovery path.

`MEDIK8S_SKIP_DOWNSTREAM_OPERATOR_UPGRADE=true` stops only after the complete
4.22-to-5.0 survival and remediation checkpoint. Omit it only when the real
downstream catalog, its IDMS files in `SHARED_DIR`, and `medik8s-catalog`
CatalogSource are present; the remaining steps then switch the Subscription,
require the downstream operator upgrade, and repeat remediation. A source-bundle
upgrade result and a downstream-catalog result must be reported separately.

For a directly pullable public catalog, set
`MEDIK8S_SKIP_UPGRADE_IDMS=true` and provide the exact
`NHC_UPGRADE_CANDIDATE_NHC_VERSION` and `NHC_UPGRADE_CANDIDATE_NHC_IMAGE`. The test
still switches the existing Subscription to `medik8s-catalog`, requires the
exact candidate CSV and controller image, and repeats remediation; it only
skips the IDMS and MachineConfigPool rollout that public image references do
not need.

For a candidate source PR, unset `MEDIK8S_SKIP_DOWNSTREAM_OPERATOR_UPGRADE` and
provide the digest-pinned bundle, operator, and catalog images using
`NHC_UPGRADE_CANDIDATE_NHC_{BUNDLE,IMAGE,CATALOG}`, plus the exact candidate
version. Supplying the catalog image automatically selects this path; no
separate mode flag is needed. After the real 4.22-to-5.0 update and released-NHC remediation
checkpoint, the scenario creates its own `nhc-upgrade-candidate` CatalogSource,
switches the surviving Subscription to that catalog, requires the new CSV and
exact PR-built controller image, and repeats remediation. Cleanup deletes that
test-owned catalog; it never runs operator-sdk cleanup against the built-in Red
Hat catalog.

Automated tests validating the Node Health Check (NHC) operator
deployment, OLM metadata, and security posture.

## Prerequisites

- OpenShift cluster with NHC operator installed via OLM
- `KUBECONFIG` set with cluster-admin access
- NHC installed in `openshift-workload-availability` namespace
- Minimum tested version: NHC v0.12.0 (RHWA 4.22 GA baseline)

## Running

```bash
ginkgo --label-filter="nhc && !tier:upgrade-operator && !tier:fresh-install && !tier:upgrade-cluster" ./tests/nhc-operator/...
```

Or via the test runner:

```bash
export KUBECONFIG=/path/to/kubeconfig
export ECO_TEST_FEATURES="nhc-operator"
export ECO_TEST_LABELS='!tier:upgrade-operator && !tier:fresh-install && !tier:upgrade-cluster'
make run-tests
```

## Tests

### 1. Verify NHC Resources Are Installed and Running ([OCP-89629](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-89629))

Validates that the NodeHealthCheck CRD is registered and listable, and
that NHC controller-manager pods are in Running state with all
containers ready.

- **Operators**: NHC v0.12.0+
- **Cluster**: Any topology (MNO or SNO)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc" --focus="resources are installed" ./tests/nhc-operator/...`
- **Pass criteria**: NodeHealthCheck API is listable; all controller-manager pods are Running with all containers ready

### 2. Verify NHC CSV Annotations ([OCP-89630](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-89630))

Validates that the active NHC ClusterServiceVersion (in Succeeded phase)
has required OLM annotations: valid-subscription, support contact,
repository URL, and at least one maintainer.

- **Operators**: NHC v0.12.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc" --focus="CSV annotations" ./tests/nhc-operator/...`
- **Pass criteria**: All required annotations present, maintainers list non-empty

### 3. Verify NHC CSV Metadata ([OCP-89631](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-89631))

Validates that infrastructure feature annotations (disconnected, fips-compliant,
proxy-aware, etc.) match expected values, the `replaces` field references
the previous NHC version when present, and controller replicas match the
expected count on multi-node clusters. Skips replica validation on SNO.

- **Operators**: NHC v0.12.0+
- **Cluster**: Multi-node for replica check (skips replica validation on SNO)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc" --focus="CSV metadata" ./tests/nhc-operator/...`
- **Pass criteria**: All infrastructure annotations match expected values, suggested-namespace correct, replaces field contains "node-healthcheck-operator" when set, 2 ready replicas on MNO

### 4. Verify NHC Container Runs as Non-Root User ([OCP-89632](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-89632))

Validates that the NHC manager container enforces a restricted security
context: runAsNonRoot at pod level, runAsUser is not UID 0 when set,
allowPrivilegeEscalation=false, capabilities.drop=ALL,
readOnlyRootFilesystem=true, and seccompProfile=RuntimeDefault (at
container or pod level). Only checks the `manager` container.

- **Operators**: NHC v0.12.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc" --focus="runs as non-root" ./tests/nhc-operator/...`
- **Pass criteria**: Pod runAsNonRoot=true; expected manager container exists; manager container runAsUser != 0; allowPrivilegeEscalation=false; readOnlyRootFilesystem=true; capabilities.drop=[ALL]; seccomp profile RuntimeDefault

### 5. Verify NHC Console Plugin Container Has readOnlyRootFilesystem Enabled ([RHWA-1943](https://issues.redhat.com/browse/RHWA-1943))

Validates that the NHC console plugin pod (`node-remediation-console-plugin`)
starts and remains Running with `readOnlyRootFilesystem: true` set in the container
securityContext. Before RHWA-527, the pod entered CrashLoopBackOff because startup
scripts wrote to the root filesystem. The test skips gracefully when the console
plugin is not deployed (it is optional).

- **Operators**: NHC v5.8.0+
- **Cluster**: Any topology, OCP only (console plugin is OCP-specific)
- **Storage**: none
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nhc && tier:smoke" --focus="readOnlyRootFilesystem" ./tests/nhc-operator/...`
- **Pass criteria**: Console plugin pod Running; container `node-remediation-console-plugin` has `SecurityContext.ReadOnlyRootFilesystem=true`

## Non-Destructive Tests -- Negative Validation and Webhook Rejection

Tests that verify NHC webhook rejection of invalid CRs and controller
behavior with misconfigured remediation templates. No node disruption --
all tests are pure API-level. NHC works with any operator that provides
a remediation template CRD; the template management test uses SNR and a
dummy TestRemediation CRD.

### Prerequisites (Negative Validation)

- NHC operator installed
- SNR operator installed (for template namespace tests)
- `KUBECONFIG` set with cluster-admin access

### 5. Duplicate NHC Name Rejection ([OCP-53769](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-53769))

Creates an NHC CR, then attempts to create another with the same name.
Verifies the API server rejects the duplicate with AlreadyExists error
and only one CR with that name exists.

- **Operators**: NHC v0.12.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:nondestructive" --focus="duplicate NHC name" ./tests/nhc-operator/...`
- **Pass criteria**: First NHC created successfully, second NHC rejected with AlreadyExists, listing shows exactly one CR with that name

### 6. Invalid Values Rejection ([OCP-51626](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-51626))

Attempts to create NHC CRs with invalid field values: negative numbers
(minHealthy: "-30%", duration: "-30s") and arbitrary strings
(minHealthy: "string", duration: "string"). Verifies the webhook rejects
both and no CR is created.

- **Operators**: NHC v0.12.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:nondestructive" --focus="invalid values" ./tests/nhc-operator/...`
- **Pass criteria**: Negative-value creation rejected with spec.minHealthy and spec.unhealthyConditions errors, string-value creation rejected with same errors, CR does not exist after either attempt

### 7. Empty Selector Rejection ([OCP-61591](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-61591))

Attempts to create an NHC CR with an empty matchExpressions selector.
Verifies the webhook rejects with "Selector is mandatory" and no CR is
created.

- **Operators**: NHC v0.12.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:nondestructive" --focus="empty selector" ./tests/nhc-operator/...`
- **Pass criteria**: Creation rejected with "Selector is mandatory", CR does not exist

### 8. Non-Existent Remediation Template ([OCP-51625](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-51625))

Creates NHC CRs with remediation templates that do not exist: first with
a wrong template name in the SNR API group, then with a completely
non-existent API group (poison-pill). Verifies both enter Disabled phase
with RemediationTemplateNotFound reason.

- **Operators**: NHC v0.12.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:nondestructive" --focus="non-existent remediation template" ./tests/nhc-operator/...`
- **Pass criteria**: NHC with wrong SNR template name reaches phase=Disabled with reason containing "RemediationTemplateNotFound"; NHC with poison-pill API group reaches same Disabled state

### 9. Missing Template Namespace ([OCP-71184](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-71184))

Tests NHC behavior when the remediationTemplate reference omits the
namespace field. Part 1: namespaced SNRT without namespace -- NHC goes
Disabled; add namespace via patch -- NHC goes Enabled; remove namespace
-- NHC returns to Disabled. Part 2: cluster-scoped TestRemediation
template without namespace -- NHC is Enabled (namespace not needed for
cluster-scoped CRDs). Waits for SNR's default template before testing namespace
changes so template creation is a checked prerequisite.

- **Operators**: NHC v0.12.0+, SNR (Part 1)
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:nondestructive" --focus="missing template namespace" ./tests/nhc-operator/...`
- **Pass criteria**: Part 1: NHC Disabled with RemediationTemplateNotFound when namespace missing, Enabled after namespace added, Disabled again after namespace removed with same reason; Part 2: NHC Enabled with cluster-scoped TestRemediationTemplate (TRT) and no namespace

## Non-Destructive Tests -- Template Watch

Tests that verify NHC watches remediation template lifecycle. Deleting a
template causes NHC to transition to Disabled; re-creating it causes NHC
to return to Enabled. Requires SNR operator for the SNRT template.

### 10. NHC Watches Template Deletion and Re-Creation ([OCP-71185](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-71185))

Creates an SNRT (SelfNodeRemediationTemplate) and an NHC pointing to it.
Verifies NHC is Enabled, then deletes the SNRT and verifies NHC transitions
to Disabled with RemediationTemplateNotFound. Re-creates the SNRT and
verifies NHC returns to Enabled.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:nondestructive" --focus="watches template deletion" ./tests/nhc-operator/...`
- **Pass criteria**: NHC Enabled with SNRT present, NHC Disabled with RemediationTemplateNotFound after SNRT deletion, NHC Enabled again after SNRT re-creation

## Destructive Tests -- Custom Remediation Template

Tests that verify NHC triggers remediation with a custom TestRemediation
template (not SNR). Creates dummy CRDs and RBAC, stops kubelet, and
verifies the full remediation lifecycle with status field tracking.

### Prerequisites (Custom Remediation)

- NHC operator installed
- SSH access to worker nodes (2+ Ready workers)
- `KUBECONFIG` set with cluster-admin access

### 11. NHC Custom Remediation Template ([OCP-61976](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-61976))

Creates TestRemediation CRDs, RBAC, and an NHC using a TestRemediationTemplate (TRT) as the remediator.
Verifies pre-remediation status (healthyNodes=N, observedNodes=N, Enabled).
Stops kubelet, verifies during-remediation status (healthyNodes=N-1,
observedNodes=N, Remediating), confirms TestRemediation CR created. Starts
kubelet, verifies post-recovery status and TestRemediation CR cleanup.

- **Operators**: NHC v0.12.0+
- **Cluster**: Multi-node (2+ workers), SSH access to worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="custom TestRemediationTemplate" ./tests/nhc-operator/...`
- **Pass criteria**: Pre-remediation healthyNodes=N and observedNodes=N with Enabled phase, Remediating after kubelet stop with healthyNodes=N-1, TestRemediation CR created for target node, kubelet starts and node returns to Ready, post-recovery healthyNodes=N and observedNodes=N with Enabled phase, TestRemediation CR deleted

## Destructive Tests -- Status Field Tracking

Tests that verify NHC status.phase and status.reason transitions through
the full remediation lifecycle: Enabled -> Remediating -> Enabled.

### Prerequisites (Status Field)

- NHC and SNR operators installed
- SSH access to worker nodes (2+ Ready workers)
- `KUBECONFIG` set with cluster-admin access

### 12. Status Phase and Reason Transitions ([OCP-53093](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-53093))

Creates an NHC CR for workers and verifies pre-remediation status
(phase=Enabled, reason="no ongoing remediation"). Stops kubelet via SSH
to trigger SNR remediation. Verifies during-remediation status
(phase=Remediating, reason contains "remediating"). Waits for SNR to
reboot the node. Verifies post-recovery status returns to Enabled with
original reason.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (2+ workers), SSH access to worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="status phase and reason transitions" ./tests/nhc-operator/...`
- **Pass criteria**: Pre-remediation phase=Enabled with reason "no ongoing remediation", phase=Remediating with reason containing "remediating" after kubelet stop, SNR remediation completes (node reboots), phase=Enabled with reason "no ongoing remediation" after recovery

## Destructive Tests -- Zero Healthy Nodes

Tests that verify NHC status field tracking when all monitored nodes are
unhealthy. Stops kubelet to trigger remediation and validates the
healthyNodes counter drops to zero while observedNodes remains stable.

### Prerequisites (Zero Healthy Nodes)

- NHC and SNR operators installed
- SSH access to worker nodes
- `KUBECONFIG` set with cluster-admin access

### 13. Zero Healthy Nodes During Remediation ([OCP-56599](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-56599))

Creates an NHC CR targeting a single worker node (hostname selector,
minHealthy=0). Verifies healthyNodes=1 and observedNodes=1 before
remediation. Stops kubelet via SSH to trigger SNR remediation. Verifies
healthyNodes drops to 0 while observedNodes remains 1. Waits for SNR to
reboot the node and NHC to return to Enabled. Verifies healthyNodes and
observedNodes return to 1 after recovery.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (1+ worker), SSH access to worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="healthyNodes drops to zero" ./tests/nhc-operator/...`
- **Pass criteria**: Pre-remediation healthyNodes=1 and observedNodes=1, NHC enters Remediating after kubelet stop, healthyNodes=0 during remediation, observedNodes=1 throughout, SNR remediation completes (node reboots), NHC returns to Enabled, post-recovery healthyNodes=1 and observedNodes=1

## Destructive Tests -- Remediation Trigger and CR Lifecycle

Tests that stop kubelet on worker nodes and verify NHC behavior during
active remediation: selector editing, CR deletion blocking, multi-CR
coordination, and legacy CR name handling. NHC works with any operator
that provides a remediation template CRD; these tests use SNR as the
remediator.

### Prerequisites (Remediation Trigger)

- NHC and SNR operators installed (SNR is used as the remediator in these tests)
- At least 2 Ready worker nodes
- `KUBECONFIG` set with cluster-admin access

### 14. NHC Selector Editing ([OCP-56938](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-56938))

Edits the NHC selector to a non-existent key and verifies observed nodes
drops to 0 without crashing the NHC controller. Waits for SNR's default template
before creating the NHC. Also verifies webhook rejects invalid selector operator
values and empty selectors.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (2+ workers)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:nondestructive" --focus="selector is edited" ./tests/nhc-operator/...`
- **Pass criteria**: Observed nodes drops to 0, NHC remains Enabled, invalid operator value rejected ("is not a valid"), empty selector rejected ("Selector is mandatory"), NHC state unchanged after rejected edits

### 15. NHC Editing and Deletion Blocked During Remediation ([OCP-56600](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-56600))

Stops kubelet via SSH to trigger remediation, then verifies non-selector
fields (minHealthy, unhealthyConditions) remain editable, while NHC
webhook blocks selector editing and CR deletion during active remediation.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (2+ workers), SSH access to worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="selector editing and deletion" ./tests/nhc-operator/...`
- **Pass criteria**: minHealthy and unhealthyConditions edit succeeds during remediation, selector edit rejected ("selector update prohibited due to running remediation"), CR deletion rejected ("deletion prohibited due to running remediation"), NHC CR still exists and Remediating after delete attempt, SNR remediation completes, node recovers, NHC returns to Enabled

### 16. Old Default NHC CR Name ([OCP-69711](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-69711))

Creates NHC CRs with the legacy name "nhc-worker-default" and a
control-plane NHC, stops kubelet on a worker and on the control-plane
node hosting the active NHC controller, and verifies the NHC controller
fails over to another node and both remediations complete.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (2+ workers), SSH access to worker and control-plane nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="old default NHC CR" ./tests/nhc-operator/...`
- **Pass criteria**: SNR CR created for worker (NHC triggered via legacy CR), NHC controller restarts on another node (2 ready replicas), both worker and control-plane nodes recover to Ready, control-plane NHC returns to Enabled, NHC deployment remains Ready

### 17. Only One NHC CR Remediates at a Time ([OCP-66814](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-66814))

Creates two NHC CRs with different remediators (SNR at 30s, TestRemediation
at 10s), stops kubelet via SSH, and verifies only the shorter-duration
TestRemediation NHC creates a remediation CR. The SNR NHC must NOT create
an SNR CR while the node is already being remediated.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (2+ workers), SSH access to worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="one CR at a time" ./tests/nhc-operator/...`
- **Pass criteria**: TestRemediation CR created for target node, SNR CR NOT created (Consistently), TestRemediation NHC returns to Enabled after kubelet restart, target node recovers to Ready

### 18. Non-Remediating NHC CR Deletion During Active Remediation ([OCP-71171](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-71171))

Creates two SNR-based NHC CRs with different unhealthy durations (10s and
11s). The faster NHC triggers SNR remediation first. Verifies the slower
NHC did NOT enter Remediating, then deletes it -- the deletion must succeed.
SNR reboots the node for automatic recovery.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (2+ workers), SSH access to worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="non-remediating NHC" ./tests/nhc-operator/...`
- **Pass criteria**: Second NHC phase is not Remediating, Delete() succeeds (asserted), first NHC returns to Enabled after SNR remediation, node recovers

## Destructive Tests -- Escalation Functional E2E

Tests that verify NHC escalatingRemediations behavior end-to-end: escalation when first remediator times out, no escalation when first remediator succeeds, and escalation after SNR timeout. Uses SSH to disable kubelet persistently (survives reboot) or stop kubelet (recoverable after reboot).

### Prerequisites (Escalation E2E)

- NHC and SNR operators installed
- At least 2 Ready worker nodes
- SSH access to worker nodes
- `KUBECONFIG` set with cluster-admin access

### 19. Escalation from TestRemediation to SNR ([OCP-60857](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-60857))

Creates NHC with two-step escalation: TestRemediation (order=0, timeout=60s) then SNR (order=1, timeout=180s). Stops kubelet via SSH. Verifies TestRemediation CR appears first, SNR CR does not exist yet, then after TestRemediation timeout SNR CR appears (both coexist). SNR reboots the node and kubelet auto-starts, after which NHC returns to Enabled and cleans up both CRs.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (2+ workers), SSH access to worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="Escalates from TestRemediation to SNR" ./tests/nhc-operator/...`
- **Pass criteria**: TestRemediation CR created first, SNR CR created after timeout, both CRs coexist, node rebooted, kubelet re-enabled, NHC returns to Enabled, both CRs cleaned up

### 20. No Escalation When First Remediator Restores Health ([OCP-60858](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-60858))

Creates NHC with SNR first and TestRemediation second. Stops kubelet, verifies SNR reboots the node and kubelet auto-restarts, and verifies TestRemediation CR is never created.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (2+ workers), SSH access to worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="Does not escalate" ./tests/nhc-operator/...`
- **Pass criteria**: SNR reboots the node, node becomes Ready, TestRemediation CR never created, NHC returns to Enabled

### 21. Escalation After SNR Timeout ([OCP-66806](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-66806))

Creates NHC with SNR first and TestRemediation second. Disables kubelet persistently via SSH, verifies SNR reboots the node but it remains unhealthy, and verifies NHC escalates to TestRemediation after the SNR timeout.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (2+ workers), SSH access to worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="Escalates after SNR timeout" ./tests/nhc-operator/...`
- **Pass criteria**: SNR CR and TestRemediation CR coexist after escalation, kubelet re-enabled, NHC returns to Enabled, both CRs cleaned up

### 22. Escalation Order Field Validation ([OCP-60863](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-60863))

Exercises webhook validation of the `order` field in escalatingRemediations.
Rejection cases: creating NHC CRs with a missing order field and with
duplicate order values -- verifies the webhook rejects both and the CRs are
not persisted. Acceptance case: creating an NHC CR with very large order
values (9999999998 / 9999999999) -- verifies the webhook accepts it and the
CR is created.

- **Operators**: NHC v0.12.0+
- **Cluster**: Any (no node disruption)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:nondestructive" --focus="order field validation" ./tests/nhc-operator/...`
- **Pass criteria**: API returns error containing "order" for missing order and "duplicate order" for duplicate values, with the CR not created in either rejection case; NHC creation with very large order values succeeds and the CR is persisted

### 23. Escalation Timeout Field Required and Minimum Value ([OCP-60862](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-60862))

Attempts to create NHC CRs with escalatingRemediations that have a missing
timeout field and a timeout below the 60s minimum. Verifies the webhook
rejects both.

- **Operators**: NHC v0.12.0+
- **Cluster**: Any (no node disruption)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:nondestructive" --focus="timeout field is required" ./tests/nhc-operator/...`
- **Pass criteria**: API returns error containing "timeout" for missing timeout, "at least" for below-minimum timeout, CR not created in either case

### 24. Duplicate Remediator Kind Forbidden ([OCP-66838](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-66838))

Attempts to create an NHC CR with two escalation steps using the same
remediator Kind (two TestRemediation templates). Uses TestRemediation
because SNR supports multiple templates of the same Kind (via the
`multiple-templates-support` annotation). Verifies the webhook rejects
the duplicate for remediators that do not support this feature.

- **Operators**: NHC v0.12.0+
- **Cluster**: Any (no node disruption)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:nondestructive" --focus="duplicate remediator kind" ./tests/nhc-operator/...`
- **Pass criteria**: API returns error containing "same kind", CR not created

### 25. Multiple Same-Kind Templates Accepted ([OCP-74932](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-74932))

Companion to the negative case above: creates two `MultiTemplateRemediationTemplate`
CRs that carry the `multiple-templates-support` annotation and grants the NHC
ServiceAccount access to them. Waits until that ServiceAccount can list both
annotated templates before creating an NHC CR with escalating remediations
referencing both. Verifies the webhook accepts multiple templates of the same
Kind when every template of that Kind supports the feature. Fixture cleanup is
registered before setup so it also runs if template access never becomes ready.

- **Operators**: NHC v0.12.0+
- **Cluster**: Any (no node disruption)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:nondestructive" --focus="accepted when templates support multiple" ./tests/nhc-operator/...`
- **Pass criteria**: NHC CR is created and persisted

### 26. Escalation Order Change Rejected During Active Remediation ([OCP-60865](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-60865))

Creates an NHC with escalating remediations (TestRemediation then SNR),
stops kubelet on a worker to trigger remediation, waits for the
TestRemediation CR to appear, then attempts to swap the escalation order
values. Verifies the webhook rejects the update while remediation is active.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (2+ workers), SSH access to worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="order change is rejected" ./tests/nhc-operator/...`
- **Pass criteria**: TestRemediation CR created, update rejected with error containing "escalating remediations", node recovers after kubelet restart

## Destructive Tests -- Must-Gather Collection

Verifies that `oc adm must-gather` collects NHC diagnostic data while a
remediation is actively in flight. The gather is deliberately run between the
NHC CR entering `Remediating` and the remediation completing: the NHC CRD and
operator-namespace artifacts are collected on an idle cluster too, so the
ordering is what makes the result meaningful. NHC works with any operator that
provides a remediation template CRD; this test uses SNR as the remediator.

### Prerequisites (Must-Gather)

- NHC and SNR operators installed **and running** (SNR is used as the remediator;
  the test checks the SNR controller deployment is Ready, not just that its CRD exists)
- At least 2 Ready worker nodes
- SSH access to worker nodes, used to stop kubelet. The key is located via
  `ECO_SSH_KEY_PATH`; setting `MEDIK8S_KUBELET_STOP_OCDEBUG` switches the stop
  mechanism to `oc debug` instead
- `oc` on `PATH`, and the must-gather image pullable from the cluster
  (`MUST_GATHER_IMAGE` overrides the default)
- `KUBECONFIG` set with cluster-admin access

### 27. NHC Must-Gather Collection During Active Remediation ([OCP-51086](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-51086))

Selects a worker node that hosts neither an SNR nor an NHC controller pod, stops its
kubelet via SSH to trigger remediation, waits for the NHC CR to reach
`Remediating` and the SNR CR to be created, then runs `oc adm must-gather` and
validates the collected artifacts. Finally waits for the node to reboot and the
NHC CR to return to `Enabled`.

- **Operators**: NHC v0.12.0+, SNR
- **Cluster**: Multi-node (2+ workers), SSH access to worker nodes
- **Environment**: Connected. `MUST_GATHER_IMAGE` must point at a mirrored ref on a
  disconnected cluster -- `mustgather.Run` also resolves the image digest with
  `oc image info`, which warns (without failing) when the ref is unreachable
- **Standalone**: `ginkgo --label-filter="nhc && disruption:destructive" --focus="collects NHC data via oc adm must-gather" ./tests/nhc-operator/...`
- **Skipped when**: no SSH key is available, the SelfNodeRemediation CRD is absent, the
  SNR controller deployment is not Ready, fewer than 2 worker nodes are Ready, or no
  worker node is free of SNR/NHC controller pods. Each skip records a `skipped-reason`
  report entry
- **Pass criteria**: A worker node hosting neither an SNR nor an NHC controller pod is selected, NHC CRs whose selector matches the target node are cleared, kubelet stop succeeds, the NHC CR reaches `Enabled` before the break and `Remediating` after it, an SNR CR exists for the target node, at least one NHC controller pod is found, the resolved must-gather image contains a tag separator, `oc adm must-gather` exits successfully, and the output contains the target node's YAML, the operator namespace's aggregated `deployments.yaml`, the `nhc-test-must-gather` CR YAML, a SelfNodeRemediation CR collected during the active remediation, the NHC CRD definition and collected data for every NHC controller pod; the node then reboots (boot ID changes), the SNR CR is removed and the NHC CR returns to `Enabled`

## Non-Destructive Tests -- Manual Health Confirmation

### 28. Manual Health Confirmation After Delayed Recovery ([RHWA-1973](https://redhat.atlassian.net/browse/RHWA-1973))

Regression coverage for RHWA-1846. Runs the installed NHC against a dedicated,
harmless test remediator and a test-only condition on one Ready worker. Proves
that `healthyDelay: -1s` retains the remediation after recovery, and manual
confirmation lets the real controller delete the remediation, remove the
annotation using its deployed RBAC, and return to Enabled.

Full test case: [docs/TESTCASES/rhwa-1973.md](../../docs/TESTCASES/rhwa-1973.md)

- **Operators**: NHC v5.8.0 with node-healthcheck-operator#465
- **Cluster**: One Ready, schedulable worker, no competing NHC configurations
- **Environment**: Connected or disconnected. Non-destructive, no fencing or
  reboot. Requires test CRD/RBAC and Node status/metadata permissions
- **Standalone**: `ginkgo -v --label-filter='operator:nhc && tier:acceptance' --focus='manual health confirmation after delayed recovery' ./tests/nhc-operator`
- **Pass criteria**: Same remediation retained for 30 seconds after recovery,
  then deleted after manual confirmation. Annotation removed by NHC, NHC Enabled
  with one healthy node, worker UID and boot ID unchanged. Test resources and
  Node fields restored

## Destructive Tests -- Replaced Node

### 29. New Remediation CR for a Node Replaced Under the Same Name ([RHWA-2488](https://redhat.atlassian.net/browse/RHWA-2488))

Deletes the Node object of one worker and reboots the worker while NHC is paused, so
that a new Node with the same name appears next to the remediation CR of the old one.
Proves that NHC replaces this CR instead of using it for the new Node. The remediator
is a harmless dummy.

Full test case: [docs/TESTCASES/rhwa-2488.md](../../docs/TESTCASES/rhwa-2488.md)

- **Operators**: NHC with medik8s/node-healthcheck-operator#520. Skipped unless
  `NHC_REPLACED_NODE_TEST=true`, because other builds fail
- **Cluster**: At least 2 Ready, schedulable, dedicated workers. One of them must have
  no taints and no additional roles, not be a spot instance, host neither the active NHC
  controller nor the SSH bastion, and be selected by no other NHC
- **Environment**: `oc` in `PATH`. Destructive, one worker reboots
- **Standalone**: `NHC_REPLACED_NODE_TEST=true ginkgo -v --label-filter='operator:nhc && tier:acceptance' --focus='replaced under the same name' ./tests/nhc-operator`
- **Pass criteria**: The remediation CR of the old Node is replaced by one with the
  UID of the new Node, the NHC status references only the new CR for 30 seconds, and
  the worker is Ready with its original labels after cleanup
