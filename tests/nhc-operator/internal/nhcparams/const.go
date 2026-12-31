package nhcparams

import "time"

const (
	// ManualHealthTimeout bounds each controller transition in manual-health coverage.
	ManualHealthTimeout = 3 * time.Minute

	// ManualHealthHoldDuration confirms recovery alone does not release an indefinite delay.
	ManualHealthHoldDuration = 30 * time.Second

	// ManualHealthCleanupTimeout bounds restoration of test-owned resources and Node fields.
	ManualHealthCleanupTimeout = 5 * time.Minute

	// Label is the operator name used in the suite-level Labels array.
	Label = "nhc"
	// DefaultPollInterval is the polling interval used with Eventually/Consistently calls.
	DefaultPollInterval = 5 * time.Second
	// TemplateAccessTimeout bounds discovery and RBAC propagation for test templates.
	TemplateAccessTimeout = time.Minute

	// DestructivePollInterval is a longer polling interval for destructive tests
	// where rapid polling adds API load without benefit (e.g. waiting for node reboot).
	DestructivePollInterval = 10 * time.Second

	// ExpectedReplicas defines the expected number of replicas for NHC controller manager.
	ExpectedReplicas = int32(2)

	// CRDGroup is the Kubernetes API group for NHC custom resources.
	CRDGroup = "remediation.medik8s.io"

	// CRDVersion is the API version for NHC custom resources.
	CRDVersion = "v1alpha1"

	// CSVNamePattern is the CSV name pattern used to find the NHC ClusterServiceVersion.
	CSVNamePattern = "node-healthcheck-operator"

	// ManagerContainerName is the name of the main controller container in the NHC pod.
	ManagerContainerName = "manager"

	// Remediation trigger test constants (RHWA-1243).

	// SNRCRDGroup is the API group for SNR custom resources (used as remediator).
	SNRCRDGroup = "self-node-remediation.medik8s.io"

	// SNRCRDVersion is the API version for SNR custom resources.
	SNRCRDVersion = "v1alpha1"

	// SNRTemplateKind is the Kind string for SelfNodeRemediationTemplate CRs.
	SNRTemplateKind = "SelfNodeRemediationTemplate"

	// SNRTemplateName is the default SNR template name deployed by the operator.
	SNRTemplateName = "self-node-remediation-automatic-strategy-template"
	// SNRDaemonSetName is the node-agent DaemonSet that performs self-remediation.
	SNRDaemonSetName = "self-node-remediation-ds"

	// TestNHCNamePrefix is the name prefix shared by NHC CRs created by these
	// tests; destructive specs delete any leftover CR with this prefix first.
	TestNHCNamePrefix = "nhc-test-"

	// NHCTestName is the NHC CR name used in remediation trigger tests.
	// In multi-CR tests, this is the slower/standard-duration NHC.
	// Named "nhc-test-b-*" so it sorts AFTER the short-duration NHC
	// alphabetically, ensuring the NHC controller processes the
	// short-duration CR first.
	NHCTestName = "nhc-test-b-standard"

	// NHCSecondTestName is the short-duration NHC CR used in multi-CR tests.
	// Named "nhc-test-a-*" so it sorts BEFORE the standard NHC.
	NHCSecondTestName = "nhc-test-a-short"

	// NHCOldDefaultName is the legacy default NHC CR name (pre-rename).
	NHCOldDefaultName = "nhc-worker-default"

	// NHCControlPlaneTestName is the NHC CR name for control-plane monitoring.
	NHCControlPlaneTestName = "nhc-cp"

	// SSHTimeout is the maximum time to wait for SSH commands on nodes.
	// SSH is used instead of oc debug for kubelet stop/start because
	// oc debug cannot schedule pods when kubelet is stopped.
	SSHTimeout = 30 * time.Second

	// UnhealthyConditionDuration is the standard NHC detection duration.
	UnhealthyConditionDuration = "30s"

	// OCDebugKubeletStopTimeout is the maximum time to wait for the "oc debug"
	// kubelet-stop command used.
	OCDebugKubeletStopTimeout = 5 * time.Minute

	// LeaderAcquisitionTimeout is the maximum time to wait for the NHC
	// controller's leader-election Lease to point at a pod that exists.
	LeaderAcquisitionTimeout = 1 * time.Minute

	// NodeNotReadyTimeout is the maximum time to wait for NHC to detect an
	// unhealthy node and enter Remediating. Includes SSH timeout (30s)
	// + NHC unhealthy condition duration (60s) + detection lag.
	NodeNotReadyTimeout = 3 * time.Minute

	// RemediationCompletionTimeout is the maximum time to wait for a full
	// remediation cycle: SNR CR deletion, node reboot, NHC phase recovery,
	// or controller failover.
	RemediationCompletionTimeout = 15 * time.Minute

	// NodeReadyTimeout is the maximum time to wait for a node to become Ready.
	NodeReadyTimeout = 15 * time.Minute

	// RemediationCRDeletionTimeout is the timeout for retry-safe CR deletion.
	RemediationCRDeletionTimeout = 5 * time.Minute

	// StaleNHCListTimeout bounds the retried List of leftover test NHC CRs, so a
	// transient API error after an earlier destructive spec does not fail setup.
	StaleNHCListTimeout = 1 * time.Minute

	// NHCPhaseEnabled is the NHC status phase when healthy.
	NHCPhaseEnabled = "Enabled"

	// NHCPhaseRemediating is the NHC status phase during active remediation.
	NHCPhaseRemediating = "Remediating"

	// NHCPhasePaused is the NHC status phase while spec.pauseRequests is set.
	NHCPhasePaused = "Paused"

	// NegativeAssertionHoldDuration is how long Consistently polls to verify
	// a negative assertion holds (e.g. "SNR CR should NOT be created").
	NegativeAssertionHoldDuration = 30 * time.Second

	// SNRCRDName is the CRD name for SelfNodeRemediation, used to detect if SNR is installed.
	SNRCRDName = "selfnoderemediations.self-node-remediation.medik8s.io"

	// TestRemediation dummy CRD constants (for multi-NHC tests).

	// TestRemediationGroup is the API group for the dummy TestRemediation CRDs.
	TestRemediationGroup = "test.medik8s.io"

	// TestRemediationVersion is the API version for TestRemediation CRDs.
	TestRemediationVersion = "v1alpha1"

	// TestRemediationTemplateCRDName is the CRD name for TestRemediationTemplate.
	TestRemediationTemplateCRDName = "testremediationtemplates.test.medik8s.io"

	// TestRemediationCRDName is the CRD name for TestRemediation.
	TestRemediationCRDName = "testremediations.test.medik8s.io"

	// TestRemediationTemplateName is the name of the TestRemediationTemplate CR.
	TestRemediationTemplateName = "test-remediation-template"

	// TestRemediationClusterRoleName is the ClusterRole granting NHC access to TestRemediation.
	TestRemediationClusterRoleName = "test-remediation-cluster-role"

	// TestRemediationClusterRoleBindingName is the ClusterRoleBinding for the above role.
	TestRemediationClusterRoleBindingName = "test-remediation-binding"

	// MultipleTemplatesSupportAnnotation on a remediation template tells the NHC webhook that
	// multiple templates of the same Kind may be used within one escalation chain.
	MultipleTemplatesSupportAnnotation = "remediation.medik8s.io/multiple-templates-support"

	// MultiTemplateKind is a dedicated dummy remediation-template Kind used only by the
	// multiple-templates-support acceptance test (OCP-74932). A dedicated Kind keeps the
	// webhook's cluster-wide template List scoped to this test's two annotated CRs, isolated
	// from other specs' TestRemediationTemplate CRs.
	MultiTemplateKind = "MultiTemplateRemediationTemplate"

	// MultiTemplateCRDName is the CRD name for MultiTemplateKind.
	MultiTemplateCRDName = "multitemplateremediationtemplates.test.medik8s.io"

	// MultiTemplateName1 is the first annotated MultiTemplateRemediationTemplate CR used to verify
	// the webhook accepts multiple templates of the same Kind (OCP-74932).
	MultiTemplateName1 = "multi-template-1"

	// MultiTemplateName2 is the second annotated MultiTemplateRemediationTemplate CR used to verify
	// the webhook accepts multiple templates of the same Kind (OCP-74932).
	MultiTemplateName2 = "multi-template-2"

	// MultiTemplateClusterRoleName is the ClusterRole granting the NHC controller-manager SA
	// get/list/watch on multitemplateremediationtemplates. The webhook lists this Kind cluster-wide
	// (as the controller SA) to check the multiple-templates-support annotation; without this RBAC
	// the List returns Forbidden and the webhook rejects the duplicate-kind escalation (OCP-74932).
	MultiTemplateClusterRoleName = "multi-template-cluster-role"

	// MultiTemplateClusterRoleBindingName is the ClusterRoleBinding for the above role.
	MultiTemplateClusterRoleBindingName = "multi-template-binding"

	// NHCControllerServiceAccount is the NHC controller's ServiceAccount name.
	NHCControllerServiceAccount = "node-healthcheck-controller-manager"

	// ControllerLeaseName is the NHC leader election lease name (LeaderElectionID in cmd/main.go).
	ControllerLeaseName = "e1f13584.medik8s.io"

	// Negative validation test constants (RHWA-1244).

	// NHCPhaseDisabled is the NHC status phase when the template is invalid or missing.
	NHCPhaseDisabled = "Disabled"

	// NHCReasonTemplateNotFound is the NHC status reason when the remediation template is missing.
	NHCReasonTemplateNotFound = "RemediationTemplateNotFound"

	// NHCDuplicateTestName is the NHC CR name used by the duplicate-name test.
	NHCDuplicateTestName = "nhc-test-duplicate"

	// NHCIncorrectTemplateTestName is the NHC CR name for the non-existent template test.
	NHCIncorrectTemplateTestName = "nhc-test-incorrect-template"

	// NHCInvalidValuesTestName is the NHC CR name for the invalid-values test.
	NHCInvalidValuesTestName = "nhc-test-invalid-values"

	// NHCMissingNsTestName is the NHC CR name for the missing-namespace test.
	NHCMissingNsTestName = "nhc-test-missing-ns"

	// NHCEmptySelectorTestName is the NHC CR name for the empty-selector test.
	NHCEmptySelectorTestName = "nhc-test-empty-selector"

	// NHCZeroHealthyTestName is the NHC CR name for the zero-healthy-nodes test.
	NHCZeroHealthyTestName = "nhc-test-zero-healthy"

	// Template management test constants (RHWA-1246).

	// NHCTemplateWatchTestName is the NHC CR name for the template-watch test.
	NHCTemplateWatchTestName = "nhc-test-template-watch"

	// NHCCustomTemplateTestName is the NHC CR name for the custom TestRemediationTemplate test.
	NHCCustomTemplateTestName = "nhc-test-custom-template"

	// SNRTTestName is the SNRT CR name created for template-watch tests.
	SNRTTestName = "snrt-test-sample"

	// Status field test constants (RHWA-1247).

	// NHCStatusTestName is the NHC CR name for the status field tracking test.
	NHCStatusTestName = "nhc-test-status-field"

	// NHCReasonEnabled is the expected reason substring when NHC is healthy.
	NHCReasonEnabled = "no ongoing remediation"

	// NHCReasonRemediating is the expected reason substring during active remediation.
	NHCReasonRemediating = "remediating"

	// TestRemediationUnhealthyDuration is the unhealthyConditions duration for the
	// TestRemediation functional builder, kept short so remediation triggers quickly.
	TestRemediationUnhealthyDuration = "10s"

	// EscalationUnhealthyDuration is the unhealthyConditions duration for the escalation builder.
	EscalationUnhealthyDuration = "30s"

	// Escalation test constants (RHWA-1245).

	// NHCEscalationEditTestName is the NHC CR name for the edit-during-remediation test.
	NHCEscalationEditTestName = "nhc-test-escalation-edit"

	// NHCEscalationValidationPrefix is the NHC CR name prefix for escalation validation tests.
	NHCEscalationValidationPrefix = "nhc-test-esc-val"

	// EscalationFirstStepTimeout is the timeout string for a valid escalation step (the 60s webhook minimum).
	EscalationFirstStepTimeout = "60s"

	// EscalationLongTimeout is a long timeout string for TestRemediation steps
	// where we need remediation to remain in-progress for the duration of a test.
	EscalationLongTimeout = "600s"

	// EscalationWebhookOrderRequired is the expected error substring when the order field is
	// omitted. The field is a required CRD property, so the apiserver schema error carries the
	// field path (e.g. "escalatingRemediations[0].order"); ".order" avoids matching generic prose.
	EscalationWebhookOrderRequired = ".order"

	// EscalationWebhookDuplicateOrder is the expected webhook error for duplicate order values.
	EscalationWebhookDuplicateOrder = "duplicate order"

	// EscalationWebhookTimeoutRequired is the expected error substring when the timeout field is
	// omitted. The field is a required CRD property, so the apiserver schema error carries the
	// field path (e.g. "escalatingRemediations[0].timeout"); ".timeout" avoids matching an
	// unrelated connection/context timeout error.
	EscalationWebhookTimeoutRequired = ".timeout"

	// EscalationWebhookTimeoutMinimum is the expected webhook error for timeout < 60s.
	EscalationWebhookTimeoutMinimum = "at least"

	// EscalationWebhookDuplicateKind is the expected webhook error for duplicate remediator Kind.
	EscalationWebhookDuplicateKind = "same kind"

	// EscalationWebhookUpdateProhibited is the expected webhook error field name when editing
	// escalating remediations while remediation is in progress.
	EscalationWebhookUpdateProhibited = "escalating remediations"

	// EscalationWebhookOngoingRemediation is the expected webhook error reason when editing
	// escalating remediations while remediation is in progress.
	EscalationWebhookOngoingRemediation = "prohibited due to running remediation"

	// Must-gather collection test constants (RHWA-1247, OCP-51086).

	// NHCMustGatherTestName is the NHC CR name used by the must-gather collection test.
	NHCMustGatherTestName = "nhc-test-must-gather"

	// MinWorkersForMustGather is the minimum number of Ready worker nodes the
	// must-gather test needs: one to break, and at least one left over so the
	// healthy count stays at or above minHealthy (1) and NHC still remediates.
	MinWorkersForMustGather = 2

	// SNRDeploymentName is the SNR controller-manager deployment. The must-gather
	// test checks it is Ready, not merely that the SNR CRD is registered, because
	// buildNHCForWorkers points at an SNR template and NHC goes Disabled if the
	// remediator is installed but not running.
	SNRDeploymentName = "self-node-remediation-controller-manager"

	// MustGatherTimeout bounds the whole `oc adm must-gather` subprocess.
	// The image reference and the digest-lookup bound come from the shared
	// mustgather package (ImageEnvVar, DefaultImage, DefaultImageInfoTimeout).
	// The shared DefaultOCTimeout (14m) is not reused because it exceeds this
	// bound, so it could never fire -- see MustGatherOCTimeout.
	MustGatherTimeout = 10 * time.Minute

	// MustGatherOCTimeout is rendered as `--timeout` on `oc adm must-gather`, and
	// is deliberately shorter than MustGatherTimeout so oc self-terminates and
	// tears down its namespace before the outer context SIGKILLs it.
	MustGatherOCTimeout = 8 * time.Minute

	// NHCEscalationTestName is the base name for NHC CRs in escalation E2E tests (RHWA-1245).
	NHCEscalationTestName = "nhc-test-escalation"
	// EscalationSNRStepTimeout is the SNR step timeout used in escalation E2E tests.
	EscalationSNRStepTimeout = "180s"
	// EscalationWaitTimeout is the maximum wait for escalation to occur in E2E tests.
	EscalationWaitTimeout = 5 * time.Minute

	// Replaced Node test constants (RHWA-2488).

	// NHCReplacedNodeTestName is the NHC CR name for the replaced Node test.
	NHCReplacedNodeTestName = "nhc-test-replaced-node"

	// ReplacedNodeEnvVar enables the replaced Node test when set to "true".
	ReplacedNodeEnvVar = "NHC_REPLACED_NODE_TEST"

	// MinWorkersForReplacedNode leaves one worker running while the other one reboots.
	MinWorkersForReplacedNode = 2

	// OCDebugRebootTimeout bounds the "oc debug" command that schedules the reboot.
	OCDebugRebootTimeout = 5 * time.Minute

	// ReplacedNodeRebootDelay is the systemd time span between scheduling the reboot
	// and the reboot itself. The Node object is deleted within this time.
	ReplacedNodeRebootDelay = "60s"
)
