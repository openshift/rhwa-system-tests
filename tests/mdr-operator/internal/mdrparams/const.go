package mdrparams

import "time"

const (
	// Label is the operator name used in the suite-level Labels array.
	Label = "mdr"
	// DefaultPollInterval is the polling interval used with Eventually calls.
	DefaultPollInterval = 5 * time.Second

	// ExpectedReplicas defines the expected number of replicas for MDR controller manager.
	// MDR runs a single replica (unlike FAR which runs 2 for HA).
	ExpectedReplicas = int32(1)

	// ManagerContainerName is the name of the main controller container in the MDR pod.
	ManagerContainerName = "manager"

	// CRDGroup is the Kubernetes API group for all MDR custom resources.
	CRDGroup = "machine-deletion-remediation.medik8s.io"

	// CRDVersion is the API version for all MDR custom resources.
	CRDVersion = "v1alpha1"

	// CSVNamePattern is the substring used to match the MDR operator ClusterServiceVersion by name.
	CSVNamePattern = "machine-deletion-remediation"

	// --- Remediation test constants (RHWA-1248) ---.

	// NHCCRDName is the CRD name for NodeHealthCheck, used to detect if NHC is installed.
	NHCCRDName = "nodehealthchecks.remediation.medik8s.io"

	// NHCAPIGroup is the API group for NodeHealthCheck CRs.
	NHCAPIGroup = "remediation.medik8s.io"

	// NHCAPIVersion is the API version for NodeHealthCheck CRs.
	NHCAPIVersion = "v1alpha1"

	// NHCTestName is the NodeHealthCheck CR name for the MDR remediation test.
	NHCTestName = "mdr-test-nhc-workers"

	// MDRTestTemplateName is the name of the MDRT created for remediation tests.
	MDRTestTemplateName = "mdr-test-template"

	// OcDebugTimeout is the maximum time to wait for oc debug commands.
	OcDebugTimeout = 5 * time.Minute

	// NodeNotReadyTimeout is the maximum time to wait for a node to become NotReady.
	NodeNotReadyTimeout = 5 * time.Minute

	// RemediationCompleteTimeout is the maximum time to wait for MDR remediation
	// to complete (Machine deleted + new VM provisioned + node joins Ready).
	// AWS VM provisioning takes ~15-25 min.
	RemediationCompleteTimeout = 35 * time.Minute

	// NodeReadyTimeout is the maximum time to wait for a node to become Ready.
	NodeReadyTimeout = 15 * time.Minute

	// RemediationCRDeletionTimeout is the maximum time to wait for an MDR CR to be deleted.
	RemediationCRDeletionTimeout = 5 * time.Minute

	// ProcessingConditionType is the MDR condition set when remediation is in progress.
	ProcessingConditionType = "Processing"

	// SucceededConditionType is the MDR condition set when remediation completes.
	SucceededConditionType = "Succeeded"

	// ConditionReasonRemediationStarted is the reason set on Processing and Succeeded
	// conditions when remediation begins.
	ConditionReasonRemediationStarted = "RemediationStarted"

	// Condition test constants (RHWA-1249).

	// ConditionReasonStoppedByNHC is the reason set when NHC timed-out annotation is present.
	ConditionReasonStoppedByNHC = "RemediationStoppedByNHC"

	// ConditionReasonNodeNotFound is the reason set when the target node does not exist.
	ConditionReasonNodeNotFound = "RemediationCannotStartNodeNotFound"

	// ConditionReasonNoControllerOwner is the reason set when the target node has no controller owner.
	ConditionReasonNoControllerOwner = "RemediationCannotStartNoControllerOwner"

	// PermanentNodeDeletionExpectedConditionType is the condition indicating node name persistence.
	PermanentNodeDeletionExpectedConditionType = "PermanentNodeDeletionExpected"

	// ConditionReasonKeepsNodeName is the reason for baremetal clusters where the node name is preserved.
	ConditionReasonKeepsNodeName = "MachineDeletionOnBareMetalProviderKeepsNodeName"

	// ConditionMessageKeepsNodeName is the expected message for baremetal PermanentNodeDeletionExpected.
	ConditionMessageKeepsNodeName = "Machine will be deleted as part of remediation. " +
		"This is a BareMetal cluster provider: the new node is NOT expected to have a new name"

	// ConditionStatusFalse is the status value "False" for condition checks.
	ConditionStatusFalse = "False"

	// NHCTimedOutAnnotationKey is the annotation that signals NHC timed out.
	NHCTimedOutAnnotationKey = "remediation.medik8s.io/nhc-timed-out"

	// NHCTimedOutAnnotationValue is an RFC3339 timestamp for the annotation.
	// The MDR controller checks only for key presence, not value format.
	NHCTimedOutAnnotationValue = "2024-01-01T00:00:00Z"

	// MDRRemStoppedLogMsg is the log message emitted when MDR stops due to NHC timeout.
	MDRRemStoppedLogMsg = "NHC time out annotation found, stopping remediation"

	// MDRConditionTestName is the MDR CR name for the NHC timed-out condition test.
	MDRConditionTestName = "mdr-test-timeout-annotation"

	// MDRNonExistentNodeTestName is the MDR CR name for the non-existent node test.
	MDRNonExistentNodeTestName = "non-existent-node"

	// ControllerLogWindow is the time window for searching controller logs.
	ControllerLogWindow = 5 * time.Minute

	// Node role labels (mirrors medik8s/common/pkg/labels).

	// MasterRoleLabel is the old role label for control-plane nodes.
	MasterRoleLabel = "node-role.kubernetes.io/master"

	// ControlPlaneRoleLabel is the new role label for control-plane nodes.
	ControlPlaneRoleLabel = "node-role.kubernetes.io/control-plane"

	// WorkerRoleLabel is the role label for worker nodes.
	WorkerRoleLabel = "node-role.kubernetes.io/worker"

	// MDRTNegativeTestName is the MDRT name used in negative validation tests.
	MDRTNegativeTestName = "mdr-negative-test-template"

	// MDRTInvalidTestName is a name that violates RFC 1123 subdomain rules.
	MDRTInvalidTestName = "-1-invalid-value"

	// MDRTInvalidTestNamespace is a syntactically valid namespace that does not exist.
	MDRTInvalidTestNamespace = "mdr-test-nonexistent-ns"

	// Must-gather test constants (RHWA-1249).

	// MustGatherImageEnvVar is the environment variable that overrides the must-gather image.
	MustGatherImageEnvVar = "MUST_GATHER_IMAGE"

	// DefaultMustGatherImage is the default medik8s must-gather container image.
	DefaultMustGatherImage = "quay.io/medik8s/must-gather:latest"

	// MustGatherTimeout is the outer deadline for the `oc adm must-gather` subprocess.
	MustGatherTimeout = 10 * time.Minute

	// MustGatherOCTimeout is the --timeout handed to oc itself. It must stay strictly
	// below MustGatherTimeout so oc exits on its own and runs its deferred cleanup;
	// if the outer deadline fires first the process is killed and its collection
	// namespace is orphaned on the cluster.
	MustGatherOCTimeout = 8 * time.Minute

	// MustGatherImageInfoTimeout bounds the best-effort `oc image info` digest lookup.
	MustGatherImageInfoTimeout = 1 * time.Minute

	// MustGatherCleanupTimeout is the deadline for best-effort removal of leftover
	// must-gather namespaces when oc did not clean up after itself.
	MustGatherCleanupTimeout = 2 * time.Minute

	// MDRTMustGatherTestName is the MDRT created so must-gather has a template to collect.
	MDRTMustGatherTestName = "mdr-must-gather-template"

	// MDRMustGatherTestName is the MDR CR created so must-gather has a remediation to collect.
	// MDR treats a remediation's name as the node it targets, so this must never match a real
	// node; the spec asserts that before creating the CR.
	MDRMustGatherTestName = "mdr-must-gather-nonexistent-node"

	// MachineAPINamespace is the namespace holding Machine API resources, which MDR consumes
	// and the must-gather image collects.
	MachineAPINamespace = "openshift-machine-api"

	// --- Namespace boundary (trusted namespaces, machine-deletion-remediation PR #234) constants ---.

	// MDRForeignNamespaceErrMsgCore is the rendering-independent core of the
	// admission denial emitted when a MachineDeletionRemediation CR is created
	// outside the trusted namespaces. PR #234 renders the trusted set (the
	// operator's own deployment namespace, the openshift-machine-api namespace
	// where MachineHealthCheck creates MDR CRs, and the
	// openshift-workload-availability prefix) in api/v1alpha1/boundary_webhook.go,
	// so the spec asserts only this core, the rejected namespace and the
	// denying webhook - never the full trusted-set rendering.
	MDRForeignNamespaceErrMsgCore = "is only allowed to be created in trusted namespaces"

	// MDRForeignNamespaceErrMsgRejectedFormat is the rendering-independent
	// tail of the boundary denial, naming the rejected namespace.
	MDRForeignNamespaceErrMsgRejectedFormat = "(got namespace %q)"

	// ValidatingWebhookName is the MDR remediation admission webhook that
	// guards MachineDeletionRemediation create and update requests. In the
	// webhook-only CVE fix (machine-deletion-remediation PR #234) it is the
	// enforcement of record - there is no controller-side gate behind it -
	// and it ships with failurePolicy=Fail.
	ValidatingWebhookName = "vmachinedeletionremediation.kb.io"

	// DeploymentNamespaceEnvVar is set on the controller-manager only by
	// builds that enforce the trusted-namespace boundary: the webhook
	// resolves it as the only trust source and fails closed without it.
	// Pre-boundary builds neither set it nor accept it.
	DeploymentNamespaceEnvVar = "DEPLOYMENT_NAMESPACE"

	// MDRBoundaryFakeNodeName is the fake node name used by the fake-node
	// boundary spec. It must never match a real cluster node: the webhook
	// denies the create that names it, and on a build without the webhook
	// the controller can only reach a NodeNotFound error - a safe assertion
	// failure, because no node or machine by that name exists to remediate.
	MDRBoundaryFakeNodeName = "mdr-boundary-fake-node"

	// NamespaceBoundaryRejectionCheckWindow bounds the not-persisted check
	// after an admission denial. A webhook denial is synchronous - the CR
	// never reaches etcd - so the window only needs to outlast a delayed
	// cache update, not a whole remediation cycle.
	NamespaceBoundaryRejectionCheckWindow = 30 * time.Second
)
