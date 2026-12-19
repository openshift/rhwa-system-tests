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
