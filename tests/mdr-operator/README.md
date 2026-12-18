# MDR Operator Post-Deployment Tests

Automated tests validating the Machine Deletion Remediation (MDR) operator
deployment, OLM metadata, and security posture.

The shared FBC upgrade scenario is documented in
[`../../docs/fbc-upgrades.md`](../../docs/fbc-upgrades.md). It preserves the remediation
template and proves Machine replacement before and after upgrade.

## Prerequisites

- OpenShift cluster with MDR operator installed via OLM
- `KUBECONFIG` set with cluster-admin access
- MDR installed in `openshift-workload-availability` namespace

## Running

```bash
ginkgo --label-filter="mdr" ./tests/mdr-operator/...
```

Or via the test runner:

```bash
export KUBECONFIG=/path/to/kubeconfig
export ECO_TEST_FEATURES="mdr-operator"
make run-tests
```

## Tests

### 1. Verify Machine Deletion Remediation Operator Pod Is Running ([OCP-65767](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-65767))

Validates that MDR controller-manager pods are in Running state and the
pod count matches the expected replica count (1). Filters
pods by deployment ownership to avoid counting unrelated pods with the
same label selector.

- **Operators**: MDR v0.7.0+
- **Cluster**: Any topology (MNO or SNO)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="mdr" --focus="pod is running" ./tests/mdr-operator/...`
- **Pass criteria**: All MDR pods Running, count matches expected replica count (1)

### 2. Verify MDR CSV Has Required Annotations ([OCP-70221](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-70221))

Validates that the active MDR ClusterServiceVersion (in Succeeded phase)
has all required OLM infrastructure annotations with expected values.

- **Operators**: MDR v0.7.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="mdr" --focus="CSV has required annotations" ./tests/mdr-operator/...`
- **Pass criteria**: All required annotations present with correct values (disconnected, fips-compliant, proxy-aware, tls-profiles, cnf, cni, csi, token-auth-aws/azure/gcp, suggested-namespace)

### 3. Verify MDR Controller Manager Has Correct Number of Replicas ([OCP-89624](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-89624))

Validates that the MDR deployment has the expected replica count (1),
all replicas are ready, and each pod is assigned to a node. Skipped on
SNO clusters.

- **Operators**: MDR v0.7.0+
- **Cluster**: Multi-node only (skips on SNO)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="mdr" --focus="correct number of replicas" ./tests/mdr-operator/...`
- **Pass criteria**: spec.replicas == 1, status.readyReplicas == 1, pod assigned to a node

### 4. Verify MDR Container Runs as Non-Root User ([OCP-89625](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-89625))

Validates that the MDR manager container enforces a restricted security
context: runAsNonRoot at pod level, runAsUser is not UID 0 when set,
allowPrivilegeEscalation=false, capabilities.drop=ALL,
readOnlyRootFilesystem=true, and seccompProfile=RuntimeDefault (at
container or pod level). Only checks the `manager` container.

- **Operators**: MDR v0.7.0+
- **Cluster**: Any topology
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="mdr" --focus="runs as non-root" ./tests/mdr-operator/...`
- **Pass criteria**: Pod runAsNonRoot=true; expected manager container exists; manager container runAsUser != 0; allowPrivilegeEscalation=false; readOnlyRootFilesystem=true; capabilities.drop=[ALL]; seccomp profile RuntimeDefault

## Condition Tests

### 5. Verify MDR Conditions With NHC Timed-Out Annotation ([OCP-65763](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-65763))

Creates an MDR CR with the `remediation.medik8s.io/nhc-timed-out` annotation.
Verifies that the Processing and Succeeded conditions have reason
`RemediationStoppedByNHC`, and that the controller log contains the
"NHC time out annotation found, stopping remediation" message.

- **Operators**: MDR v0.7.0+
- **Cluster**: Any topology (MNO or SNO)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="mdr" --focus="nhc-timed-out annotation" ./tests/mdr-operator/...`
- **Pass criteria**: Processing reason=RemediationStoppedByNHC; Succeeded reason=RemediationStoppedByNHC; controller log contains remediation-stopped message; MDR controller pod running after test


### 6. Verify MDR Conditions With Non-Existent Node ([OCP-66137](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-66137))

Creates an MDR CR named `non-existent-node`. Verifies that the Processing and
Succeeded conditions have status=False and reason
`RemediationCannotStartNodeNotFound`. Guards against accidental real fencing
by asserting the node name does not exist in the cluster before creating the CR.

- **Operators**: MDR v0.7.0+
- **Cluster**: Any topology (MNO or SNO)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="mdr" --focus="non-existent node" ./tests/mdr-operator/...`
- **Pass criteria**: Node name confirmed absent from cluster; Processing status=False reason=RemediationCannotStartNodeNotFound; Succeeded status=False reason=RemediationCannotStartNodeNotFound; MDR controller pod running after test

### 7. Verify MDR Conditions With Control-Plane Node ([OCP-66351](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-66351))

Creates an MDR CR named after a random control-plane node. On baremetal,
control-plane Machines have no controller owner and MDR sets
RemediationCannotStartNoControllerOwner. Skipped on cloud platforms where
CPMS gives control-plane Machines a controller owner, causing MDR to start
Machine deletion (destructive).

- **Operators**: MDR v0.7.0+
- **Cluster**: Any topology (MNO or SNO), baremetal only
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="mdr && platform:baremetal" --focus="control-plane node name" ./tests/mdr-operator/...`
- **Pass criteria**: Processing status=False reason=RemediationCannotStartNoControllerOwner; Succeeded status=False reason=RemediationCannotStartNoControllerOwner; MDR controller pod running after test

### 8. Verify PermanentNodeDeletionExpected Condition With Control-Plane Node ([OCP-66317](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-66317))

Creates an MDR CR for a control-plane node and verifies the
`PermanentNodeDeletionExpected` condition on baremetal: status=False,
reason=KeepsNodeName, message confirms node name is preserved.
Skipped on cloud platforms (same reason as test 7).

- **Operators**: MDR v0.7.0+
- **Cluster**: Any topology (MNO or SNO), baremetal only
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="mdr && platform:baremetal" --focus="PermanentNodeDeletionExpected" ./tests/mdr-operator/...`
- **Pass criteria**: PermanentNodeDeletionExpected status=False reason=KeepsNodeName message="...NOT expected to have a new name"; MDR controller pod running after test

## Negative Validation Tests

### 9. Verify MDRT With Invalid Values Is Rejected ([OCP-60889](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-60889))

Validates that the API server rejects MachineDeletionRemediationTemplate CRs
with invalid metadata. First attempts creation with a non-existent namespace
(`mdr-test-nonexistent-ns`), then with an invalid name (`-1-invalid-value`)
that violates RFC 1123 subdomain rules.

- **Operators**: MDR v0.7.0+
- **Cluster**: Any topology (MNO or SNO)
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="mdr" --focus="invalid values" ./tests/mdr-operator/...`
- **Pass criteria**: MDRT with non-existent namespace rejected with NotFound error; MDRT with invalid name rejected with Invalid error (k8serrors.IsInvalid)

## Destructive Tests -- NHC-Triggered Remediation

Tests that stop kubelet on a worker node, let NHC detect the unhealthy node
and trigger MDR remediation. MDR deletes the Machine object and the cloud
provider provisions a new VM. The node is re-created (new creation timestamp).

### Prerequisites (Remediation)

- MDR and NHC operators installed
- Cloud platform with MachineAPI (AWS, Azure, GCP, vSphere). Skips on baremetal/None
- At least 2 Ready worker nodes (target + spare for cluster schedulability)
- `KUBECONFIG` set with cluster-admin access

### 10. MDR Remediation with Condition Transitions ([OCP-66138](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-66138))

Stops kubelet on a worker node. NHC detects the unhealthy node and creates
an MDR CR via the MDR template. Verifies the MDR CR status conditions
transition correctly (Processing=True/RemediationStarted,
Succeeded=Unknown/RemediationStarted) during active remediation. MDR deletes
the Machine, the cloud provider provisions a new VM, and the replacement
node joins the cluster.

- **Operators**: MDR v0.7.0+, NHC v0.12.0+
- **Cluster**: Multi-node (2+ workers), cloud platform
- **Environment**: Connected or disconnected
- **Standalone**: `ginkgo --label-filter="mdr && disruption:destructive" --focus="Processing and Succeeded conditions" ./tests/mdr-operator/...`
- **Pass criteria**: Processing=True with RemediationStarted reason, Succeeded=Unknown with RemediationStarted reason, replacement node Ready

## Observability Tests

### 11. Verify MDR Must-Gather Collects Diagnostic Data ([OCP-62581](https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-62581))

Creates a MachineDeletionRemediationTemplate and a MachineDeletionRemediation CR
so the archive has MDR resources to collect, runs `oc adm must-gather` with the
medik8s image, and validates the collected output. The remediation CR is named
`mdr-must-gather-nonexistent-node`; MDR treats a remediation's name as the node
it targets, so the test asserts no such node exists before creating it, which
keeps the spec non-destructive.

- **Operators**: MDR v0.7.0+
- **Cluster**: Any topology (MNO or SNO)
- **Storage**: None
- **Environment**: Connected (must-gather image must be pullable), or disconnected with `MUST_GATHER_IMAGE` set to a mirrored reference
- **Labels**: `disruption:nondestructive`, `platform:any`, `component:controller`, `tier:acceptance`, `frequency:weekly`
- **Env vars (optional, has default)**: `MUST_GATHER_IMAGE` (overrides the default medik8s must-gather image)
- **Standalone**: `ginkgo --label-filter="mdr" --focus="collects MDR data" ./tests/mdr-operator/...`
- **Pass criteria**: MDR deployment Ready; node name `mdr-must-gather-nonexistent-node` confirmed absent from the cluster; MDRT and MDR CRs created; cluster has at least one node; at least one Running MDR controller pod found; `oc adm must-gather` exits successfully; collected output contains a node YAML under `cluster-scoped-resources/core/nodes` for every cluster node, both MDR CRD definitions (`machinedeletionremediations` and `machinedeletionremediationtemplates`), the MDRT CR YAML under its API-group resource path, the MDR CR YAML under its API-group resource path, at least one YAML under `namespaces/openshift-machine-api/`, the controller pod's own `<pod>.yaml`, and a **non-empty** log for the controller's `manager` container; after the test fixtures are deleted, exactly one non-terminating MDR controller pod is Running with all containers Ready

### 12. Verify the MDR Webhook Rejects MachineDeletionRemediation Creates Outside Trusted Namespaces ([RHWA-2453](https://redhat.atlassian.net/browse/RHWA-2453))

Covers the trusted-namespace security boundary from machine-deletion-remediation
(CVE-2026-133354 / RHSB-2026-022, the OLMv0 role-aggregation privilege
escalation). Two specs prove the admission layer end to end: the remediation
validating webhook `vmachinedeletionremediation.kb.io` - the enforcement of
record in the webhook-only fix - rejects a foreign-namespace create
synchronously, so the CR never reaches etcd. One spec targets the fake node
`mdr-boundary-fake-node` (proven not to exist first); the other targets a
real, Ready cluster node - the shape MachineHealthCheck would actually create
when it triggers MDR. There is deliberately no controller-side gate behind
the webhook, so a foreign CR that lands despite admission is processed by the
pre-existing controller; testing that would test the accepted risk, not the
fix. Full
specification: [docs/TESTCASES/rhwa-2453-mdr-namespace-boundary.md](../../docs/TESTCASES/rhwa-2453-mdr-namespace-boundary.md).

- **Operators**: MDR candidate build containing machine-deletion-remediation PR #234
- **Cluster**: Any topology; the fake-node spec needs nothing, the real-node spec picks a Ready node at runtime (worker preferred)
- **Environment**: Connected or disconnected; no NHC, SSH or storage needed
- **Destructive**: No on a fixed build — both creates are denied synchronously and nothing reaches etcd; the fake-node spec is safe even without the webhook (only a `NodeNotFound` error is reachable), the real-node spec runs only after the `BeforeAll` guard confirms the webhook is registered
- **Watching it**: `tools/watch/medik8s-webhook-logs.sh mdr` shows the validator invocation and `Admission denied` lines in the pod logs and the admission decision in the kube-apiserver audit log -- see [tools/watch](../../tools/watch/README.md)
- **Standalone**: `ginkgo -v --always-emit-ginkgo-writer --label-filter="operator:mdr && stability:candidate" --focus="MDR Security - Namespace Boundary" ./tests/mdr-operator/...`
- **Pass criteria**: Foreign-namespace creates for both the fake node and a real cluster node are rejected by `vmachinedeletionremediation.kb.io` with the boundary message (asserted through rendering-independent substrings) and are never persisted; the `BeforeAll` build guard fails fast on a build or deployment that predates or disables the webhook; cleanup removes the generated namespaces
