# SNR Operator Tests

## FBC operator upgrade

The `tier:upgrade-operator` scenario uses the same shared FBC runner as NHC and
SBR. It installs GA SNR, customizes the default `SelfNodeRemediationConfig`, and
captures its UID and entire defaulted spec. After switching the Subscription to
the candidate catalog, it verifies the same config identity/spec and the expected
controller and agent images. A unique toleration probe must reach newly rolled,
Ready agent pods, then the original config is restored.

Before upgrading, the GA agents must be Ready and reflect the customized config.
After upgrading, a test-owned `SelfNodeRemediation` must reboot a worker, preserve
its node UID, and return it to Ready without remediation taints.
This is a destructive test for disposable OpenShift 5.0 clusters with at least
two Ready workers and an eligible target not hosting the active controller.
It does not need NHC, SSH, a kubelet-stop command, or storage provisioning.

```bash
export ECO_TEST_FEATURES=snr-operator
export ECO_TEST_LABELS=tier:upgrade-operator
export ECO_TEST_VERBOSE=true
export SNR_FBC_CATALOG_IMAGE='registry.example/snr-catalog@sha256:...'
export SNR_FBC_CANDIDATE_VERSION=5.8.0
export SNR_FBC_CANDIDATE_IMAGE='registry.example/snr-operator@sha256:...'
export WORKLOAD_IMAGE=unused-by-snr-fbc-upgrade
make run-tests
```

The cluster pull secret must already allow the supplied images to be pulled.
Set `SNR_FBC_IDMS_PATH` only if registry mirrors are required. A source-built FBC
and a supplied downstream FBC use these same inputs and lifecycle checks.
Preflight rejects existing SNR installs or the operator namespace. Cleanup only
removes the run-owned namespace/OLM resources; shared CRDs and any IDMS remain.

See [shared FBC upgrade inputs and coverage](../../docs/fbc-upgrades.md).

Automated tests validating the Self Node Remediation (SNR) operator
deployment, configuration, OLM metadata, CRD validation, config lifecycle,
and destructive remediation (kubelet stop, node reboot via NHC detection).

## Prerequisites

- OpenShift cluster with SNR operator installed via OLM
- `KUBECONFIG` set with cluster-admin access
- SNR installed in `openshift-workload-availability` namespace
- For destructive worker tests (15-17): NHC operator installed, 2+ worker nodes
- For destructive master tests (18-19): NHC operator installed, 1+ worker nodes,
  3+ master nodes for etcd quorum safety
- For the minPeersForRemediation test (20): 2+ Ready worker nodes; no NHC, SSH
  or kubelet-stop command needed
- For the control plane isolation test (21): 3+ control-plane nodes. The test
  neutralizes any NHC that selects control plane nodes for its duration and
  restores the original selectors after. NHC itself is not required
- For the native software reboot test (23): 2+ Ready, schedulable worker nodes
  that are not control plane nodes; no NHC, SSH or kubelet-stop command needed

## Running

```bash
# All SNR tests (non-destructive + destructive)
ginkgo --label-filter="snr" ./tests/snr-operator/...

# Non-destructive tests only
ginkgo --label-filter="snr && disruption:nondestructive" ./tests/snr-operator/...

# Destructive remediation tests only
ginkgo --label-filter="snr && disruption:destructive" ./tests/snr-operator/...
```

Or via the test runner:

```bash
export KUBECONFIG=/path/to/kubeconfig
export ECO_TEST_FEATURES="snr-operator"
make run-tests
```

## Tests

### 1. Verify SNR Resources Are Installed and Running ([OCP-54205](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-54205))

Validates that the SelfNodeRemediationConfig CR exists, DaemonSet pods
are running with no hostPort set (KSV024), and controller-manager pods are in Running state.

- **Operators**: SNR v0.13.0+
- **Cluster**: Any topology (MNO or SNO)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="resources are installed" ./tests/snr-operator/...`
- **Pass criteria**: SNRC exists by name, at least one DS pod running, no DS pod container sets hostPort, all controller pods running

### 2. Verify Only Automatic Remediation Template Exists ([OCP-71010](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-71010))

Validates that the "Automatic" SelfNodeRemediationTemplate exists with
the correct remediation strategy, and that unsupported templates
(ResourceDeletion, NodeDeletion) do not exist.

- **Operators**: SNR v0.13.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="Automatic remediation template" ./tests/snr-operator/...`
- **Pass criteria**: Automatic template exists with strategy "Automatic", ResourceDeletion and NodeDeletion templates return NotFound

### 3. Verify SNR CSV Annotations ([OCP-52136](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-52136))

Validates that the active SNR ClusterServiceVersion (in Succeeded phase)
has required OLM annotations: valid-subscription, support contact,
repository URL, and at least one maintainer.

- **Operators**: SNR v0.13.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="CSV annotations" ./tests/snr-operator/...`
- **Pass criteria**: All required annotations present, maintainers list non-empty

### 4. Verify SNR CSV Metadata ([OCP-70705](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-70705))

Validates infrastructure feature annotations (disconnected, fips-compliant,
proxy-aware, etc.), suggested-namespace points to
openshift-workload-availability, replaces field references previous SNR
version, and controller replicas match expected count on multi-node clusters.

- **Operators**: SNR v0.13.0+
- **Cluster**: Multi-node for replica check (skips replica validation on SNO)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="CSV metadata" ./tests/snr-operator/...`
- **Pass criteria**: All infrastructure annotations match expected values, suggested-namespace correct, replaces field contains "self-node-remediation", 2 ready replicas on MNO

### 5. Verify SNR with Unsupported NodeDeletion Strategy Is Rejected ([OCP-60877](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-60877))

Validates that creating a SelfNodeRemediation CR with the unsupported
NodeDeletion remediation strategy is rejected by CRD validation.

- **Operators**: SNR v0.12.1+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="SNR with unsupported" ./tests/snr-operator/...`
- **Pass criteria**: API server rejects with "Unsupported value" and "NodeDeletion"

### 6. Verify SNRT with Unsupported NodeDeletion Strategy Is Rejected ([OCP-60822](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-60822))

Validates that creating a SelfNodeRemediationTemplate with the unsupported
NodeDeletion remediation strategy is rejected by CRD validation.

- **Operators**: SNR v0.12.1+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="SNRT with unsupported" ./tests/snr-operator/...`
- **Pass criteria**: API server rejects with "Unsupported value" and "NodeDeletion"

### 7. Verify SNR Conditions with nhc-timed-out Annotation ([OCP-60881](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-60881))

Validates that creating a SelfNodeRemediation CR with the nhc-timed-out
annotation causes Processing and Succeeded conditions to reflect
RemediationTimeoutByNHC reason.

- **Operators**: SNR v0.12.1+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="nhc-timed-out annotation" ./tests/snr-operator/...`
- **Pass criteria**: Processing=False/RemediationTimeoutByNHC, Succeeded=False/RemediationTimeoutByNHC

### 8. Verify SNR Conditions with Non-Existent Node Name ([OCP-70584](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-70584))

Validates that creating a SelfNodeRemediation CR with a non-existent node
name causes Processing and Succeeded conditions to reflect
RemediationSkippedNodeNotFound reason.

- **Operators**: SNR v0.12.1+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="non-existent node name" ./tests/snr-operator/...`
- **Pass criteria**: Processing=False/RemediationSkippedNodeNotFound, Succeeded=False/RemediationSkippedNodeNotFound

### 9. Verify CRD Description of safeTimeToAssumeNodeRebootedSeconds ([OCP-60824](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-60824))

Validates that the SelfNodeRemediationConfig CRD schema contains the
expected description text for the safeTimeToAssumeNodeRebootedSeconds
field in the storage version.

- **Operators**: SNR v0.12.1+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="CRD description" ./tests/snr-operator/...`
- **Pass criteria**: Field description contains expected text about safe time to assume node rebooted

### 10. Verify Non-Default SNRC Creation Is Rejected ([OCP-50961](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-50961))

Validates that creating a second SelfNodeRemediationConfig with a
non-default name is rejected, enforcing the single-instance constraint.

- **Operators**: SNR v0.12.1+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="non-default SNRC" ./tests/snr-operator/...`
- **Pass criteria**: API server rejects with error mentioning single SNRC enforcement

### 11. Verify Invalid Values in SNRC Are Rejected ([OCP-47330](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-47330))

Validates that creating a SelfNodeRemediationConfig with invalid string
values or too-small duration values is rejected by the webhook with
specific validation error messages for each field.

- **Operators**: SNR v0.12.1+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="invalid values in SNRC" ./tests/snr-operator/...`
- **Pass criteria**: Invalid string values rejected; too-small durations rejected with per-field minimum messages

### 12. Verify lastError Is Captured for Non-Existent Node ([OCP-50583](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-50583))

Validates that creating a SelfNodeRemediation CR targeting a node name
that does not exist in the cluster causes the lastError status field to
be populated with a "not found" message.

- **Operators**: SNR v0.12.1+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="lastError is captured" ./tests/snr-operator/...`
- **Pass criteria**: lastError field contains node-not-found message

### 13. Verify SNR Auto-Detects Softdog Path ([OCP-50770](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-50770))

Validates that when the SNRC watchdogFilePath is set to an invalid path,
the SNR agent auto-detects the softdog path and logs a message. The test
patches the SNRC, waits for DS pods to restart, checks logs, and
restores the original path.

- **Operators**: SNR v0.12.1+
- **Cluster**: Any topology with softdog support
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="auto-detects softdog" ./tests/snr-operator/...`
- **Pass criteria**: DS pods restart after config change; at least one pod log contains softdog auto-detection message

### 14. Verify SNRC Deletion Disables SNR and Recreation Re-Enables It ([OCP-74298](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-74298))

Validates the full SNRC lifecycle: deleting the default SNRC removes DS
pods and disables remediation (Disabled condition with
ConfigurationNotFound reason); recreating the SNRC brings DS pods back
and the Disabled condition disappears.

- **Operators**: SNR v0.12.1+
- **Cluster**: Any topology with at least one worker node
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="SNRC deletion disables" ./tests/snr-operator/...`
- **Pass criteria**: DS pods deleted after SNRC removal; SNR CR shows Disabled/ConfigurationNotFound; after SNRC recreation DS pods return and Disabled condition is absent

### 15. Verify preferredAddressTypes Is Validated and Causes No Remediation ([RHWA-1928](https://redhat.atlassian.net/browse/RHWA-1928))

Validates `SelfNodeRemediationConfig.spec.preferredAddressTypes`, the field
added by [self-node-remediation#331](https://github.com/medik8s/self-node-remediation/pull/331)
to fix [RHWA-1596](https://redhat.atlassian.net/browse/RHWA-1596) (control plane
self-diagnostics failing on clusters where node names are not DNS-resolvable,
causing false self-remediation). Checks the installed CRD enum, rejects an
undocumented value and accepts all six documented ones via server-side dry-run,
probes the kubelet from the pod network, then sets the field and confirms the
agents roll, render `PREFERRED_ADDRESS_TYPES=InternalIP,NodeName`, and leave the
cluster un-remediated. Patches and restores the **default** SNRC, so it is
`Serial`. **Labelled destructive**: the spec reboots nothing itself, but rolling the agent
DaemonSet has driven control plane nodes into watchdog self-remediation on two unrelated
clusters ([RHWA-1942](https://redhat.atlassian.net/browse/RHWA-1942)), so it is not safe
for a non-destructive lane until that is fixed. Full specification: [docs/TESTCASES/rhwa-1928.md](../../docs/TESTCASES/rhwa-1928.md).

- **Operators**: SNR v5.8.0+
- **Cluster**: Any topology with at least one control plane node; every control plane node needs an InternalIP
- **Environment**: Connected or disconnected. `WORKLOAD_IMAGE` must be a real image with `curl` — the kubelet probe pod runs from it
- **Standalone**: `ginkgo --label-filter="operator:snr && tier:acceptance" --focus="preferredAddressTypes" ./tests/snr-operator/...`
- **Pass criteria**: CRD enum matches the six documented values; invalid value rejected and all six accepted by dry-run; kubelet answers on each control plane InternalIP from the pod network; after the patch every agent pod is replaced and renders `InternalIP,NodeName`; no SelfNodeRemediation CR, no control plane node leaving Ready, and no boot ID change for 3 minutes; original SNRC spec restored
- **Skips when**: a control plane node has no InternalIP, or a NodeHealthCheck selects control plane nodes (it could create a remediation during the observation window)

### 16. Verify SNR DaemonSet Containers Set readOnlyRootFilesystem ([RHWA-1984](https://redhat.atlassian.net/browse/RHWA-1984))

Verifies that every SNR DaemonSet agent pod container (and init container) sets
`securityContext.readOnlyRootFilesystem=true`. Validates the fix for DAST
finding KSV014 (AVD-KSV-0014) reported in
[RHWA-470](https://redhat.atlassian.net/browse/RHWA-470). An immutable container root
filesystem is a DAST hardening control (not a Pod Security Standards requirement); it
stops a compromised container from writing to its own root filesystem, though not to
separately mounted volumes. Full specification:
[docs/TESTCASES/rhwa-1984.md](../../docs/TESTCASES/rhwa-1984.md).

- **Operators**: SNR v5.8.0+
- **Cluster**: Any topology with SNR installed via OLM
- **Storage**: none
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:snr && tier:smoke" --focus="readOnlyRootFilesystem" ./tests/snr-operator/...`
- **Pass criteria**: Every SNR DaemonSet pod container and init container sets `securityContext.readOnlyRootFilesystem=true`

### Destructive Tests

Tests that stop kubelet on nodes, triggering NHC-based health detection
and SNR remediation with node reboots. Require NHC operator installed,
2+ worker nodes, and 3+ master nodes. Run time: ~5-10 minutes per test.
Test 20 is the exception: it injects a network fault inside an agent pod
rather than touching a node, needs no NHC, and expects no reboot.
Test 23 needs no NHC either: it creates the `SelfNodeRemediation` itself.

### 17. Verify Worker Node Remediation After Kubelet Stop ([OCP-52416](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-52416))

Stops kubelet on a worker node, NHC detects the unhealthy node and
creates an SNR CR, SNR remediates by rebooting the node, then verifies
the node recovers. Also validates that the OutOfServiceTaint strategy
was auto-selected (OCP 4.15+) via controller-manager logs.

- **Operators**: SNR v0.13.0+, NHC v0.12.0+
- **Cluster**: Multi-node with 2+ workers
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="worker node after kubelet stop" ./tests/snr-operator/...`
- **Pass criteria**: Node rebooted (boot ID changed), creation timestamp unchanged (not deleted/recreated), OutOfServiceTaint auto-selected log message found

### 18. Verify ResourceDeletion Strategy Evicts Workload Pod ([OCP-50772](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-50772))

Creates a ResourceDeletion SNRT, deploys a test workload pod on the
target worker, stops kubelet, and verifies the pod is evicted from the
remediated node after SNR completes the remediation cycle.

- **Operators**: SNR v0.13.0+, NHC v0.12.0+
- **Cluster**: Multi-node with 2+ workers (skips if insufficient)
- **Environment**: Connected or disconnected (workload pod uses OCP internal registry)
- **Standalone**: `ginkgo --label-filter="snr" --focus="ResourceDeletion" ./tests/snr-operator/...`
- **Pass criteria**: Node rebooted, creation timestamp unchanged, workload pod evicted (deleted or moved off remediated node)

### 19. Verify OutOfServiceTaint Strategy Evicts Workload Pod ([OCP-61594](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-61594))

Creates an OutOfServiceTaint SNRT, deploys a test workload pod on the
target worker, stops kubelet, and verifies the pod is evicted from the
remediated node after SNR completes the remediation cycle.

- **Operators**: SNR v0.13.0+, NHC v0.12.0+
- **Cluster**: Multi-node with 2+ workers (skips if insufficient)
- **Environment**: Connected or disconnected (workload pod uses OCP internal registry)
- **Standalone**: `ginkgo --label-filter="snr" --focus="OutOfServiceTaint" ./tests/snr-operator/...`
- **Pass criteria**: Node rebooted, creation timestamp unchanged, workload pod evicted (deleted or moved off remediated node)

### 20. Verify Master Node Remediation After Kubelet Stop ([OCP-55059](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-55059))

Stops kubelet on a master/control-plane node, NHC detects the unhealthy
node and creates an SNR CR, SNR remediates by rebooting the node, then
verifies the node recovers and was not deleted/recreated.

- **Operators**: SNR v0.13.0+, NHC v0.12.0+
- **Cluster**: Multi-node with 3+ masters (etcd quorum safety)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="master node after kubelet stop" ./tests/snr-operator/...`
- **Pass criteria**: Master rebooted (boot ID changed), creation timestamp unchanged (not deleted/recreated), node returns to Ready

### 21. Verify Simultaneous Master and Worker Remediation ([OCP-56069](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-56069))

Stops kubelet on both a master and a worker node simultaneously, creates
separate NHC CRs for each role, and verifies both nodes are remediated
concurrently -- both reboot and recover independently.

- **Operators**: SNR v0.13.0+, NHC v0.12.0+
- **Cluster**: Multi-node with 3+ masters and 1+ workers
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="snr" --focus="simultaneously" ./tests/snr-operator/...`
- **Pass criteria**: Both nodes rebooted (boot IDs changed), creation timestamps unchanged (not deleted/recreated), both recovered to Ready state

### 22. Moved: Trusted Namespace Boundary ([RHWA-2453](https://redhat.atlassian.net/browse/RHWA-2453))

The cross-operator trusted-namespace boundary specs that used to live in this
suite moved to their own suite, `tests/role_admission`, because they exercise
FAR, SNR, SBR and MDR together. See
[tests/role_admission/README.md](../role_admission/README.md) and
[docs/TESTCASES/rhwa-2453.md](../../docs/TESTCASES/rhwa-2453.md).

### 20. Verify an Isolated SNR Agent Honours the Configured minPeersForRemediation ([RHWA-1972](https://redhat.atlassian.net/browse/RHWA-1972))

Regression test for [RHWA-1872](https://redhat.atlassian.net/browse/RHWA-1872):
the agent never read `MIN_PEERS_FOR_REMEDIATION` and used 0 regardless of
`SelfNodeRemediationConfig.spec.minPeersForRemediation`. Two specs inject the
same fault on two different workers -- the agent pod is cut off from the
api-server cluster IPs *and* from every peer agent pod IP, inside its own
network namespace -- and differ only in the configured minimum. With the
minimum at 0 the isolated agent reboots its node; with the minimum at the Ready
worker count, one more than any single worker can observe, it must leave the
node alone. The first spec is the positive control that makes the second one
mean something. No node, kubelet or host route is touched directly, and the
routes are removed by the command that adds them.
Test case: [docs/TESTCASES/rhwa-1972.md](../../docs/TESTCASES/rhwa-1972.md).

- **Operators**: SNR 5.8.0+ (self-node-remediation PR #363)
- **Cluster**: Multi-node with 2+ Ready workers (skips below that)
- **Environment**: Connected or disconnected; no NHC, SSH or storage needed
- **Destructive**: Reboots one worker node (two on a pre-fix build), waiting each back to Ready
- **Watching it**: `watch -n 5 -d tools/watch/snr-watch.sh` shows node Ready/cordon/boot ID/taints, remediation CRs, the live `minPeersForRemediation` and the agent pods -- see [tools/watch](../../tools/watch/README.md)
- **Standalone**: `ginkgo --label-filter="operator:snr && tier:resiliency" --focus="isolated agent" ./tests/snr-operator/...`
- **Pass criteria**: Both agent pods carry `MIN_PEERS_FOR_REMEDIATION` equal to the configured value; the node isolated with minimum 0 reboots (new boot ID); the node isolated with the minimum out of reach keeps its boot ID and stays Ready for a minute past the isolation window; both nodes Ready, blackhole routes gone and the original `minPeersForRemediation` restored
### 20. Verify SNR Manages the Agent DaemonSet NetworkPolicy ([RHWA-1645](https://redhat.atlassian.net/browse/RHWA-1645))

Validates that the operator renders, owns, and reconciles the
`self-node-remediation-ds-np` `NetworkPolicy` for the agent DaemonSet: automatic
creation and ownership by the default `SelfNodeRemediationConfig`, the static
ingress/egress rules (peer hostPort, DNS, HTTPS, own-node kubelet check),
recreation after manual deletion, and correct/stable `ipBlock` egress rules
derived from `EndpointHealthCheckUrl` across resolution, a simulated DNS flip,
and rapid successive changes.

- **Operators**: SNR v5.8.0
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:snr && tier:smoke" --focus="manages the agent DaemonSet NetworkPolicy" ./tests/snr-operator/...`
- **Pass criteria**: `NetworkPolicy` exists, owned by the config CR, with the expected static rules; recreated after deletion; `ipBlock` egress rule tracks `EndpointHealthCheckUrl` through resolution, a DNS flip, and rapid changes, converging to and holding a single rule with no allow-all fallback. See [docs/TESTCASES/rhwa-1645.md](../../docs/TESTCASES/rhwa-1645.md).
### 21. Verify Control Plane Isolation Is Detected While readyz Still Passes ([RHWA-1927](https://issues.redhat.com/browse/RHWA-1927))

Validates the control plane isolation gate that fixes
[RHWA-1384](https://redhat.atlassian.net/browse/RHWA-1384): a control plane node
whose local kube-apiserver still answers `/readyz` with 200, but whose SNR agent
cannot reach any peer, must stop feeding the watchdog and reboot itself.

The test rejects traffic on the SNR peer health port (`spec.hostPort`, default
30001) **inside the victim agent's network namespace** — the agent DaemonSet sets
`hostPID` but not `hostNetwork`, so host-level iptables rules would never match its
Geneve-encapsulated peer traffic. The kube-apiserver connection is untouched, so
the node stays Ready and `/readyz` keeps returning 200 for the whole run; that is
what makes the reboot attributable to the isolation gate rather than to NHC or to
the pre-existing API-error path. Any NHC that selects control plane nodes is neutralized
(its selector patched to a never-match) for the duration and restored in `DeferCleanup`.

Full specification: [`../../docs/TESTCASES/rhwa-1927.md`](../../docs/TESTCASES/rhwa-1927.md).

- **Operators**: SNR v5.8.0 (NHC not required)
- **Cluster**: Multi-node with 3+ Ready control-plane nodes (etcd quorum safety)
- **Storage**: None
- **Environment**: Connected or disconnected; `SNR_INJECTOR_IMAGE` must be mirrored
  when disconnected (falls back to `SBR_INJECTOR_IMAGE`). **Destructive** — one
  control plane node is isolated and hard-reboots itself
- **Standalone**: `ginkgo --label-filter="snr" --focus="isolated from its SNR peers" ./tests/snr-operator/...` (requires `nsenter`+`iptables` in the injector image; `ubi9/ubi` is the default and ships both — `pgrep` is no longer needed)
- **Pass criteria**: Victim stays Ready for 45s after the block (proving `/readyz` still passes); boot ID changes within `CPIsolationRebootSLA` (default 12m, override with `SNR_CP_ISOLATION_REBOOT_SLA`; RHWA-1384 targets ~2m detection, the rest is platform reboot time) while creation timestamp is unchanged; no `SelfNodeRemediation` CR is created; peer control-plane nodes keep their boot IDs; node returns Ready and the DaemonSet recovers. The agent isolation-sequence log (peer consultation, detection, reboot trigger) is asserted best-effort — captured when the reboot does not replace the agent container first, otherwise recorded for triage

### 23. Verify the SNR Agent Reboots Its Node Natively When No Reboot Command Is Usable ([RHWA-2494](https://redhat.atlassian.net/browse/RHWA-2494))

Covers the reboot SNR triggers itself, by writing `b` to `/proc/sysrq-trigger`
from the agent (self-node-remediation PR #385). On RHCOS the agent normally
reboots through the host's `systemctl`, which it runs with `nsenter`, so a plain
remediation never gets that far. This spec takes the watchdog away with
`watchdogFilePath: /dev/null` and bind mounts `/dev/null` over `systemctl`,
`reboot` and `/proc/sysrq-trigger` on the host of one worker. The agent's own
write is then the only way left to reboot the node, also for an agent that was
restarted or replaced. The reboot clears the mounts; cleanup removes them if the
node did not reboot.
Test case: [docs/TESTCASES/rhwa-2494.md](../../docs/TESTCASES/rhwa-2494.md).

- **Operators**: SNR with self-node-remediation PR #385; the spec fails on a build without it
- **Cluster**: Multi-node with 2+ schedulable workers that are not control plane nodes (skips below that)
- **Environment**: Connected or disconnected; no NHC, SSH or storage needed
- **Destructive**: Reboots one worker node, and rolls the agent DaemonSet twice, which carries the control plane risk of [RHWA-1942](https://redhat.atlassian.net/browse/RHWA-1942)
- **Watching it**: `watch -n 5 -d tools/watch/snr-watch.sh` -- see [tools/watch](../../tools/watch/README.md)
- **Standalone**: `ginkgo --label-filter="operator:snr && tier:resiliency" --focus="no reboot command is usable" ./tests/snr-operator/...`
- **Pass criteria**: The node under test reboots (new boot ID, same UID), the `SelfNodeRemediation` reaches `Succeeded=True`, the node is Ready without remediation taints, and the original SNRC settings are restored
- **Skips when**: there are too few workers, the agent image ships its own `systemctl` or `reboot`, or another watchdog on the node could reset it
