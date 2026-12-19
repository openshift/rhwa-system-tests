package roleadmissionparams

import "time"

const (
	// Label is the suite name used in the suite-level Labels array and in
	// test-case selection filters.
	Label = "role-admission"

	// DefaultPollInterval is the polling interval used with Eventually and
	// Consistently calls.
	DefaultPollInterval = 5 * time.Second

	// TestNodeName is the fake node name used by the non-destructive
	// boundary spec. The node must not exist in the cluster.
	TestNodeName = "incorrect-node-name"

	// --- Operator facts (duplicated from the farparams, snrparams, sbrparams
	// and mdrparams packages because Go's internal-package rule blocks
	// cross-suite imports -- keep them in sync) ---.

	// FARCRDGroup is the Kubernetes API group for FenceAgentsRemediation CRs.
	FARCRDGroup = "fence-agents-remediation.medik8s.io"
	// SNRCRDGroup is the Kubernetes API group for SelfNodeRemediation CRs.
	SNRCRDGroup = "self-node-remediation.medik8s.io"
	// SBRCRDGroup is the Kubernetes API group for StorageBasedRemediation CRs.
	SBRCRDGroup = "storage-based-remediation.medik8s.io"
	// MDRCRDGroup is the Kubernetes API group for MachineDeletionRemediation CRs.
	MDRCRDGroup = "machine-deletion-remediation.medik8s.io"

	// BoundaryCRDVersion is the API version of every remediation CR the
	// boundary specs create. All four workload-availability operators serve
	// v1alpha1.
	BoundaryCRDVersion = "v1alpha1"

	// FAROperatorDeploymentName is the FAR controller-manager deployment name.
	FAROperatorDeploymentName = "fence-agents-remediation-controller-manager"
	// SNROperatorDeploymentName is the SNR controller-manager deployment name.
	SNROperatorDeploymentName = "self-node-remediation-controller-manager"
	// SBROperatorDeploymentName is the SBR operator controller-manager deployment name.
	SBROperatorDeploymentName = "sbr-operator-controller-manager"
	// MDROperatorDeploymentName is the MDR controller-manager deployment name.
	MDROperatorDeploymentName = "machine-deletion-remediation-controller-manager"

	// SBRAgentLabelKey is the label key carried by every sbr-agent DaemonSet
	// pod, shared across all StorageBasedRemediationConfig instances. The SBR
	// StorageBasedRemediation reconciler -- the one with the
	// trusted-namespace gate -- runs in the agent (cmd/sbr-agent), NOT in
	// the controller-manager; the config controller creates the DaemonSet
	// only when a StorageBasedRemediationConfig CR exists. Note the pods
	// carry app=sbr-agent, not app.kubernetes.io/name=sbr-agent.
	SBRAgentLabelKey = "app"
	// SBRAgentLabelValue is the label value that selects sbr-agent pods.
	SBRAgentLabelValue = "sbr-agent"

	// DefaultSBRCName is the name the boundary specs give the
	// StorageBasedRemediationConfig they create when the cluster has none.
	// The resulting DaemonSet is named sbr-agent-<DefaultSBRCName>. A
	// pre-existing StorageBasedRemediationConfig is left untouched unless it
	// cannot roll (see ensureSBRAgentRunning).
	DefaultSBRCName = "config"

	// DefaultSBRCDetectOnlyMode is the detectOnlyMode the specs set on the
	// StorageBasedRemediationConfig they create. Detect-only disarms all
	// remediation -- the watchdog pre-flight check is skipped and no fence
	// is ever written -- while the agent still runs its
	// StorageBasedRemediation controller, which is all the boundary specs
	// need: the trusted-namespace gate and its denial line run in the
	// controller, before any remediation logic. It also lets the agent
	// coexist with SNR on the same nodes, since the SNR agent holds
	// /dev/watchdog open: with the check armed the SBR agent fails with
	// "device or resource busy" and its pods crash-loop.
	DefaultSBRCDetectOnlyMode = "Enabled"

	// SBRAgentRolloutTimeout bounds the wait for the sbr-agent DaemonSet to
	// roll after the specs create the default StorageBasedRemediationConfig:
	// the config controller first runs a device-init job, then creates the
	// DaemonSet, and every node must pull the agent image.
	SBRAgentRolloutTimeout = 15 * time.Minute

	// --- Namespace boundary (trusted namespaces) constants ---.

	// NamespaceBoundaryDenialLogTimeout bounds the wait for a controller's
	// denial log line on a foreign-namespace CR. The trusted-namespace gate
	// logs -- it emits no event -- so that log line is its acknowledgement.
	NamespaceBoundaryDenialLogTimeout = 2 * time.Minute

	// NamespaceBoundaryObservationWindow is how long the foreign-namespace CR
	// (and, in the real-node spec, the target node) must stay untouched after
	// the controller has acknowledged ignoring it.
	NamespaceBoundaryObservationWindow = 2 * time.Minute

	// RemediationCRDeletionTimeout is how long to wait for a CR to be fully
	// deleted during cleanup (retry-safe deletion).
	RemediationCRDeletionTimeout = 5 * time.Minute

	// WatchSnapshotTimeout bounds the tools/watch/snr-watch.sh cluster
	// snapshot run during teardown.
	WatchSnapshotTimeout = 2 * time.Minute

	// --- Real-node (destructive) spec constants ---.

	// MinReadyMasterNodes is the minimum number of Ready master nodes the
	// destructive real-node spec requires, so a regressed build cannot break
	// etcd quorum when it remediates the target.
	MinReadyMasterNodes = 3

	// NodeReadyTimeout is how long to wait for a node to return to Ready
	// after remediation.
	NodeReadyTimeout = 15 * time.Minute

	// --- Remediation taint keys ---.

	// SelfNodeRemediationTaintKey is the taint key SNR applies when it starts
	// remediating a node through its own reboot strategy.
	SelfNodeRemediationTaintKey = "remediation.medik8s.io/self-node-remediation"

	// FenceAgentsRemediationTaintKey is the taint key FAR applies when it
	// starts remediating a node.
	FenceAgentsRemediationTaintKey = "remediation.medik8s.io/fence-agents-remediation"

	// OutOfServiceTaintKey is the standard Kubernetes taint key applied by
	// the OutOfServiceTaint remediation strategy.
	OutOfServiceTaintKey = "node.kubernetes.io/out-of-service"
)
