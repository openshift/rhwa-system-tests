package nmoparams

import "time"

const (
	// Label is the operator name used in the suite-level Labels array.
	Label = "nmo"
	// DefaultPollInterval is the polling interval used with Eventually calls.
	DefaultPollInterval = 5 * time.Second

	// ExpectedReplicas defines the expected number of replicas for NMO controller manager.
	// NMO always runs a single replica regardless of cluster topology (MNO or SNO).
	ExpectedReplicas = int32(1)

	// ManagerContainerName is the name of the main controller container in the NMO pod.
	ManagerContainerName = "manager"

	// OperatorDeploymentName is the name of the NMO operator controller manager deployment.
	OperatorDeploymentName = "node-maintenance-operator-controller-manager"

	// ControllerPodLabelKey is the label key on NMO controller-manager pods.
	ControllerPodLabelKey = "control-plane"
	// OperatorControllerPodLabel is the label value on NMO controller-manager pods.
	OperatorControllerPodLabel = "controller-manager"
	// OperatorControllerPodLabelSelector is the label selector string to filter NMO controller pods.
	// NMO's upstream pod template only defines control-plane=controller-manager (no app.kubernetes.io/name).
	// It is not NMO-specific: every RHWA operator carries it in the shared operator namespace, so
	// callers must also filter by OperatorDeploymentName.
	OperatorControllerPodLabelSelector = ControllerPodLabelKey + "=" + OperatorControllerPodLabel

	// ExpectedPriorityClassName is the priorityClassName that NMO controller pods must have.
	// Matches the Python NMO_PRIORITY_CLASS_NAME and the value set by the upstream operator
	// bundle (manager manifest and CSV).
	ExpectedPriorityClassName = "system-cluster-critical"

	// CSVNamePattern is the substring used to match the NMO operator ClusterServiceVersion by name.
	CSVNamePattern = "node-maintenance-operator"

	// MaintenanceTimeout is the maximum wait for a NodeMaintenance CR to reach Succeeded phase.
	MaintenanceTimeout = 5 * time.Minute
	// MaintenanceRunningTimeout is the maximum wait for a NodeMaintenance on a NotReady
	// node to reach the Running phase. The drain cannot complete while the node is
	// NotReady, so Running -- not Succeeded -- is the expected phase (Python reference:
	// 180s).
	MaintenanceRunningTimeout = 3 * time.Minute
	// NodeNotReadyTimeout is the maximum wait for a node's Ready condition to become
	// Unknown after its kubelet is stopped (Python reference default: 300s).
	NodeNotReadyTimeout = 5 * time.Minute
	// RebootTimeout is the maximum wait for a node to recover after reboot.
	RebootTimeout = 10 * time.Minute
	// UncordonTimeout is the maximum wait for a node to become schedulable after maintenance ends.
	UncordonTimeout = 2 * time.Minute
	// CRDeletionTimeout is the maximum wait for test-created objects (NodeMaintenance CRs,
	// drain feedback fixtures) to be deleted during cleanup.
	CRDeletionTimeout = 2 * time.Minute
	// ScheduleCheckTimeout is the timeout for verifying pod scheduling behavior on cordoned nodes.
	ScheduleCheckTimeout = 30 * time.Second
	// RunOnNodeTimeout is the timeout for running commands on a node via oc debug.
	RunOnNodeTimeout = 2 * time.Minute
	// NMOControllerRescheduleTimeout is the maximum wait for the NMO controller pod to
	// run again, containers ready, on a different node after its node entered maintenance.
	NMOControllerRescheduleTimeout = 5 * time.Minute
	// SSHTimeout is the timeout for a single SSH command run against a cluster node.
	SSHTimeout = 30 * time.Second

	// DrainProgressComplete is the DrainProgress value indicating all pods have been evicted.
	DrainProgressComplete = 100

	// DrainTaintKey is the taint key applied by NMO to nodes under maintenance.
	DrainTaintKey = "medik8s.io/drain"

	// LeaseNamespace is the namespace where NMO creates maintenance leases (medik8s/common default).
	LeaseNamespace = "medik8s-leases"
	// LeaseHolderIdentity is the identity string set on maintenance leases by the NMO controller.
	LeaseHolderIdentity = "node-maintenance"
	// LeaseDurationSeconds is the expected lease duration set by the NMO controller.
	LeaseDurationSeconds = int32(3600)

	// EventReasonBeginMaintenance is emitted when a NodeMaintenance CR is created.
	EventReasonBeginMaintenance = "BeginMaintenance"
	// EventReasonSucceedMaintenance is emitted when drain completes successfully.
	EventReasonSucceedMaintenance = "SucceedMaintenance"
	// EventReasonRemovedMaintenance is emitted when a NodeMaintenance CR is deleted.
	EventReasonRemovedMaintenance = "RemovedMaintenance"

	// EventTimeout is the maximum wait for a Kubernetes event to appear.
	EventTimeout = 3 * time.Minute
	// LeaseTimeout is the maximum wait for a maintenance lease to appear or be deleted.
	LeaseTimeout = 1 * time.Minute

	// CRDGroup is the API group for NodeMaintenance CRs.
	CRDGroup = "nodemaintenance.medik8s.io"
	// CRDVersion is the API version for NodeMaintenance CRs.
	CRDVersion = "v1beta1"
	// KindNodeMaintenance is the Kind for NodeMaintenance CRs.
	KindNodeMaintenance = "NodeMaintenance"

	// ValidReason is a well-formed spec.reason value for negative tests where the reason must be valid.
	ValidReason = "system-tests negative validation (RHWA-1251)"

	// InvalidNodeName is a node name that does not exist on any cluster; used to trigger the NMO
	// validating webhook's node-existence check.
	InvalidNodeName = "invalid-node"
	// InvalidNodeNMName is the NodeMaintenance CR name used by the invalid-node test (OCP-29598).
	InvalidNodeNMName = "nodemaintenance-invalid-node"
	// IncorrectFormatNMName is the NodeMaintenance CR name used by the integer-reason test (OCP-52834).
	IncorrectFormatNMName = "node-maintenance-incorrect-format-data"
	// IncorrectFormatReason is an integer sent in the string-typed spec.reason field to trigger
	// the API server's schema type-validation error (OCP-52834).
	IncorrectFormatReason = int64(0)
	// MalformedNMName is an intentionally invalid metadata.name rejected by the API server's
	// RFC 1123 name validation (OCP-52834).
	MalformedNMName = "%!incorrect_character"

	// WebhookInvalidNodeNameFmt is the NMO webhook rejection message for a non-existent node.
	// Format with the offending node name.
	WebhookInvalidNodeNameFmt = "invalid nodeName, no node with name %s found"
	// SchemaReasonTypeMsg is the API server schema-validation substring for an integer spec.reason.
	SchemaReasonTypeMsg = `must be of type string: "integer"`
	// SchemaBadNameMsg is the API server validation substring for a metadata.name with invalid characters.
	SchemaBadNameMsg = "must start and end with an alphanumeric character"

	// QuorumReason is the spec.reason value used by the control-plane etcd-quorum test.
	QuorumReason = "system-tests control-plane quorum validation (RHWA-1251)"
	// NotReadyReason is the spec.reason set on the NodeMaintenance CR created for the
	// NotReady-node maintenance test (OCP-71186).
	NotReadyReason = "system-tests not-ready node maintenance validation (RHWA-1252)"

	// EtcdNamespace is the namespace holding the etcd quorum PodDisruptionBudget.
	// The NMO webhook lists the single PDB here to assess control-plane quorum.
	EtcdNamespace = "openshift-etcd"
	// MinControlPlaneNodesForQuorum is the minimum number of control-plane nodes
	// required to exercise the etcd-quorum guard (a real quorum needs 3 members).
	MinControlPlaneNodesForQuorum = 3
	// ExpectedQuorumDisruptions is the etcd PDB DisruptionsAllowed value the
	// control-plane quorum test requires before starting: exactly one, i.e. a 3-member
	// etcd control plane that tolerates a single disruption. Larger etcd (5 members)
	// tolerates more, so a single maintenance would not exhaust quorum and the test
	// does not apply.
	ExpectedQuorumDisruptions = int32(1)
	// QuorumExhaustedDisruptions is the etcd PDB DisruptionsAllowed value expected
	// once a control-plane node is under maintenance: the single allowed disruption
	// has been consumed, so no further control-plane disruption may be admitted.
	QuorumExhaustedDisruptions = int32(0)
	// ControlPlaneMaintenanceTimeout is the maximum wait for a control-plane
	// NodeMaintenance to reach Succeeded. Control-plane drains are slower than
	// worker drains. It is also used for control-plane teardown, which must cover
	// uncordon, drain-taint removal and finalizer processing.
	ControlPlaneMaintenanceTimeout = 10 * time.Minute
	// QuorumUpdateTimeout is the maximum wait for the etcd PDB to reflect that a
	// control-plane node under maintenance has consumed the allowed disruption.
	QuorumUpdateTimeout = 3 * time.Minute
	// WebhookMsgQuorumViolation is the substring emitted by the NMO admission
	// webhook when a second control-plane NodeMaintenance would violate etcd quorum.
	// Verified against node-maintenance-operator errorControlPlaneQuorumViolation,
	// identical from tag v0.18.0 through the pinned v0.21.0 (see go.mod).
	WebhookMsgQuorumViolation = "will violate etcd quorum"

	// MinWorkerNodesForMaintenance is the minimum number of schedulable worker nodes
	// required by the destructive collision tests: one node is put under real
	// maintenance while at least one other remains available (for cluster health and,
	// in the name-duplication test, as the distinct target of the rejected second CR).
	MinWorkerNodesForMaintenance = 2

	// DuplicateNMName is the NodeMaintenance CR name reused by the name-duplication
	// collision test (OCP-29632); both the first CR and the rejected second CR share it.
	DuplicateNMName = "node-maintenance-test"
	// FirstNMName is the first NodeMaintenance CR name in the same-node collision test (OCP-29630).
	FirstNMName = "first-node-maintenance"
	// SecondNMName is the rejected second NodeMaintenance CR name in the same-node collision test (OCP-29630).
	SecondNMName = "second-node-maintenance"

	// CollisionReason is the spec.reason set on NodeMaintenance CRs created by the collision tests.
	CollisionReason = "system-tests collision validation (RHWA-1251)"

	// NMResourceQualified is the resource.group identifier the API server uses in
	// AlreadyExists errors for NodeMaintenance CRs (`<resource> "<name>" already exists`).
	// It is also the full CRD name (plural.group), so the must-gather test uses it both to
	// locate the collected CRD yaml and as the string that yaml must contain.
	NMResourceQualified = "nodemaintenances.nodemaintenance.medik8s.io"

	// MustGatherTimeout is how long to allow `oc adm must-gather` to run. The image itself
	// comes from mustgather.ImageEnvVar / mustgather.DefaultImage, shared across suites.
	MustGatherTimeout = 10 * time.Minute

	// NMNamePrefix prefixes the NodeMaintenance CR names created by the must-gather and
	// NotReady-node tests; the target node name is appended, matching the Polarion plan's
	// `nodemaintenance-worker-0-0` and the Python's `node-maintenance-<node>`.
	NMNamePrefix = "node-maintenance-"
	// MustGatherReason is the spec.reason recorded on that CR.
	MustGatherReason = "system-tests must-gather validation (RHWA-1251)"

	// EvictionNMNamePrefix prefixes the NodeMaintenance CR name created by the NMO pod
	// eviction test (OCP-29600); the target node name is appended.
	EvictionNMNamePrefix = "pod-eviction-"
	// EvictionReason is the spec.reason recorded on that CR.
	EvictionReason = "system-tests NMO pod eviction validation (RHWA-1252)"

	// UnschedulableTaintKey is the taint the node controller applies to a cordoned node.
	// The must-gather test asserts it alongside DrainTaintKey on the collected node yaml.
	UnschedulableTaintKey = "node.kubernetes.io/unschedulable"
	// ControllerLogEvictedText is the message the NMO controller logs once a drain has evicted
	// every pod. The "were" matters: the controller also logs "Not all pods evicted" on the
	// failure path, so the shorter phrase would match a failed drain.
	ControllerLogEvictedText = "all pods were evicted"
	// ControllerLogFileName is the file name must-gather uses for a container's current log.
	ControllerLogFileName = "current.log"

	// FeedbackNMNamePrefix prefixes the NodeMaintenance CR name created by the drain feedback
	// test; the target node name is appended, matching the Python's node-maintenance-<node>.
	// Same value as MustGatherNMNamePrefix, which both tests derive from the Python; kept
	// separate so each test's CR naming stays independent.
	FeedbackNMNamePrefix = "node-maintenance-"

	// FeedbackReason is the spec.reason recorded on the drain feedback test's CR.
	FeedbackReason = "system-tests drain feedback validation (RHWA-1252)"

	// FeedbackDeploymentName is the drain feedback test's workload Deployment, pinned to
	// the node going under maintenance.
	FeedbackDeploymentName = "nmo-drain-feedback"
	// FeedbackPdbName is the PodDisruptionBudget that blocks the drain feedback workload's
	// eviction, holding the drain open.
	FeedbackPdbName = "nmo-drain-feedback-pdb"
	// FeedbackPodLabelKey is the label key on the drain feedback workload pod.
	FeedbackPodLabelKey = "app"
	// FeedbackPodLabelValue is the label value selecting the drain feedback workload pod.
	FeedbackPodLabelValue = "nmo-drain-feedback"
	// FeedbackPodLabelSelector is the label selector string for the drain feedback workload.
	FeedbackPodLabelSelector = FeedbackPodLabelKey + "=" + FeedbackPodLabelValue

	// SNRConflictReason is the spec.reason set on the NodeMaintenance CR created by the
	// NMO+SNR conflict test (OCP-69928).
	SNRConflictReason = "system-tests SNR conflict validation (RHWA-1252)"

	// SNRCRDName is the full CRD name for SelfNodeRemediationConfig. The conflict test
	// uses it to detect that SNR is installed: the spec requires both NMO and SNR, so it
	// skips on clusters where the CRD is absent rather than failing. Mirrors
	// snrparams.SNRCRDName (suites do not import each other's params packages).
	SNRCRDName = "selfnoderemediationconfigs.self-node-remediation.medik8s.io"

	// SNRAgentDaemonSetName is the name of the SNR agent DaemonSet the conflict test
	// expects to be deployed once SNR is installed.
	SNRAgentDaemonSetName = "self-node-remediation-ds"
	// SNRAgentPodLabelSelector selects SNR agent DaemonSet pods by label, never by name
	// prefix. It matches the labels on the self-node-remediation-ds pod template and
	// mirrors snrparams.DaemonSetPodLabelSelector.
	SNRAgentPodLabelSelector = "app.kubernetes.io/name=self-node-remediation,app.kubernetes.io/component=agent"

	// ExcludeRemediationLabel is applied by NMO to a node while it is under maintenance.
	// SNR's agent DaemonSet excludes labelled nodes through a required node affinity, so
	// the agent pod leaves the node and SNR will not remediate it.
	ExcludeRemediationLabel = "remediation.medik8s.io/exclude-from-remediation"

	// SNRAgentPodEvictionTimeout is the maximum wait for the SNR agent pod to disappear
	// from a node that entered NMO maintenance (the Python suite allowed 60s per pod).
	SNRAgentPodEvictionTimeout = 2 * time.Minute
	// SNRAgentPodAbsenceWindow is how long the SNR agent pod must stay off a node that
	// is under maintenance.
	SNRAgentPodAbsenceWindow = 1 * time.Minute
	// SNRAgentPodTimeout is the maximum wait for a ready SNR agent pod to appear on a
	// node: before maintenance starts (baseline) and after maintenance ends (return).
	SNRAgentPodTimeout = 5 * time.Minute

	// NHCLeaseInteropReason is the spec.reason set on the NodeMaintenance CR created by
	// the NMO+NHC lease interop test (OCP-65651).
	NHCLeaseInteropReason = "system-tests NHC lease interop validation (RHWA-1255)"

	// NHCLeaseInteropCPReason is the spec.reason set on the NodeMaintenance CR created
	// by the control-plane variant of the lease interop test (OCP-66801), so its events
	// are distinguishable from the worker variant's on a shared cluster.
	NHCLeaseInteropCPReason = "system-tests NHC lease interop validation on control-plane (RHWA-1255)"
	// NHCGroup is the API group of NodeHealthCheck CRs, for unstructured access from
	// this suite: the NMO suite has no typed NHC API and the NHC suite's helpers are
	// package-private there. Mirrors nhcparams (tests/nhc-operator/internal/
	// nhcparams/const.go); suites do not import each other's params packages.
	NHCGroup = "remediation.medik8s.io"
	// NHCVersion is the API version of NodeHealthCheck CRs. Mirrors nhcparams.
	NHCVersion = "v1alpha1"
	// NHCKind is the Kind of NodeHealthCheck CRs. Mirrors nhcparams.
	NHCKind = "NodeHealthCheck"

	// NHCCRDName is the full CRD name for NodeHealthCheck. The lease interop tests use
	// it to detect that NHC is installed: they require both NMO and NHC, so they
	// skip on clusters where the CRD is absent rather than failing.
	NHCCRDName = "nodehealthchecks.remediation.medik8s.io"

	// NHCOperatorDeploymentName is the NHC controller-manager deployment the lease
	// interop tests verify is Ready once NHC is installed.
	NHCOperatorDeploymentName = "node-healthcheck-controller-manager"

	// NHCControllerServiceAccount is the NHC controller's ServiceAccount, the subject
	// of the TestRemediation fixture's ClusterRoleBinding. Mirrors nhcparams.
	NHCControllerServiceAccount = "node-healthcheck-controller-manager"

	// NHCLeaseCRName is the NodeHealthCheck CR name created by the lease interop tests,
	// matching the Python reference's nhc-node-lease-test.
	NHCLeaseCRName = "nhc-node-lease-test"

	// NHCLeaseMinWorkers is the minimum number of eligible worker nodes the lease
	// interop tests require: one is maintained and disrupted while at least one other
	// stays healthy, so minHealthy 30% still lets NHC remediate. With a single worker
	// NHC would refuse to remediate for lack of healthy nodes and the remediation half
	// of the specs could never pass.
	NHCLeaseMinWorkers = 2

	// NHCLeaseMinMasters is the minimum number of eligible control-plane nodes the
	// control-plane lease interop test requires: one is maintained and disrupted while
	// at least one other stays healthy, so minHealthy 30% still lets NHC remediate once
	// maintenance ends -- the control-plane counterpart of NHCLeaseMinWorkers. The
	// candidates must carry the master role label the NHC CR selects on.
	NHCLeaseMinMasters = 2

	// NHCLeaseWorkerSelectorKey is the node label key the lease interop NHC CR selects
	// on in the worker variants: every node carrying the worker role.
	NHCLeaseWorkerSelectorKey = "node-role.kubernetes.io/worker"
	// NHCLeaseMasterSelectorKey is the node label key the lease interop NHC CR selects
	// on in the control-plane variant, matching the Python reference's selector
	// override for test_nmo_node_lease_on_cp.
	NHCLeaseMasterSelectorKey = "node-role.kubernetes.io/master"

	// NHCPhaseEnabled is the NodeHealthCheck status.phase value meaning no ongoing remediation.
	NHCPhaseEnabled = "Enabled"
	// NHCPhaseRemediating is the NodeHealthCheck status.phase value meaning remediation is in progress.
	NHCPhaseRemediating = "Remediating"

	// NHCLeaseHolderPrefix builds the lease holder identity NHC sets on a node lease:
	// NodeHealthCheck-<CR name>. The Python reference matches it by substring; the
	// exact identity format is confirmed on the first live run.
	NHCLeaseHolderPrefix = "NodeHealthCheck-"

	// NHCMinHealthy is the minHealthy of the lease interop NHC CR. A percentage
	// string, as in the Python reference's yaml: an integer would mean an absolute
	// node count and would block remediation on clusters with few workers.
	NHCMinHealthy = "30%"

	// NHCUnhealthyDuration is the unhealthyConditions duration of the lease interop
	// NHC CR, for both Ready=False and Ready=Unknown (Python reference: 30s).
	NHCUnhealthyDuration = "30s"

	// NHCEnabledTimeout is the maximum wait for the lease interop NHC to reach the
	// Enabled phase (Python reference: 60s).
	NHCEnabledTimeout = 1 * time.Minute

	// NHCLeaseRemediationWindow is how long NHC must stay Enabled while NMO holds the
	// node lease, and the maximum wait for remediation to start once the lease is
	// released or the disruption begins. The Python reference waited 60s plus a 3s
	// API request timeout; the window must exceed NHCUnhealthyDuration so an unblocked
	// NHC would have started remediating inside it.
	NHCLeaseRemediationWindow = 63 * time.Second

	// TestRemediationGroup is the API group of the dummy TestRemediation remediator
	// the lease interop NHC points at. Mirrors nhcparams (tests/nhc-operator/
	// internal/nhcparams/const.go), which is internal to the NHC suite and cannot be
	// imported here; keep the values in sync.
	TestRemediationGroup = "test.medik8s.io"
	// TestRemediationVersion is the API version of the TestRemediation CRDs. Mirrors nhcparams.
	TestRemediationVersion = "v1alpha1"
	// TestRemediationTemplateCRDName is the CRD name for TestRemediationTemplate. Mirrors nhcparams.
	TestRemediationTemplateCRDName = "testremediationtemplates.test.medik8s.io"
	// TestRemediationCRDName is the CRD name for TestRemediation. Mirrors nhcparams.
	TestRemediationCRDName = "testremediations.test.medik8s.io"
	// TestRemediationTemplateName is the name of the TestRemediationTemplate CR. Mirrors nhcparams.
	TestRemediationTemplateName = "test-remediation-template"
	// TestRemediationClusterRoleName is the ClusterRole granting the NHC controller
	// access to TestRemediation CRs. Mirrors nhcparams.
	TestRemediationClusterRoleName = "test-remediation-cluster-role"
	// TestRemediationClusterRoleBindingName is the ClusterRoleBinding for the above
	// role. Mirrors nhcparams.
	TestRemediationClusterRoleBindingName = "test-remediation-binding"

	// TestRemediationRetryLimit is the template strategy's retry count. The strategy
	// is a no-op Wait, so the specs end remediation by restarting kubelet rather than
	// by any real remediator action. Mirrors the value hardcoded in the NHC suite's
	// nhc_helpers.go (setupTestRemediationResources), which declares no constant
	// for it.
	TestRemediationRetryLimit = int64(1)
	// TestRemediationStrategyTimeout is the template strategy's timeout. Mirrors the
	// value hardcoded in the NHC suite's nhc_helpers.go.
	TestRemediationStrategyTimeout = "5m0s"
	// TestRemediationStrategyType is the template strategy's type: Wait. Mirrors the
	// value hardcoded in the NHC suite's nhc_helpers.go.
	TestRemediationStrategyType = "Wait"

	// TestRemediationCRDEstablishedTimeout is the maximum wait for the TestRemediation
	// CRDs to report Established after creation.
	TestRemediationCRDEstablishedTimeout = 2 * time.Minute

	// TestRemediationFixtureDeletionTimeout is the budget for deleting the
	// TestRemediation fixture at teardown. CRD deletion waits on finalizer-driven CR
	// garbage collection, which can outlast the generic CRDeletionTimeout. Mirrors
	// nhcparams.RemediationCRDeletionTimeout.
	TestRemediationFixtureDeletionTimeout = 5 * time.Minute

	// NHCLeaseBlockedReason is the spec.reason set on the NodeMaintenance CR created by
	// the lease interop test whose maintenance is blocked by the NHC-held lease
	// (OCP-65652).
	NHCLeaseBlockedReason = "system-tests NMO maintenance blocked by NHC lease (RHWA-1255)"

	// NHCLeaseCPBlockedReason is the control-plane variant's spec.reason set on the
	// NodeMaintenance CR whose maintenance is blocked by the NHC-held lease
	// (OCP-66800). Each scenario records its own reason (see
	// newNodeMaintenanceWithReason).
	NHCLeaseCPBlockedReason = "system-tests NMO maintenance blocked by NHC lease on control-plane (RHWA-1255)"

	// NHCLeaseBlockedErrorPrefix is the prefix of the status.lastError NMO writes on a
	// NodeMaintenance that cannot take the node lease because a different owner holds
	// it; the full message names the holder (Python reference: "can't update or
	// invalidate the lease because it is held by different owner: <holder>"). The
	// exact wording is confirmed on the first live run.
	NHCLeaseBlockedErrorPrefix = "can't update or invalidate the lease because it is held by different owner: "

	// NHCLeaseBlockedWindow is how long the NodeMaintenance must stay blocked while NHC
	// holds the node lease. The Python reference waited 180s for the maintenance to
	// succeed and treated the timeout as the pass; this window asserts the blocked
	// state positively instead (Running phase + lastError + lease holder).
	NHCLeaseBlockedWindow = 180 * time.Second

	// NHCLeaseLastErrorTimeout is the maximum wait for the blocked NodeMaintenance to
	// report the lease-holder error in status.lastError (Python reference: 60s).
	NHCLeaseLastErrorTimeout = 1 * time.Minute
)
