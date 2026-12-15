# NMO Operator Tests

Automated tests validating the Node Maintenance Operator (NMO):
deployment, OLM metadata, security posture, maintenance lifecycle,
and negative/validation behavior.

The shared FBC upgrade scenario is documented in
[`../../docs/fbc-upgrades.md`](../../docs/fbc-upgrades.md). It preserves active maintenance
through the upgrade, exits maintenance, then completes a second lifecycle.

## Prerequisites

- OpenShift cluster with NMO operator installed via OLM
- `KUBECONFIG` set with cluster-admin access
- NMO installed in `openshift-workload-availability` namespace

## Running

```bash
ginkgo --label-filter="operator:nmo" ./tests/nmo-operator/...
```

Or via the test runner:

```bash
export KUBECONFIG=/path/to/kubeconfig
export ECO_TEST_FEATURES="nmo-operator"
make run-tests
```

## Tests

### 1. Verify Node Maintenance Operator Pod Is Running ([OCP-46315](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-46315))

Validates that the NMO controller-manager pod is in Running state
with all containers ready.

- **Operators**: NMO v0.17.0+
- **Cluster**: Any topology (MNO or SNO)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="pod is running" ./tests/nmo-operator/...`
- **Pass criteria**: At least 1 running NMO controller pod with all containers ready

### 2. Verify NMO CSV Has Required Annotations ([OCP-89626](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-89626))

Validates that the active NMO ClusterServiceVersion (in Succeeded phase)
has all required OLM infrastructure annotations with expected values.

- **Operators**: NMO v0.17.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="CSV has required annotations" ./tests/nmo-operator/...`
- **Pass criteria**: All 8 required annotations present with correct values (disconnected, fips-compliant, proxy-aware, tls-profiles, token-auth-aws/azure/gcp, suggested-namespace)

### 3. Verify NMO Controller Manager Has Correct Number of Replicas ([OCP-89627](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-89627))

Validates that the NMO deployment has the expected replica count
and all replicas are ready. NMO runs a single replica on all
cluster topologies (MNO and SNO).

- **Operators**: NMO v0.17.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="correct number of replicas" ./tests/nmo-operator/...`
- **Pass criteria**: spec.replicas == 1 and status.readyReplicas == 1

### 4. Verify NMO Container Runs as Non-Root User ([OCP-89628](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-89628))

Validates that the NMO manager container enforces a restricted
security context: runAsNonRoot, no privilege escalation,
read-only root filesystem, all capabilities dropped, and
RuntimeDefault seccomp profile.

- **Operators**: NMO v0.17.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="runs as non-root" ./tests/nmo-operator/...`
- **Pass criteria**: Pod runAsNonRoot=true; expected manager container exists; manager container runAsUser != 0; allowPrivilegeEscalation=false; readOnlyRootFilesystem=true; capabilities.drop=[ALL]; seccomp profile RuntimeDefault

### 5. Start Node Maintenance ([OCP-29592](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-29592))

Creates a NodeMaintenance CR for a schedulable worker node and validates
that the node enters maintenance mode (cordoned, Succeeded phase).

- **Operators**: NMO v0.17.0+
- **Cluster**: MNO with at least 2 schedulable worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="Start node maintenance" ./tests/nmo-operator/...`
- **Pass criteria**: NodeMaintenance CR reaches Succeeded phase; target node is cordoned (Unschedulable=true) with medik8s.io/drain NoSchedule taint; DrainProgress=100 and PendingPods empty; BeginMaintenance and SucceedMaintenance events emitted; maintenance lease created in medik8s-leases namespace with correct LeaseDurationSeconds and HolderIdentity

### 6. Schedule Pod to Node Under Maintenance ([OCP-29603](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-29603))

Attempts to schedule a pod targeting a cordoned node and verifies it
remains Pending with no node assignment.

- **Operators**: NMO v0.17.0+
- **Cluster**: MNO with at least 2 schedulable worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="Schedule pod to node under maintenance" ./tests/nmo-operator/...`
- **Pass criteria**: Pod stays in Pending phase; pod has no nodeName assigned; DrainProgress=100 and PendingPods empty

### 7. Maintenance Mode Persists After Node Reboot ([OCP-46761](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-46761))

Reboots the node under maintenance via `oc debug` and verifies that
maintenance mode (cordon + drain taint + Succeeded phase) survives the reboot.

- **Operators**: NMO v0.17.0+
- **Cluster**: MNO with at least 2 schedulable worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="Maintenance mode persists" ./tests/nmo-operator/...`
- **Pass criteria**: Node reboots (boot ID changes) and recovers to Ready; NodeMaintenance CR still exists with Succeeded phase; node remains cordoned with medik8s.io/drain taint; maintenance lease persists

### 8. Stop Node Maintenance ([OCP-29594](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-29594))

Deletes the NodeMaintenance CR and validates the node is uncordoned
and returns to schedulable state.

- **Operators**: NMO v0.17.0+
- **Cluster**: MNO with at least 2 schedulable worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="Stop node maintenance" ./tests/nmo-operator/...`
- **Pass criteria**: NodeMaintenance CR is fully deleted; target node is uncordoned (Unschedulable=false) and medik8s.io/drain taint removed; RemovedMaintenance event emitted; maintenance lease deleted

### 9. Reject a Second NodeMaintenance With a Duplicate Name ([OCP-29632](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-29632))

Creates a NodeMaintenance CR on one worker and drives it to maintenance, then
attempts to create a second CR that reuses the same name (targeting a fresh
schedulable worker -- the first node is now cordoned -- so the collision is on the
object name, not the node) and verifies the API server rejects it.

- **Operators**: NMO v0.17.0+
- **Cluster**: MNO with at least 2 schedulable worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="duplicate name" ./tests/nmo-operator/...`
- **Pass criteria**: First NodeMaintenance CR is created and reaches Succeeded phase; the second create with the same name fails with an error whose message contains `nodemaintenances.nodemaintenance.medik8s.io "node-maintenance-test" already exists`; cleanup then attempts (best-effort, logged if incomplete) to delete the CR and wait for the target node to return to Ready and uncordoned

### 10. Reject a Second NodeMaintenance for a Node Already Under Maintenance ([OCP-29630](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-29630))

Creates a NodeMaintenance CR for a worker and drives it to maintenance, then
attempts to create a second CR (different name) for the same node and verifies the
NMO validating webhook rejects it.

- **Operators**: NMO v0.17.0+
- **Cluster**: MNO with at least 2 schedulable worker nodes
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="already under maintenance" ./tests/nmo-operator/...`
- **Pass criteria**: First NodeMaintenance CR is created and reaches Succeeded phase; the second create for the same node fails with a webhook error whose message contains `NodeMaintenance for node <node> already exists`; cleanup then attempts (best-effort, logged if incomplete) to delete both CR names and wait for the target node to return to Ready and uncordoned

### 11. Reject NodeMaintenance Referencing a Non-Existent Node ([OCP-29598](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-29598))

Attempts to create a NodeMaintenance CR whose `spec.nodeName` points at a node that
does not exist, and verifies the NMO validating webhook rejects it and no CR is created.

- **Operators**: NMO v0.17.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="Reject NodeMaintenance referencing a non-existent node" ./tests/nmo-operator/...`
- **Pass criteria**: The target node name does not exist on the cluster (precondition); creating the NodeMaintenance CR fails with an error containing `invalid nodeName, no node with name invalid-node found`; the NodeMaintenance CR is absent from the API after the rejected create

### 12. Reject NodeMaintenance With Malformed Field Data ([OCP-52834](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-52834))

Attempts to create NodeMaintenance CRs with malformed field data and verifies the API
server rejects each. Uses an unstructured CR so an integer can be sent in the
string-typed `spec.reason` field.

- **Operators**: NMO v0.17.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="Reject NodeMaintenance with malformed field data" ./tests/nmo-operator/...`
- **Pass criteria**: Creating a NodeMaintenance CR with an integer `spec.reason` fails with an error containing `must be of type string: "integer"` and the CR is not created; creating a NodeMaintenance CR with a malformed `metadata.name` fails with an error containing `must start and end with an alphanumeric character`

### 13. Reject Second Control-Plane Maintenance That Violates etcd Quorum ([OCP-46790](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-46790))

Places one control-plane node into maintenance, then verifies the NMO admission
webhook rejects a NodeMaintenance for a second control-plane node because it would
violate etcd quorum. Skips on clusters that cannot exercise a single-disruption
etcd quorum: SNO, fewer than 3 control-plane nodes, or an etcd PDB that does not
tolerate exactly one disruption (e.g. a 5-member control plane).

- **Operators**: NMO v0.17.0+
- **Cluster**: MNO with a 3-member etcd control plane (etcd PDB DisruptionsAllowed=1); skipped otherwise
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="Rejects a second control-plane NodeMaintenance" ./tests/nmo-operator/...`
- **Pass criteria**: The NodeMaintenance validating webhook is present (a ValidatingWebhookConfiguration intercepts nodemaintenances); at start the etcd guard PodDisruptionBudget in openshift-etcd reports DisruptionsAllowed=1 and is logged; the first control-plane NodeMaintenance reaches Succeeded phase; the first node is cordoned (Unschedulable=true) with the medik8s.io/drain NoSchedule taint; DrainProgress=100 and PendingPods empty; the etcd PDB then reports DisruptionsAllowed=0; the second control-plane node's etcd guard pod is confirmed Ready; creating a NodeMaintenance for that second, distinct control-plane node is rejected with an error containing "will violate etcd quorum"; the second control-plane node remains schedulable (Unschedulable=false); on teardown both NodeMaintenance CRs are deleted and both nodes return to Ready and uncordoned

### 14. Verify Must-Gather Collects NMO Data for a Node Under Maintenance ([OCP-48777](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-48777))

Places a worker node under maintenance, runs `oc adm must-gather` with the medik8s
must-gather image, and verifies the collected archive contains the NMO CRD, the
NodeMaintenance CR, a YAML for every node, and the NMO controller pod's log -- and that
those files record the active maintenance rather than merely existing.

The Python original inherits an active maintenance from an incremental pytest class; this
spec establishes that state in `BeforeAll`, because without it must-gather still collects
the CRD and node YAMLs and every presence check would pass on an idle cluster.

- **Operators**: NMO v0.17.0+
- **Cluster**: MNO with at least 2 schedulable worker nodes; skipped otherwise
- **Environment**: Connected, or disconnected with `MUST_GATHER_IMAGE` set to a mirrored ref
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="collects NMO data via oc adm must-gather" ./tests/nmo-operator/...`
- **Pass criteria**: The NMO deployment is Ready; at least 2 schedulable non-control-plane worker nodes exist (skipped otherwise); a running NMO controller pod owned by the NMO deployment is found in the operator namespace, and the node hosting it is excluded from selection; the NodeMaintenance CR reaches Succeeded phase; the target node is cordoned (Unschedulable=true) with the medik8s.io/drain NoSchedule taint; DrainProgress=100 and PendingPods empty; a SucceedMaintenance event is emitted; `oc adm must-gather` completes successfully; the collected output contains a `<node>.yaml` under a nodes path for every node present before collection, a `node-maintenance-<node>.yaml` under a nodemaintenances path, a `nodemaintenances.nodemaintenance.medik8s.io.yaml` CRD definition, and at least one `*.log` file under the NMO controller pod's path; the collected CRD YAML contains `nodemaintenances.nodemaintenance.medik8s.io`; the collected node YAML parses as a Node carrying both the `medik8s.io/drain` and `node.kubernetes.io/unschedulable` taints with NoSchedule effect and `spec.unschedulable` true; the collected NodeMaintenance CR parses with `status.phase` Succeeded; the collected NMO controller `current.log` contains `all pods were evicted`; all four content checks are reported together rather than failing on the first; on teardown the NodeMaintenance CR is deleted and the node returns to Ready and uncordoned (best-effort, logged if incomplete), and the temporary output directory is removed

### 15. Verify NMO Controller Pod Runs With the system-cluster-critical Priority Class ([OCP-48469](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-48469))

Checks that the running NMO controller pod sets `spec.priorityClassName`
to `system-cluster-critical`, so the scheduler and eviction logic treat
the pod as cluster-critical.

The Polarion plan only requires the field to be present in the pod yaml;
the Python (followed here) pins the exact value.

- **Operators**: NMO v0.17.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="system-cluster-critical priority class" ./tests/nmo-operator/...`
- **Pass criteria**: At least one running (container-ready) NMO controller pod owned by the NMO deployment is found in the operator namespace; every running controller pod has spec.priorityClassName equal to system-cluster-critical

### 16. Report Drain Feedback While Maintenance Is Running ([OCP-50537](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-50537))

Starts maintenance on a worker node whose drain is held open by a
PodDisruptionBudget-blocked workload, and verifies the NodeMaintenance
status reports the running drain (phase Running, the workload pod in
pendingPods) and then the completed drain (phase Succeeded,
drainProgress 100, no pendingPods).

The Python original relies on whatever workload happens to run on the
node to keep the drain observable and accepts an already-completed
drain; the PDB-blocked workload makes the running feedback
deterministic. Polarion-only checks (pendingPods shrinking while
drainProgress rises, the initial evictionPods equality, the 30s update
cadence) are not ported; the Python asserts none of them.

- **Operators**: NMO v0.17.0+
- **Cluster**: MNO with at least one schedulable non-control-plane worker node not hosting the NMO controller; skipped otherwise
- **Environment**: Connected, or disconnected with WORKLOAD_IMAGE set to a mirrored image
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="Report pending pods while the drain is running" ./tests/nmo-operator/...`
- **Pass criteria**: The workload Deployment's pod runs container-ready on the target node before maintenance starts (exactly one such pod); the PodDisruptionBudget is enforced (status synced, DisruptionsAllowed=0) before maintenance starts; while the PDB blocks eviction the NodeMaintenance phase is Running and status.pendingPods contains the workload pod; after the PDB is deleted the NodeMaintenance reaches Succeeded phase with DrainProgress=100 and an empty PendingPods list; teardown best-effort deletes the PDB, the Deployment and the NodeMaintenance CR and waits for the node to return to Ready, uncordoned and free of the medik8s.io/drain taint
### 17. Evict the NMO Pod When Its Node Enters Maintenance ([OCP-29600](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-29600))

Puts the node hosting the NMO controller pod into maintenance and verifies the
controller pod is evicted and comes back running on a different node. The controller
tolerates the control-plane taints and prefers control-plane nodes when no infra nodes
exist, so the maintenance target is often a control-plane node; the spec then guards
the etcd quorum budget on both sides of the maintenance so the control-plane quorum
spec is not affected by spec ordering.

- **Operators**: NMO v0.17.0+
- **Cluster**: MNO (on a single-node cluster the quorum webhook rejects maintaining the controller's node)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="evicts the NMO pod" ./tests/nmo-operator/...`
- **Pass criteria**: The NMO deployment is Ready; a Running NMO controller pod with all containers ready, owned by the NMO deployment, is found and its node recorded; stale NodeMaintenance CRs targeting that node are deleted; when the target is a control-plane node the etcd quorum PDB reports DisruptionsAllowed>=1 before the create; the NodeMaintenance CR is created and reaches Succeeded phase; the node is cordoned (Unschedulable=true) with both the medik8s.io/drain and node.kubernetes.io/unschedulable NoSchedule taints; DrainProgress=100 and PendingPods empty; every remaining pod on the node that is neither finished (Succeeded or Failed), nor terminating, nor one of the ownerless control-plane guard pods is owned by a DaemonSet or the Node; at least one Running NMO controller pod with all containers ready exists and none of the running controller pods is on the original node; on teardown the NMO deployment is Ready first, the NodeMaintenance CR is deleted, the node returns to Ready, uncordoned and free of the medik8s.io/drain taint, and the etcd quorum PDB allows a disruption again (best-effort, logged if incomplete; control-plane targets get the longer control-plane budgets)
### 18. Verify Maintenance Can Be Started on a NotReady Node ([OCP-71186](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-71186))

Stops kubelet on a control-plane node that does not host the NMO controller pod,
waits for the node to become NotReady (Ready condition Unknown), and creates a
NodeMaintenance CR for it. Because the drain cannot evict pods from a NotReady node,
the CR is expected to reach Running -- not Succeeded -- while the node carries the
exclude-from-remediation label. Deleting the CR removes the maintenance taints, and
kubelet is restarted via SSH. Requires SSH access to cluster nodes (oc debug cannot
restart a stopped kubelet); skips when no SSH key is available.

- **Operators**: NMO v0.17.0+
- **Cluster**: MNO with a Ready, schedulable control-plane node hosting neither the NMO controller pod nor the SSH bastion (skipped otherwise)
- **Environment**: Connected or disconnected, with SSH access to cluster nodes; the private key is auto-discovered from `$CLUSTER_PROFILE_DIR/ssh-privatekey`, `/home/kni/.ssh/id_rsa` or `$HOME/.ssh/id_rsa` (on Prow AWS, via the ssh-bastion step)
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="maintenance can be started on a NotReady node" ./tests/nmo-operator/...`
- **Pass criteria**: An SSH key is available (skipped otherwise); the NMO deployment is Ready; a control-plane node hosting neither the NMO controller pod nor the SSH bastion is selected (skipped when no eligible node remains); kubelet is stopped on it via SSH and the node's Ready condition becomes Unknown; the NodeMaintenance CR is created for the NotReady node; the CR reaches Running phase; the node carries `remediation.medik8s.io/exclude-from-remediation=true`; the CR is deleted and fully removed; the `medik8s.io/drain` and `node.kubernetes.io/unschedulable` NoSchedule taints and the exclude-from-remediation label are removed from the node; kubelet is restarted via SSH and the node becomes Ready again; on teardown (even after a failed spec) the CR is deleted, kubelet is restarted when the node is NotReady, and the node returns to Ready, uncordoned and free of both maintenance taints (best-effort, logged if incomplete)

### 19. Verify the SNR Agent Does Not Run on a Node Under NMO Maintenance ([OCP-69928](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-69928))

Puts a worker node under NMO maintenance and verifies the exclude-from-remediation label
keeps SNR off the node: SNR's agent DaemonSet excludes labelled nodes through a required
node affinity, so the agent pod leaves the node while it is under maintenance and returns
once maintenance ends. Ported from the Python `test_nmo_snr_conflict`; the Polarion plan's
steps that create a SelfNodeRemediation CR and watch SNR decline to remediate it are
intentionally not ported. Requires both NMO and SNR; skips on clusters where the
SelfNodeRemediationConfig CRD is absent (the e2e-nmo-aws CI job installs only NMO).

- **Operators**: NMO v0.17.0+, SNR
- **Cluster**: MNO with at least 2 schedulable worker nodes; skipped when SNR is not installed or fewer workers exist
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="SNR agent does not run on a node under NMO maintenance" ./tests/nmo-operator/...`
- **Pass criteria**: The NMO deployment is Ready; the SelfNodeRemediationConfig CRD exists (skipped otherwise); the SNR agent DaemonSet self-node-remediation-ds exists in the operator namespace; at least 2 schedulable non-control-plane worker nodes exist (skipped otherwise); an SNR agent pod is Running with all containers ready on the target worker before maintenance; the NodeMaintenance CR reaches Succeeded phase with the node cordoned (Unschedulable=true), the medik8s.io/drain NoSchedule taint applied, DrainProgress=100 and PendingPods empty; no SNR agent pod remains bound to the node; the node carries `remediation.medik8s.io/exclude-from-remediation=true`; no SNR agent pod appears on the node for the whole Consistently window; after deleting the NodeMaintenance CR the node is uncordoned (Unschedulable=false) with the drain taint removed and the exclude-from-remediation label absent; an SNR agent pod is Running with all containers ready on the node again; on teardown the NodeMaintenance CR is deleted and the node returns to Ready and uncordoned (best-effort, logged if incomplete)

### 20. Verify NMO Does Not Maintain a Worker Node Leased by NHC ([OCP-65652](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-65652))

Stops kubelet on a worker node monitored by an NHC CR that uses the dummy
TestRemediation template, waits for NHC to enter Remediating and take the node's lease
in medik8s-leases, and then creates a NodeMaintenance CR for that node. The
maintenance must not complete while NHC holds the lease: the CR stays in Running phase
and its status.lastError reports that the lease is held by a different owner (the
NHC). When kubelet is restarted, remediation ends, NHC returns to Enabled and releases
the lease, and the same NodeMaintenance completes and NMO takes over the lease;
deleting it leaves no lease in the namespace. That completion is the positive control
proving NMO was functional throughout and only the lease blocked it. Ported from the
Python `test_nhc_node_lease_on_worker`; the Polarion plan's mid-remediation SNR check
is intentionally not ported (no SNR is involved with the TestRemediation template).
Requires both NMO and NHC plus SSH access to cluster nodes (oc debug cannot restart a
stopped kubelet); skips when either operator is missing, when no SSH key is available
or when fewer than 2 eligible workers exist.

- **Operators**: NMO v0.17.0+, NHC
- **Cluster**: MNO with at least 2 schedulable non-control-plane worker nodes that host neither the NMO controller pod nor the SSH bastion (skipped otherwise)
- **Environment**: Connected or disconnected, with SSH access to cluster nodes; the private key is auto-discovered from `$CLUSTER_PROFILE_DIR/ssh-privatekey`, `/home/kni/.ssh/id_rsa` or `$HOME/.ssh/id_rsa` (on Prow AWS, via the ssh-bastion step)
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="does not maintain a worker node leased by NHC" ./tests/nmo-operator/...`
- **Pass criteria**: An SSH key is available (skipped otherwise); the NMO deployment is Ready; the NodeHealthCheck CRD exists (skipped otherwise) and the NHC deployment is Ready; every pre-existing NodeHealthCheck CR is deleted; the TestRemediation fixture is created (both CRDs Established, template CR and RBAC present) and leftover TestRemediation CRs are removed; a Ready, schedulable, non-control-plane worker hosting neither the NMO controller pod nor the SSH bastion is selected (skipped when fewer than 2 eligible); stale NodeMaintenance CRs targeting it are deleted; the NHC CR (minHealthy 30%, 30s Ready False/Unknown conditions, TestRemediationTemplate remediator) is created and reaches Enabled before the disruption; kubelet is stopped via SSH and the node's Ready condition leaves True; NHC reaches Remediating and the node's lease in medik8s-leases is held by `NodeHealthCheck-nhc-node-lease-test`; the NodeMaintenance CR is created only after that and reaches Running phase; its status.lastError contains "can't update or invalidate the lease because it is held by different owner: NodeHealthCheck-nhc-node-lease-test"; for the whole 180s Consistently window the CR stays Running, the lastError keeps naming the NHC and the lease stays with NHC; kubelet is restarted via SSH and the node becomes Ready again; NHC returns to Enabled; the same NodeMaintenance CR reaches Succeeded with the node cordoned (Unschedulable=true), the medik8s.io/drain and node.kubernetes.io/unschedulable NoSchedule taints, DrainProgress=100 and PendingPods empty; NMO then holds the node lease with holder node-maintenance and LeaseDurationSeconds 3600; the NodeMaintenance CR is deleted and fully removed; the node is uncordoned, untainted and Ready; no Lease remains in medik8s-leases (single list, expected empty); on teardown (even after a failed spec) the NHC CR and the NodeMaintenance CR are deleted, kubelet is restarted when the node is NotReady, the node returns to Ready, uncordoned and untainted, and the TestRemediation fixture is removed (best-effort, logged if incomplete)
### 21. Verify NHC Does Not Remediate a Worker Node Leased by NMO ([RHWA-1255](https://redhat.atlassian.net/browse/RHWA-1255), [OCP-65651](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-65651))

Puts a worker node under NMO maintenance -- so NMO holds the node's lease in
medik8s-leases -- and stops kubelet on it. While the lease is held, NHC must not
start remediating: it stays Enabled, the lease holder stays node-maintenance and no
TestRemediation CR is created for the whole window. Deleting the NodeMaintenance CR
hands the lease over: NHC starts remediating within the same window, creates the
node's TestRemediation CR and becomes the lease holder. Restarting kubelet ends the
remediation (the dummy template's Wait strategy never finishes on its own): the node
returns to Ready, NHC returns to Enabled, and the node's lease is released. Ported
from the Python `test_nmo_node_lease_on_worker`. The hand-over half is the positive
control proving the negative window was not vacuous: the same node with kubelet
still down does get remediated once maintenance ends. Maintenance blocks
remediation both through the lease and through the exclude-from-remediation label
NMO sets on the node; both are removed at hand-over, so the window shows NMO
maintenance as a whole blocking remediation, with the lease as the mechanism under
test. The NHC CR uses the TestRemediation dummy remediator (as the Python and the
NHC suite's merged specs do), not the Polarion plan's SNR template. Requires NMO
and NHC together plus SSH access to the nodes; skips when either operator, SSH or
enough eligible workers are missing, with every skip guard running before any
cluster state is mutated. Pre-existing NodeHealthCheck CRs are snapshotted before
the test deletes them and restored on teardown. Labelled `tier:interop`, so the
regular per-operator CI lanes exclude it.

- **Operators**: NMO v5.8.0+, NHC v5.8.0+ (node-lease interop)
- **Cluster**: MNO with at least 2 eligible worker nodes (Ready, schedulable, non-control-plane, hosting neither the NMO controller pod nor the SSH bastion); skipped otherwise
- **Environment**: Connected or disconnected, with SSH access to cluster nodes; the private key is auto-discovered from `$CLUSTER_PROFILE_DIR/ssh-privatekey`, `/home/kni/.ssh/id_rsa` or `$HOME/.ssh/id_rsa` (on Prow AWS, via the ssh-bastion step)
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="worker node leased by NMO" ./tests/nmo-operator/...`
- **Pass criteria**: An SSH key is available (skipped otherwise); the NMO deployment is Ready; the NodeHealthCheck CRD exists (skipped otherwise); the NHC deployment is Ready; at least 2 eligible worker nodes exist (skipped otherwise, before any cluster state is mutated); pre-existing NodeHealthCheck CRs are snapshotted and deleted; the TestRemediationTemplate and TestRemediation CRDs are Established, the TestRemediationTemplate CR and its ClusterRole/ClusterRoleBinding exist (objects that already existed are reused, not adopted); leftover TestRemediation CRs are deleted; stale NodeMaintenance CRs targeting the selected node are deleted; the NodeMaintenance CR is created and reaches Succeeded phase with the node cordoned (Unschedulable=true), the medik8s.io/drain NoSchedule taint applied, DrainProgress=100 and PendingPods empty; the node lease `node-<name>` exists in medik8s-leases held by node-maintenance with LeaseDurationSeconds 3600; the NodeHealthCheck CR is created with minHealthy 30%, 30s Ready=False/Unknown unhealthy conditions and the TestRemediation template, and reaches Enabled; kubelet is stopped on the node via SSH and the node's Ready condition leaves True; for the whole 63s window the NHC phase stays Enabled, the lease holder stays node-maintenance and no TestRemediation CR exists; the NodeMaintenance CR is deleted and fully removed; NHC reaches Remediating within 63s of the hand-over, a TestRemediation CR named after the node exists, and the lease holder contains `NodeHealthCheck-nhc-node-lease-test`; kubelet is restarted via SSH and the node becomes Ready again; NHC returns to Enabled within 60s; the node's own lease is released; a timeline report entry records when the node went NotReady, when the negative window ended, when the NodeMaintenance was deleted, when Remediating was observed, when the node was Ready again and the observed hand-over latency; on teardown (even after a failed spec) the NodeHealthCheck CR is deleted, the NodeMaintenance CR is deleted, kubelet is restarted whenever the spec attempted to stop it (regardless of the node's current Ready condition), the node returns to Ready, uncordoned and free of the maintenance taints on the reboot-scale budget, the TestRemediation fixture objects this run created are removed (best-effort, surfaced as report entries if incomplete), and the pre-existing NodeHealthCheck CRs are restored

### 22. Verify NHC Does Not Remediate a Control-Plane Node Leased by NMO ([RHWA-1255](https://redhat.atlassian.net/browse/RHWA-1255), [OCP-66801](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-66801))

Puts a control-plane node under NMO maintenance -- so NMO holds its lease in
medik8s-leases -- and stops kubelet on it. An NHC CR selecting control-plane nodes
(role label `node-role.kubernetes.io/master`) must not remediate the node while the
lease is held: it stays Enabled, the lease holder stays node-maintenance and no
TestRemediation CR is created for the whole window. Deleting the NodeMaintenance CR
hands the lease over: NHC starts remediating within the same window, creates the
node's TestRemediation CR and becomes the lease holder. Restarting kubelet ends the
remediation: the node returns to Ready, NHC returns to Enabled, and the node's lease
is released. Ported from the Python `test_nmo_node_lease_on_cp`; the scenario flow
is the worker variant's (entry 21) with the target and selector moved to
control-plane nodes. Maintaining a control-plane node is admitted by the
NodeMaintenance webhook only when etcd quorum stays safe, so the spec skips on
topologies where that cannot hold: single-replica clusters, fewer than three
control-plane nodes, or an etcd PDB not tolerating exactly one disruption; a missing
webhook fails the spec instead of skipping, since it is the guard preventing a
second control-plane drain. The target avoids the nodes hosting the NMO and NHC
controller pods and the SSH bastion: the maintenance drain evicts everything from
the target. Requires NMO
and NHC together plus SSH access to the nodes; skips when NHC, SSH, a safe topology
or an eligible master is missing (a not-Ready NMO deployment fails the spec), with
every skip guard running before any cluster state is mutated. Pre-existing NodeHealthCheck CRs are snapshotted
before the test deletes them and restored on teardown. Labelled `tier:interop`, so
the regular per-operator CI lanes exclude it.

- **Operators**: NMO v5.8.0+, NHC v5.8.0+ (node-lease interop, control-plane)
- **Cluster**: MNO with at least 3 control-plane nodes, an etcd PDB tolerating exactly one disruption and the NodeMaintenance webhook present; at least 2 eligible control-plane nodes carrying the master role label (Ready, schedulable, hosting neither the NMO nor the NHC controller pod nor the SSH bastion); skipped otherwise
- **Environment**: Connected or disconnected, with SSH access to cluster nodes; the private key is auto-discovered from `$CLUSTER_PROFILE_DIR/ssh-privatekey`, `/home/kni/.ssh/id_rsa` or `$HOME/.ssh/id_rsa` (on Prow AWS, via the ssh-bastion step)
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="control-plane node leased by NMO" ./tests/nmo-operator/...`
- **Pass criteria**: An SSH key is available (skipped otherwise); the NMO deployment is Ready; the NodeHealthCheck CRD exists (skipped otherwise); the NHC deployment is Ready; the cluster is not single-replica, has at least 3 control-plane nodes and the etcd PDB tolerates exactly one disruption (each skipped otherwise, all before any cluster state is mutated); the NodeMaintenance validating webhook is present (a missing webhook fails the spec -- it is the guard preventing a second control-plane drain); at least 2 eligible control-plane nodes carrying the master role label the NHC CR selects on exist (skipped otherwise, before any cluster state is mutated), and one of them is randomly selected as the target; pre-existing NodeHealthCheck CRs are snapshotted and deleted; the TestRemediationTemplate and TestRemediation CRDs are Established, the TestRemediationTemplate CR and its ClusterRole/ClusterRoleBinding exist (objects that already existed are reused, not adopted); leftover TestRemediation CRs are deleted; stale NodeMaintenance CRs targeting the selected node are deleted on the control-plane maintenance budget; the NodeMaintenance CR is created and reaches Succeeded phase with the node cordoned (Unschedulable=true), the medik8s.io/drain NoSchedule taint applied, DrainProgress=100 and PendingPods empty; the node lease `node-<name>` exists in medik8s-leases held by node-maintenance with LeaseDurationSeconds 3600; the NodeHealthCheck CR is created selecting on the master role label with minHealthy 30%, 30s Ready=False/Unknown unhealthy conditions and the TestRemediation template, and reaches Enabled; kubelet is stopped on the node via SSH and the node's Ready condition leaves True; for the whole 63s window the NHC phase stays Enabled, the lease holder stays node-maintenance and no TestRemediation CR exists; the NodeMaintenance CR is deleted and fully removed; NHC reaches Remediating within 63s of the hand-over, a TestRemediation CR named after the node exists, and the lease holder contains `NodeHealthCheck-nhc-node-lease-test`; kubelet is restarted via SSH and the node becomes Ready again; NHC returns to Enabled within 60s; the node's own lease is released; a timeline report entry records when the node went NotReady, when the negative window ended, when the NodeMaintenance was deleted, when Remediating was observed, when the node was Ready again and the observed hand-over latency; on teardown (even after a failed spec) the NodeHealthCheck CR is deleted, the NodeMaintenance CR is deleted, kubelet is restarted whenever the spec attempted to stop it (regardless of the node's current Ready condition), the node returns to Ready, uncordoned and free of the maintenance taints on the control-plane recovery budget (which also covers the node.kubernetes.io/unschedulable taint), the TestRemediation fixture objects this run created are removed (best-effort, surfaced as report entries if incomplete), and the pre-existing NodeHealthCheck CRs are restored
=======
### 23. Verify NMO Does Not Maintain a Control-Plane Node Leased by NHC ([OCP-66800](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-66800))

The control-plane variant of test 20: the NHC CR selects
node-role.kubernetes.io/master and remediates a master (kubelet stopped over SSH), so
NHC holds the node's lease in medik8s-leases, and a NodeMaintenance CR created for
that master must not complete -- it stays in Running phase with status.lastError
reporting that the lease is held by a different owner (the NHC). The NodeMaintenance
is created only after the NMO controller deployment is verified Ready, a check the
Python reference performs in this variant alone. When kubelet is restarted, remediation
ends, NHC returns to Enabled and releases the lease, and the same NodeMaintenance
completes and NMO takes over the lease; deleting it leaves no lease in the namespace.
That completion is the positive control proving NMO was functional throughout and
only the lease blocked it. Ported from the Python `test_nhc_node_lease_on_cp`. The
spec skips on topologies that cannot spare a control-plane node: a single-replica
control plane (SNO), fewer than 3 control-plane nodes, an etcd quorum PodDisruptionBudget that cannot be
assessed or does not tolerate exactly one disruption, or no eligible master after excluding
the NMO controller's and the SSH bastion's nodes -- the same guards as the
control-plane quorum test, because putting a master under maintenance must not
threaten etcd quorum. Requires both NMO and NHC plus SSH access to cluster nodes (oc
debug cannot restart a stopped kubelet).

- **Operators**: NMO v0.17.0+, NHC (node-lease interop, control-plane)
- **Cluster**: MNO with at least 3 control-plane nodes and a Ready, schedulable master hosting neither the NMO controller pod nor the SSH bastion (skipped otherwise)
- **Environment**: Connected or disconnected, with SSH access to cluster nodes; the private key is auto-discovered from `$CLUSTER_PROFILE_DIR/ssh-privatekey`, `/home/kni/.ssh/id_rsa` or `$HOME/.ssh/id_rsa` (on Prow AWS, via the ssh-bastion step)
- **Standalone**: `ginkgo --label-filter="operator:nmo" --focus="control-plane node leased by NHC" ./tests/nmo-operator/...`
- **Pass criteria**: An SSH key is available (skipped otherwise); the NMO deployment is Ready; the NodeHealthCheck CRD exists (skipped otherwise) and the NHC deployment is Ready; the control-plane topology is not SingleReplica (skipped otherwise); at least 3 control-plane nodes exist (skipped otherwise); the etcd quorum PodDisruptionBudget can be listed (a listing failure fails the spec) and exactly one is present tolerating exactly 1 disruption (skipped otherwise); a NodeMaintenance validating webhook is present; every pre-existing NodeHealthCheck CR is deleted; the TestRemediation fixture is created (both CRDs Established, template CR and RBAC present) and leftover TestRemediation CRs are removed; a Ready, schedulable control-plane node hosting neither the NMO controller pod nor the SSH bastion is selected (skipped when none eligible); stale NodeMaintenance CRs targeting it are deleted; the NHC CR selecting node-role.kubernetes.io/master (minHealthy 30%, 30s Ready False/Unknown conditions, TestRemediationTemplate remediator) is created and reaches Enabled before the disruption; kubelet is stopped via SSH and the node's Ready condition leaves True; NHC reaches Remediating and the node's lease in medik8s-leases is held by `NodeHealthCheck-nhc-node-lease-test`; the NMO controller deployment is verified Ready; the NodeMaintenance CR is created only after that and reaches Running phase; its status.lastError contains "can't update or invalidate the lease because it is held by different owner: NodeHealthCheck-nhc-node-lease-test"; for the whole 180s Consistently window the CR stays Running, the lastError keeps naming the NHC and the lease stays with NHC; kubelet is restarted via SSH and the node becomes Ready again; NHC returns to Enabled; the same NodeMaintenance CR reaches Succeeded within the control-plane budget with the node cordoned (Unschedulable=true), the medik8s.io/drain and node.kubernetes.io/unschedulable NoSchedule taints, DrainProgress=100 and PendingPods empty; NMO then holds the node lease with holder node-maintenance and LeaseDurationSeconds 3600; the NodeMaintenance CR is deleted and fully removed; the node is uncordoned, untainted and Ready; no Lease remains in medik8s-leases (single list, expected empty); on teardown (even after a failed spec) the NHC CR and the NodeMaintenance CR are deleted, kubelet is restarted when the node is NotReady, the node returns to Ready, uncordoned and untainted, and the TestRemediation fixture is removed (best-effort, logged if incomplete)
