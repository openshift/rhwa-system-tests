# Role Admission suite

Cross-operator security tests for the workload-availability remediation
operators: FAR, SNR, SBR and MDR. This suite lives outside the per-operator
directories because its specs exercise all four operators in one run.

## Trusted Namespace Boundary ([RHWA-2453](https://redhat.atlassian.net/browse/RHWA-2453))

A remediation CR (`FenceAgentsRemediation`, `SelfNodeRemediation`,
`StorageBasedRemediation`, `MachineDeletionRemediation`) must only be honored
when it is created in the operator's trusted namespaces. The remediation
operators deploy **no trusted-namespace admission webhook**: the API server
accepts a CR in any namespace, and enforcement is the controller-side gate
that runs before the real reconciler. (FAR keeps its pre-existing
*spec-validation* webhook; the operator table's minimal spec satisfies it.)
A tenant with namespace `edit` can still create a remediation CR in their own
namespace, but every controller must ignore it instead of acting on it with
cluster-wide privileges.

Two specs cycle through the four operators one at a time, creating each
operator's CR in a generated foreign namespace:

1. **Fake node** (non-destructive, `reportxml.ID("2453")`) — the CRs name the
   nonexistent node `incorrect-node-name`. Per operator: the create must
   succeed (proving no trusted-namespace webhook blocks it), the controller
   must log its `Ignoring <Kind> in untrusted namespace` denial naming the CR,
   and the CR must never gain a finalizer or status conditions.
2. **Real node** (destructive, nightly) — the same cycle naming a real master
   node (gated on ≥3 Ready masters), additionally verifying the node stays
   Ready with an unchanged boot ID and no remediation taints. On a regressed
   build a controller honors the foreign CR and reboots, taints, fences or
   Machine-deletes the target — the regression signal.

Each CR's YAML and each controller's denial line are printed through
`GinkgoWriter`: emitted on failure, or on passing runs with
`-ginkgo.always-emit-ginkgo-writer`.

Full specification: [docs/TESTCASES/rhwa-2453.md](../../docs/TESTCASES/rhwa-2453.md).

- **Operators**: FAR, SNR, SBR and MDR candidate builds containing the
  controller-side trusted-namespace gate, all installed in
  `openshift-workload-availability` (see [Running without
  SBR](#running-without-sbr-older-rhwa-versions) for older RHWA versions
  without SBR)
- **SBR setup is self-provisioned**: SBR's remediation controller runs in the
  **sbr-agent DaemonSet**, not its controller-manager, and that DaemonSet only
  exists while a `StorageBasedRemediationConfig` CR does. When no agent pods
  are Running, `BeforeAll` creates the default SBRC with
  `spec.sharedStorageClass` set to the first RWX-compatible StorageClass it
  finds (fs mode requires shared storage) and `spec.detectOnlyMode: Enabled`
  (the agent keeps watching `StorageBasedRemediation` CRs — all the specs
  need — but skips the watchdog pre-flight check, which SNR's agent would
  otherwise hold busy on the same nodes), waits up to 15 minutes for the
  DaemonSet to roll, and deletes the config in cleanup; a pre-existing config
  named `config` that cannot roll (a leftover from an aborted run) is
  repaired to exactly these two fields.
- **Cluster**: spec 1 any topology (targets a fake node); spec 2 needs 3+
  Ready masters
- **Environment**: connected or disconnected; no NHC or SSH. Full SBR
  agent-side coverage needs an RWX-compatible StorageClass (see
  [SBR without RWX](#sbr-without-rwx-shared-storage)); otherwise the suite
  falls back to the manager-side SBR boundary, or omit SBR with
  `ROLE_ADMISSION_SKIP_SBR=true`

### Running it

```bash
export KUBECONFIG=/absolute/path/to/kubeconfig
export ECO_TEST_FEATURES=role_admission
export ECO_TEST_LABELS='role-admission'
export WORKLOAD_IMAGE=registry.access.redhat.com/ubi9/ubi-minimal:latest

scripts/test-runner.sh
```

To run non-destructive spec 1 only, add `&& disruption:nondestructive` to
`ECO_TEST_LABELS`. Or invoke ginkgo directly:

```bash
ginkgo -v --label-filter="role-admission" \
    --focus="Trusted Namespace Boundary" ./tests/role_admission/...
```

While it runs, `tools/watch/medik8s-controller-logs.sh` is the live signal: it
tails all four controllers at once and greps for exactly the denial pattern
(`Ignoring <Kind> in untrusted namespace`), so each line that scrolls by is a
controller acknowledging it ignored a foreign-namespace CR — silence from an
operator whose CR was just created is the regression signal. Complement it
with `tools/watch/snr-watch.sh --loop` for cluster state (foreign-namespace
CRs, and the real target staying Ready); run `tools/node-preflight.sh` first
to confirm the cluster is healthy.

### SBR without RWX shared storage

The SBR remediation reconciler runs in the `sbr-agent` DaemonSet, which the
operator only deploys when a `StorageBasedRemediationConfig` exists **and**
its shared-storage PVC can bind — the config controller refuses to create the
DaemonSet without an RWX-capable StorageClass. On clusters that have no RWX
storage (for example IBM ROKS with VPC block classes only) the agent cannot
roll, so `StorageBasedRemediation` CRs have no controller at all and their
boundary is vacuously enforced.

Rather than failing the whole suite there, the SBR leg falls back to the
**manager-side** `StorageBasedRemediationConfig` boundary: the config
controller in the controller-manager carries the same trusted-namespace gate
and runs on every cluster, and a foreign config would otherwise make the
manager create PVCs, RBAC and DaemonSets inside the tenant namespace. On
clusters with RWX storage (or a pre-deployed agent) the full agent-side
`StorageBasedRemediation` leg runs as before.

### Running without SBR (older RHWA versions)

Older RHWA versions may not include SBR at all. Set
`ROLE_ADMISSION_SKIP_SBR=true` to omit SBR entirely from both specs:

- no SBR controller-manager deployment readiness check,
- no `StorageBasedRemediationConfig` / sbr-agent setup (nothing is created),
- no SBR leg in the operator cycle (no `StorageBasedRemediation` or
  `StorageBasedRemediationConfig` CRs).

The failure-report dump still lists the SBR CRD, but that is harmless:
k8sreporter tolerates a missing CRD (it writes a "Failed to fetch" line into
the dump and continues).

The FAR, SNR and MDR legs run unchanged, and the spec titles (which name all
four operators) stay as they are. The default — env var unset — keeps the
current four-operator behaviour, so nothing changes for existing runs:

```bash
export KUBECONFIG=/absolute/path/to/kubeconfig
export ROLE_ADMISSION_SKIP_SBR=true
ginkgo -v --label-filter="role-admission" \
    --focus="Trusted Namespace Boundary" ./tests/role_admission/...
```
