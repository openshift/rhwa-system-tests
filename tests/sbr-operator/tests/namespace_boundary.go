package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"
	"sigs.k8s.io/yaml"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// sbrBoundaryGVK is the GroupVersionKind of StorageBasedRemediation CRs.
var sbrBoundaryGVK = schema.GroupVersionKind{
	Group:   sbrparams.CRDGroup,
	Version: sbrparams.CRDVersion,
	Kind:    "StorageBasedRemediation",
}

// sbrBoundaryConfigGVK is the GroupVersionKind of StorageBasedRemediationConfig
// CRs.
var sbrBoundaryConfigGVK = schema.GroupVersionKind{
	Group:   sbrparams.CRDGroup,
	Version: sbrparams.CRDVersion,
	Kind:    "StorageBasedRemediationConfig",
}

// sbrWebhookState captures the validating-webhook configuration and the
// original namespace selector that must be restored after the test excludes
// its generated namespace from admission.
type sbrWebhookState struct {
	configuration    *admissionregistrationv1.ValidatingWebhookConfiguration
	index            int
	originalSelector *metav1.LabelSelector
}

// jsonPatchOperation is the minimal JSON Patch shape needed to modify one
// field of one webhook entry without replacing the whole webhook list.
type jsonPatchOperation struct {
	Op    string      `json:"op"`
	Path  string      `json:"path"`
	Value interface{} `json:"value"`
}

// All three specs are nondestructive by construction: every StorageBasedRemediation
// they create targets the fake node sbrparams.SBRBoundaryFakeNodeName, which
// the specs first verify does not exist. On a fixed build the controller-side
// Gate ignores the foreign CR before the node is ever looked up; on a pre-fix
// build the controller processes it and can only reach a NodeNotFound error -
// a safe assertion failure, because no node or agent by that name exists to
// remediate. The config spec targets the RBAC-minting CVE primitive with an
// empty spec, so nothing schedules even on a pre-fix build. None of the
// specs depends on cluster size, worker roles or storage: the remediation
// specs' positive gate acknowledgement is only observable where an sbr-agent
// runs (the gated remediation reconciler lives in the agent, not the
// manager) and is skipped otherwise, while the config spec's acknowledgement
// comes from the manager and runs everywhere.
var _ = Describe("SBR Security - Namespace Boundary",
	Serial,
	Ordered,
	ContinueOnFailure,
	Label(labels.OperatorSBR, sbrparams.Label),
	func() {
		ctx := context.Background()

		BeforeAll(func() {
			By("Verifying the SBR controller-manager deployment is ready")

			sbrDeployment, err := deployment.Pull(
				APIClient, sbrparams.OperatorDeploymentName, medik8sparams.OperatorNs)
			Expect(err).ToNot(HaveOccurred(), "Failed to get SBR deployment")
			Expect(sbrDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
				"SBR deployment is not Ready")

			By("Verifying the deployed SBR build enforces the trusted-namespace boundary")

			verifySBRBoundaryBuild(ctx, sbrDeployment)

			By("Sweeping leaked namespace-boundary namespaces from previous runs")

			sweepSBRBoundaryNamespaces(ctx)
		})

		It("Verify the SBR webhook rejects a StorageBasedRemediation outside the operator namespace",
			reportxml.ID("2453"),
			Label(
				labels.TierAcceptance,
				labels.DisruptionNonDestructive,
				labels.PlatformAny,
				labels.FrequencyPresubmit,
				labels.ComponentWebhook,
				labels.StabilityCandidate,
			),
			func() {
				By("Verifying the fake target node name does not belong to a real cluster node")

				node := &corev1.Node{}
				nodeErr := APIClient.Get(ctx, client.ObjectKey{Name: sbrparams.SBRBoundaryFakeNodeName}, node)
				Expect(k8serrors.IsNotFound(nodeErr)).To(BeTrue(),
					"Node %q must not exist in the cluster; otherwise the admission test could remediate it",
					sbrparams.SBRBoundaryFakeNodeName)

				By("Creating a foreign namespace for the admission test")

				namespace := createSBRBoundaryNamespace(ctx)
				DeferCleanup(func() {
					Expect(deleteSBRBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Attempting to create a StorageBasedRemediation in the foreign namespace")

				foreignCR := buildSBRBoundaryCR(sbrparams.SBRBoundaryFakeNodeName, namespace.Name)
				createErr := APIClient.Create(ctx, foreignCR)
				Expect(createErr).To(HaveOccurred(),
					"Creating a StorageBasedRemediation outside %q must be rejected",
					medik8sparams.OperatorNs)
				// The assertions below pin the stable parts of the denial only:
				// the exact rendering of the trusted set changed within
				// medik8s/common PR #41's review lifetime (the prefix used to
				// render as "P*", now as "P, P-*"), and operators vendoring
				// different revisions of that PR emit different renderings.
				// The webhook that denied, the boundary message, the trusted
				// prefix being named at all and the rejected namespace are
				// rendering-independent.
				Expect(createErr.Error()).To(ContainSubstring(
					fmt.Sprintf("admission webhook %q denied the request", sbrparams.ValidatingWebhookName)),
					"The denial must come from the SBR remediation webhook")
				Expect(createErr.Error()).To(ContainSubstring(sbrparams.SBRForeignNamespaceErrMsgCore),
					"The admission error must name the trusted-namespace boundary")
				Expect(createErr.Error()).To(ContainSubstring(medik8sparams.OperatorNs),
					"The admission error must name a trusted namespace")
				Expect(createErr.Error()).To(ContainSubstring(
					fmt.Sprintf(sbrparams.SBRForeignNamespaceErrMsgRejectedFormat, namespace.Name)),
					"The admission error must name the rejected namespace")

				By("Verifying the rejected StorageBasedRemediation was not persisted")

				// A webhook denial is synchronous: the CR never reaches etcd.
				// The window only needs to outlast a delayed cache update, not
				// a whole remediation cycle.
				Consistently(func() bool {
					liveCR := &unstructured.Unstructured{}
					liveCR.SetGroupVersionKind(sbrBoundaryGVK)

					return k8serrors.IsNotFound(APIClient.Get(ctx, client.ObjectKey{
						Name:      sbrparams.SBRBoundaryFakeNodeName,
						Namespace: namespace.Name,
					}, liveCR))
				}, sbrparams.NamespaceBoundaryRejectionCheckWindow, sbrparams.DefaultPollInterval).Should(BeTrue(),
					"A rejected StorageBasedRemediation must never be persisted")
			})

		It("Verify the SBR controller ignores a foreign-namespace StorageBasedRemediation",
			reportxml.ID("2453"),
			Label(
				labels.TierResiliency,
				labels.DisruptionNonDestructive,
				labels.PlatformAny,
				labels.FrequencyNightly,
				labels.ComponentController,
				labels.StabilityCandidate,
			),
			func() {
				By("Verifying the fake target node name does not belong to a real cluster node")

				node := &corev1.Node{}
				nodeErr := APIClient.Get(ctx, client.ObjectKey{Name: sbrparams.SBRBoundaryFakeNodeName}, node)
				Expect(k8serrors.IsNotFound(nodeErr)).To(BeTrue(),
					"Node %q must not exist in the cluster; otherwise the controller test could remediate it",
					sbrparams.SBRBoundaryFakeNodeName)

				By("Creating a foreign namespace that bypasses the SBR webhook")

				namespace := createSBRBoundaryNamespace(ctx)
				DeferCleanup(func() {
					Expect(deleteSBRBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Patching the SBR webhook to exclude only the generated namespace")

				webhookState, bypassErr := bypassSBRWebhookForNamespace(
					ctx, sbrparams.ValidatingWebhookName, namespace.Name)
				Expect(bypassErr).ToNot(HaveOccurred(),
					"Failed to scope the SBR webhook away from namespace %q", namespace.Name)
				DeferCleanup(func() {
					Expect(restoreSBRWebhookNamespaceSelector(ctx, webhookState)).To(Succeed(),
						"SBR webhook namespace selector must be restored")
				})

				By("Creating a foreign-namespace StorageBasedRemediation for the fake node")

				// Cleanup is registered before the first creation attempt: a
				// create that lands on a stale admission cache is retried, so
				// the CR may exist even when a retry loop reports failure.
				foreignCR := buildSBRBoundaryCR(sbrparams.SBRBoundaryFakeNodeName, namespace.Name)
				createdTime := metav1.Now()
				DeferCleanup(func() {
					By("DeferCleanup: deleting the foreign-namespace StorageBasedRemediation")
					cleanupForeignCR(ctx, foreignCR)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the live foreign-namespace StorageBasedRemediation")
					printCRYaml(ctx, sbrBoundaryGVK,
						"Live foreign-namespace StorageBasedRemediation at teardown",
						sbrparams.SBRBoundaryFakeNodeName, namespace.Name)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the SBR controller-manager log lines that mention the foreign CR")
					printSBRManagerLogs(ctx, &createdTime, sbrparams.SBRBoundaryFakeNodeName)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the sbr-agent log lines that mention the foreign CR")
					printSBRAgentLogs(ctx, &createdTime, sbrparams.SBRBoundaryFakeNodeName)
				})

				// Patching the selector is not synchronized with every
				// apiserver's admission cache (webhook configurations are
				// served through an informer), so the first creates can still
				// receive the old boundary denial on a fully fixed build.
				// Retry that specific denial; every other error is terminal.
				Eventually(func() error {
					createErr := APIClient.Create(ctx, foreignCR)
					if createErr == nil || k8serrors.IsAlreadyExists(createErr) {
						return nil
					}
					if strings.Contains(createErr.Error(), sbrparams.SBRForeignNamespaceErrMsgCore) {
						// Stale admission cache still enforcing the boundary:
						// the exclusion has not propagated yet, retry.
						return createErr
					}
					Expect(createErr).ToNot(HaveOccurred(),
						"Failed to create the foreign-namespace StorageBasedRemediation for node %q",
						sbrparams.SBRBoundaryFakeNodeName)

					return nil
				}, medik8sparams.DefaultTimeout, sbrparams.DefaultPollInterval).Should(Succeed(),
					"The foreign-namespace StorageBasedRemediation must be persisted while admission is bypassed")
				printCRYaml(ctx, sbrBoundaryGVK, "Created foreign-namespace StorageBasedRemediation",
					sbrparams.SBRBoundaryFakeNodeName, namespace.Name)

				By("Checking whether a running sbr-agent can acknowledge the ignore")

				// The gated remediation reconciler - the only component that
				// emits IgnoredUntrustedNamespace for StorageBasedRemediation
				// CRs - runs inside the sbr-agent DaemonSet; the manager
				// never watches remediation CRs. On clusters without a
				// running agent (no StorageBasedRemediationConfig, or no
				// shared storage to run one on) nobody watches the foreign
				// CR at all: it is ignored by absence, which is safe but
				// silent, so the positive acknowledgement below is only
				// asserted where an agent actually runs.
				if sbrAgentAvailableReplicas(ctx) > 0 {
					By("Waiting for the agent's boundary gate to report that the foreign CR is ignored")

					// Invariant violations are terminal: a finalizer or status
					// condition on the CR means a pre-fix controller processed it,
					// and retrying the wait could let a later poll pass after the
					// CR state changed back. Transient read failures carry no
					// information about the CR's state and are returned for a
					// retry instead.
					Eventually(func() error {
						liveCR, getErr := getSBRBoundaryCR(ctx, sbrBoundaryGVK,
							sbrparams.SBRBoundaryFakeNodeName, namespace.Name)
						if getErr != nil {
							return getErr
						}
						if err := assertSBRBoundaryCRUntouched(liveCR); err != nil {
							Expect(err).ToNot(HaveOccurred(),
								"A pre-fix build processed the foreign-namespace StorageBasedRemediation")
						}

						events, listErr := helpers.ListEventsForObject(ctx, EventsClient,
							helpers.InvolvedObjectRef{
								Kind:      "StorageBasedRemediation",
								Name:      sbrparams.SBRBoundaryFakeNodeName,
								Namespace: namespace.Name,
								UID:       string(foreignCR.GetUID()),
							})
						if listErr != nil {
							return listErr
						}

						for eventIdx := range events {
							event := &events[eventIdx]
							if event.Reason == sbrparams.IgnoredUntrustedNamespaceReason &&
								event.Type == corev1.EventTypeWarning {
								return nil
							}
						}

						return fmt.Errorf(
							"waiting for %s warning event on StorageBasedRemediation %s/%s",
							sbrparams.IgnoredUntrustedNamespaceReason, namespace.Name, sbrparams.SBRBoundaryFakeNodeName)
					}, sbrparams.NamespaceBoundaryEventTimeout, sbrparams.DefaultPollInterval).Should(Succeed(),
						"The SBR agent's boundary gate must positively acknowledge that it ignores a foreign-namespace CR")
				} else {
					By("No sbr-agent is running: the positive gate acknowledgement is not " +
						"observable on this cluster, verifying the negative invariants only")
					GinkgoWriter.Printf(
						"no sbr-agent DaemonSet with available replicas found - the " +
							"IgnoredUntrustedNamespace event for a foreign StorageBasedRemediation " +
							"is only emitted by the gated reconciler that runs inside the agent\n")
				}

				By("Verifying the foreign CR is never processed")

				Consistently(func() error {
					return verifyForeignCRIsIgnored(ctx, sbrBoundaryGVK,
						sbrparams.SBRBoundaryFakeNodeName, namespace.Name)
				}, sbrparams.NamespaceBoundaryObservationWindow, sbrparams.DefaultPollInterval).Should(Succeed(),
					"A foreign-namespace StorageBasedRemediation must never be processed")
			})

		It("Verify the SBR controller ignores a foreign-namespace StorageBasedRemediationConfig",
			reportxml.ID("2453"),
			Label(
				labels.TierResiliency,
				labels.DisruptionNonDestructive,
				labels.PlatformAny,
				labels.FrequencyNightly,
				labels.ComponentController,
				labels.StabilityCandidate,
			),
			func() {
				By("Creating a foreign namespace that bypasses the SBR admission webhooks")

				namespace := createSBRBoundaryNamespace(ctx)
				DeferCleanup(func() {
					Expect(deleteSBRBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Checking whether the SBR config webhook is deployed")

				// The OLM bundle ships only the remediation webhook through the
				// CSV; the config webhook is a dev-overlay extra (see
				// docs/admission-webhook-validation.md in the SBR PR). Where it
				// is deployed, exclude the generated namespace from it so the
				// foreign config reaches storage and exercises the manager's
				// gate; where it is not, nothing denies the create and no
				// bypass is needed.
				var configWebhookState *sbrWebhookState

				_, _, findErr := findSBRWebhookEntry(
					ctx, sbrparams.ConfigValidatingWebhookName)
				Expect(findErr).To(Or(BeNil(), MatchError(errSBRWebhookNotFound)),
					"SBR config webhook lookup must not fail for a reason other than absence")

				if findErr == nil {
					By("Patching the SBR config webhook to exclude only the generated namespace")

					var bypassErr error
					configWebhookState, bypassErr = bypassSBRWebhookForNamespace(
						ctx, sbrparams.ConfigValidatingWebhookName, namespace.Name)
					Expect(bypassErr).ToNot(HaveOccurred(),
						"Failed to scope the SBR config webhook away from namespace %q", namespace.Name)
					DeferCleanup(func() {
						Expect(restoreSBRWebhookNamespaceSelector(ctx, configWebhookState)).To(Succeed(),
							"SBR config webhook namespace selector must be restored")
					})
				} else {
					By("SBR config webhook is not deployed (OLM serves the remediation webhook only)")
					GinkgoWriter.Printf(
						"no SBR config webhook found - nothing denies foreign config creates, " +
							"skipping the admission bypass\n")
				}

				By("Creating a foreign-namespace StorageBasedRemediationConfig")

				foreignConfig := buildSBRBoundaryConfigCR(namespace.Name)
				createdTime := metav1.Now()
				// DeferCleanup runs LIFO: the manager log dump executes first,
				// then the CR dump, then the CR delete (which waits for the
				// object to be gone), then the cluster-scoped RBAC removal -
				// after the config is gone a pre-fix controller can no longer
				// recreate the bindings.
				DeferCleanup(func() {
					By("DeferCleanup: removing any agent RBAC a pre-fix build minted")
					cleanupSBRBoundaryAgentRBAC(ctx, namespace.Name)
				})
				DeferCleanup(func() {
					By("DeferCleanup: deleting the foreign-namespace StorageBasedRemediationConfig")
					cleanupForeignCR(ctx, foreignConfig)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the live foreign-namespace StorageBasedRemediationConfig")
					printCRYaml(ctx, sbrBoundaryConfigGVK,
						"Live foreign-namespace StorageBasedRemediationConfig at teardown",
						sbrparams.SBRBoundaryFakeConfigName, namespace.Name)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the SBR controller-manager log lines that mention the foreign config")
					printSBRManagerLogs(ctx, &createdTime, sbrparams.SBRBoundaryFakeConfigName)
				})

				// Same stale-admission-cache retry as the remediation spec:
				// the selector patch is not synchronized with every
				// apiserver's admission cache, so the first creates can still
				// receive the old boundary denial on a fully fixed build.
				// Retry that specific denial; every other error is terminal.
				Eventually(func() error {
					createErr := APIClient.Create(ctx, foreignConfig)
					if createErr == nil || k8serrors.IsAlreadyExists(createErr) {
						return nil
					}
					if strings.Contains(createErr.Error(), sbrparams.SBRForeignNamespaceErrMsgCore) {
						return createErr
					}
					Expect(createErr).ToNot(HaveOccurred(),
						"Failed to create the foreign-namespace StorageBasedRemediationConfig")

					return nil
				}, medik8sparams.DefaultTimeout, sbrparams.DefaultPollInterval).Should(Succeed(),
					"The foreign-namespace StorageBasedRemediationConfig must be persisted while admission is bypassed")
				printCRYaml(ctx, sbrBoundaryConfigGVK, "Created foreign-namespace StorageBasedRemediationConfig",
					sbrparams.SBRBoundaryFakeConfigName, namespace.Name)

				By("Waiting for the manager's boundary gate to report that the foreign config is ignored")

				// Unlike remediation CRs - whose gated reconciler runs inside
				// the sbr-agent - the gated config reconciler runs in the
				// controller-manager, so this positive acknowledgement is
				// observable on every cluster, with or without a running
				// agent. Invariant violations are terminal (see the
				// remediation spec); transient read failures are returned
				// for a retry.
				Eventually(func() error {
					liveCR, getErr := getSBRBoundaryCR(ctx, sbrBoundaryConfigGVK,
						sbrparams.SBRBoundaryFakeConfigName, namespace.Name)
					if getErr != nil {
						return getErr
					}
					if err := assertSBRBoundaryCRUntouched(liveCR); err != nil {
						Expect(err).ToNot(HaveOccurred(),
							"A pre-fix build processed the foreign-namespace StorageBasedRemediationConfig")
					}

					// The footprint must be absent at every observation point,
					// not only after the acknowledgement arrives: checking it
					// only in the later Consistently would miss a transient
					// mint that a regressed controller cleaned up before the
					// gate event. A mint is terminal evidence, never
					// retryable.
					if err := verifyNoAgentFootprint(ctx, namespace.Name); err != nil {
						Expect(err).ToNot(HaveOccurred(),
							"A pre-fix build minted the agent footprint for a foreign-namespace config")
					}

					events, listErr := helpers.ListEventsForObject(ctx, EventsClient,
						helpers.InvolvedObjectRef{
							Kind:      "StorageBasedRemediationConfig",
							Name:      sbrparams.SBRBoundaryFakeConfigName,
							Namespace: namespace.Name,
							UID:       string(foreignConfig.GetUID()),
						})
					if listErr != nil {
						return listErr
					}

					for eventIdx := range events {
						event := &events[eventIdx]
						if event.Reason == sbrparams.IgnoredUntrustedNamespaceReason &&
							event.Type == corev1.EventTypeWarning {
							return nil
						}
					}

					return fmt.Errorf(
						"waiting for %s warning event on StorageBasedRemediationConfig %s/%s",
						sbrparams.IgnoredUntrustedNamespaceReason, namespace.Name, sbrparams.SBRBoundaryFakeConfigName)
				}, sbrparams.NamespaceBoundaryEventTimeout, sbrparams.DefaultPollInterval).Should(Succeed(),
					"The SBR manager must positively acknowledge that it ignores a foreign-namespace config")

				By("Verifying the privileged agent footprint is never minted in the foreign namespace")

				// The config path is the CVE's actual escalation primitive:
				// on a pre-fix build the controller-manager mints privileged
				// RBAC for a tenant namespace from a foreign config (the
				// sbr-agent ServiceAccount, its ClusterRoleBinding, and the
				// privileged SCC binding) before creating the agent
				// DaemonSet. On a fixed build the Gate ignores the config
				// before any of these objects exist.
				Consistently(func() error {
					if err := verifyForeignCRIsIgnored(ctx, sbrBoundaryConfigGVK,
						sbrparams.SBRBoundaryFakeConfigName, namespace.Name); err != nil {
						return err
					}

					return verifyNoAgentFootprint(ctx, namespace.Name)
				}, sbrparams.NamespaceBoundaryObservationWindow, sbrparams.DefaultPollInterval).Should(Succeed(),
					"A foreign-namespace StorageBasedRemediationConfig must never mint the agent footprint")
			})
	})

// sweepSBRBoundaryNamespaces deletes namespaces leaked by a previous run that
// was hard-killed before its DeferCleanup could run. The webhook selector
// restore suffers the same fate, but a leaked NotIn expression only excludes a
// namespace that no longer exists, so sweeping the namespaces is enough to
// make the leftover selector inert.
func sweepSBRBoundaryNamespaces(ctx context.Context) {
	// Only namespaces this suite created are swept: the generated names
	// carry a suite label, so an unrelated namespace that happens to share
	// the prefix - created by an operator or a human - is never deleted.
	nsList := &corev1.NamespaceList{}
	err := APIClient.List(ctx, nsList,
		client.MatchingLabels{sbrBoundaryNamespaceLabel: sbrBoundaryNamespaceLabelValue})
	Expect(err).ToNot(HaveOccurred(), "Failed to list namespaces for the boundary sweep")

	for nsIdx := range nsList.Items {
		leakedNamespace := &nsList.Items[nsIdx]
		if leakedNamespace.DeletionTimestamp != nil {
			continue
		}

		GinkgoWriter.Printf("Sweeping leaked namespace %s from a previous run\n", leakedNamespace.Name)
		Expect(deleteSBRBoundaryNamespace(ctx, leakedNamespace)).To(Succeed(),
			"failed to sweep leaked namespace %q", leakedNamespace.Name)
	}
}

// buildSBRBoundaryCR builds an unstructured StorageBasedRemediation named
// after the target node in the given namespace. The SBR operator identifies
// the target node by metadata.name; spec is intentionally empty, matching
// buildSBR and the operator's own boundary e2e.
func buildSBRBoundaryCR(nodeName, namespace string) *unstructured.Unstructured {
	remediation := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": sbrparams.CRDGroup + "/" + sbrparams.CRDVersion,
			"kind":       "StorageBasedRemediation",
			"metadata": map[string]interface{}{
				"name":      nodeName,
				"namespace": namespace,
			},
			"spec": map[string]interface{}{},
		},
	}
	remediation.SetGroupVersionKind(sbrBoundaryGVK)

	return remediation
}

// buildSBRBoundaryConfigCR builds an unstructured
// StorageBasedRemediationConfig with a deterministic name and an empty spec
// (every spec field is optional; the config reconciler defaults them). The
// deterministic name keeps the cluster-scoped RBAC names a pre-fix build
// would mint predictable, so the footprint checks and cleanup can target
// them exactly.
func buildSBRBoundaryConfigCR(namespace string) *unstructured.Unstructured {
	config := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": sbrparams.CRDGroup + "/" + sbrparams.CRDVersion,
			"kind":       "StorageBasedRemediationConfig",
			"metadata": map[string]interface{}{
				"name":      sbrparams.SBRBoundaryFakeConfigName,
				"namespace": namespace,
			},
			"spec": map[string]interface{}{},
		},
	}
	config.SetGroupVersionKind(sbrBoundaryConfigGVK)

	return config
}

// sbrBoundaryNamespaceLabel marks the namespaces this suite creates, so the
// startup sweep can delete leaked ones without ever touching an unrelated
// namespace that happens to share a name prefix.
const (
	sbrBoundaryNamespaceLabel      = "test.medik8s.io/sbr-namespace-boundary"
	sbrBoundaryNamespaceLabelValue = "true"
)

// createSBRBoundaryNamespace creates a generated namespace for one
// namespace-boundary spec.
func createSBRBoundaryNamespace(ctx context.Context) *corev1.Namespace {
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "sbr-namespace-boundary-",
			Labels: map[string]string{
				sbrBoundaryNamespaceLabel: sbrBoundaryNamespaceLabelValue,
			},
		},
	}
	Expect(APIClient.Create(ctx, namespace)).To(Succeed(),
		"Failed to create the namespace-boundary test namespace")
	GinkgoWriter.Printf("Namespace boundary test namespace: %s\n", namespace.Name)

	return namespace
}

// deleteSBRBoundaryNamespace deletes the generated namespace and waits until
// it is gone. A missing namespace is already clean.
func deleteSBRBoundaryNamespace(
	ctx context.Context, namespace *corev1.Namespace,
) error {
	if namespace == nil || namespace.Name == "" {
		return nil
	}

	if err := APIClient.Delete(ctx, namespace); err != nil && !k8serrors.IsNotFound(err) {
		return err
	}

	Eventually(func() bool {
		current := &corev1.Namespace{}

		return k8serrors.IsNotFound(APIClient.Get(ctx, client.ObjectKey{Name: namespace.Name}, current))
	}, medik8sparams.DefaultTimeout, sbrparams.DefaultPollInterval).Should(BeTrue(),
		"Namespace %q must be deleted during cleanup", namespace.Name)

	return nil
}

// getSBRBoundaryCR fetches the live boundary CR. Read errors are returned
// for the caller to retry: a transient API failure carries no information
// about the CR's state.
func getSBRBoundaryCR(
	ctx context.Context, gvk schema.GroupVersionKind, crName, namespace string,
) (*unstructured.Unstructured, error) {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(gvk)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		return nil, fmt.Errorf("failed to get %s %s/%s: %w",
			gvk.Kind, namespace, crName, err)
	}

	return liveCR, nil
}

// assertSBRBoundaryCRUntouched checks the invariants that distinguish an
// ignored foreign-namespace CR from one a pre-fix controller processes: an
// honored CR gains the operator's finalizer and status conditions (for a
// remediation, a NodeNotFound error, since the CR targets a node that does
// not exist; for a config, the agent rollout conditions), while an ignored
// one is never touched. Violating invariants are terminal evidence - a
// pre-fix build processed the CR - never a retryable state.
func assertSBRBoundaryCRUntouched(liveCR *unstructured.Unstructured) error {
	kind := liveCR.GetKind()
	crName, namespace := liveCR.GetName(), liveCR.GetNamespace()

	if finalizers := liveCR.GetFinalizers(); len(finalizers) > 0 {
		return fmt.Errorf("foreign %s %s/%s must not gain finalizers, got %v",
			kind, namespace, crName, finalizers)
	}

	conditions, _, err := unstructured.NestedSlice(liveCR.Object, "status", "conditions")
	if err != nil {
		return fmt.Errorf("failed to read status conditions from %s %s/%s: %w",
			kind, namespace, crName, err)
	}

	if len(conditions) > 0 {
		return fmt.Errorf("foreign %s %s/%s must not gain status conditions, got %d",
			kind, namespace, crName, len(conditions))
	}

	return nil
}

// verifyForeignCRIsIgnored composes the fetch and the untouched check for
// the Consistently observation windows: any error - transient read failure
// or invariant violation - fails the window, because a poll that cannot
// observe the CR proves nothing.
func verifyForeignCRIsIgnored(
	ctx context.Context, gvk schema.GroupVersionKind, crName, namespace string,
) error {
	liveCR, err := getSBRBoundaryCR(ctx, gvk, crName, namespace)
	if err != nil {
		return err
	}

	return assertSBRBoundaryCRUntouched(liveCR)
}

// verifySBRBoundaryBuild fails fast when the cluster runs an SBR build that
// predates the trusted-namespace boundary
// (medik8s/storage-based-remediation#235). A pre-boundary build passes the
// Ready check in BeforeAll and then fails every boundary spec with
// confusing timeouts: it has no Gate to emit IgnoredUntrustedNamespace and
// no admission webhook to deny foreign CRs. Two deployment-level markers
// separate the builds cheaply, without depending on image tags or log
// access: only boundary builds give the controller-manager the
// DEPLOYMENT_NAMESPACE env (the boundary resolves it as its only trust
// source and fails closed without it), and only their bundle carries the
// validating webhook definitions.
func verifySBRBoundaryBuild(ctx context.Context, sbrDeployment *deployment.Builder) {
	Expect(sbrDeployment.Definition.Spec.Template.Spec.Containers).ToNot(BeEmpty(),
		"SBR deployment has no containers")
	envFound := false

	for _, envVar := range sbrDeployment.Definition.Spec.Template.Spec.Containers[0].Env {
		if envVar.Name == sbrparams.DeploymentNamespaceEnvVar {
			envFound = true

			break
		}
	}

	Expect(envFound).To(BeTrue(),
		"the deployed SBR build predates the trusted-namespace boundary: the controller-manager "+
			"has no %s env. Deploy medik8s/storage-based-remediation#235 (expected head 5327f137), "+
			"not an upstream main snapshot",
		sbrparams.DeploymentNamespaceEnvVar)

	// The remediation webhook is the OLM bundle's only CSV webhook
	// definition and must always be present. The config webhook is a
	// dev-overlay extra (make deploy-webhook): production keeps it
	// disabled (see docs/admission-webhook-validation.md in the SBR PR),
	// so its absence is a deployment mode, not a wrong-build signal.
	_, _, err := findSBRWebhookEntry(ctx, sbrparams.ValidatingWebhookName)
	switch {
	case err == nil:
	case errors.Is(err, errSBRWebhookNotFound):
		Expect(err).ToNot(HaveOccurred(),
			"the deployed SBR bundle predates the trusted-namespace boundary: %v. "+
				"Deploy medik8s/storage-based-remediation#235 (expected head 5327f137)",
			err)
	default:
		// A transient lookup failure is not a bundle verdict.
		Expect(err).ToNot(HaveOccurred(), "failed to look up the SBR remediation admission webhook")
	}

	if _, _, err := findSBRWebhookEntry(ctx, sbrparams.ConfigValidatingWebhookName); err != nil {
		Expect(err).To(MatchError(errSBRWebhookNotFound),
			"SBR config webhook lookup must not fail for a reason other than absence")
		GinkgoWriter.Printf(
			"SBR config webhook is not deployed (the OLM bundle serves the remediation " +
				"webhook only); the config spec will skip the admission bypass\n")
	}
}

// sbrAgentAvailableReplicas returns the number of available sbr-agent pods
// across the cluster, 0 when no agent DaemonSet exists. The DaemonSet is
// minted by the config reconciler in a StorageBasedRemediationConfig's
// namespace, so clusters without a config - or without the shared storage
// the agent needs to run - legitimately have none, and the positive gate
// acknowledgement for remediation CRs is not observable there.
func sbrAgentAvailableReplicas(ctx context.Context) int32 {
	daemonSetList := &appsv1.DaemonSetList{}
	err := APIClient.List(ctx, daemonSetList,
		client.MatchingLabels{sbrparams.SBRAgentDaemonSetAppLabelKey: sbrparams.SBRAgentName})
	Expect(err).ToNot(HaveOccurred(), "Failed to list sbr-agent DaemonSets")

	var available int32

	for dsIdx := range daemonSetList.Items {
		available += daemonSetList.Items[dsIdx].Status.NumberAvailable
	}

	return available
}

// sbrAgentDaemonSetName returns the name the config controller gives the
// agent DaemonSet it creates for the boundary config CR
// (sbr-agent-<configName>); the ServiceAccount it mounts is the shared
// sbr-agent one, but the DaemonSet itself is per-config.
func sbrAgentDaemonSetName() string {
	return fmt.Sprintf("sbr-agent-%s", sbrparams.SBRBoundaryFakeConfigName)
}

// verifyNoAgentFootprint asserts that none of the privileged objects the
// config reconciler mints for an honored StorageBasedRemediationConfig exist
// in the given namespace: the sbr-agent ServiceAccount and DaemonSet, the
// ClusterRoleBinding to the operator's agent ClusterRole, and the
// ClusterRoleBinding granting the privileged SCC. The names are the
// operator's own deterministic naming, so their absence is a direct check of
// the CVE's escalation primitive.
func verifyNoAgentFootprint(ctx context.Context, namespace string) error {
	serviceAccount := &corev1.ServiceAccount{}
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name: sbrparams.SBRAgentName, Namespace: namespace,
	}, serviceAccount); err == nil {
		return fmt.Errorf("ServiceAccount %s/%s must not be created for a foreign-namespace config",
			namespace, sbrparams.SBRAgentName)
	} else if !k8serrors.IsNotFound(err) {
		return err
	}

	// The config controller names the agent DaemonSet after the config that
	// owns it (sbr-agent-<configName>), so the lookup must use the
	// config-specific name - a plain "sbr-agent" lookup would never match
	// and silently prove nothing.
	daemonSet := &appsv1.DaemonSet{}
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name: sbrAgentDaemonSetName(), Namespace: namespace,
	}, daemonSet); err == nil {
		return fmt.Errorf("DaemonSet %s/%s must not be created for a foreign-namespace config",
			namespace, sbrAgentDaemonSetName())
	} else if !k8serrors.IsNotFound(err) {
		return err
	}

	agentBinding := &rbacv1.ClusterRoleBinding{}
	agentBindingName := fmt.Sprintf(sbrparams.SBRAgentClusterRoleBindingFormat,
		namespace, sbrparams.SBRBoundaryFakeConfigName)
	if err := APIClient.Get(ctx, client.ObjectKey{Name: agentBindingName}, agentBinding); err == nil {
		return fmt.Errorf("ClusterRoleBinding %q must not be created for a foreign-namespace config",
			agentBindingName)
	} else if !k8serrors.IsNotFound(err) {
		return err
	}

	sccBinding := &rbacv1.ClusterRoleBinding{}
	sccBindingName := fmt.Sprintf(sbrparams.SBRAgentPrivilegedSCCBindingFormat, namespace)
	if err := APIClient.Get(ctx, client.ObjectKey{Name: sccBindingName}, sccBinding); err == nil {
		return fmt.Errorf("privileged-SCC ClusterRoleBinding %q must not be created for a "+
			"foreign-namespace config", sccBindingName)
	} else if !k8serrors.IsNotFound(err) {
		return err
	}

	return nil
}

// cleanupSBRBoundaryAgentRBAC removes the cluster-scoped agent RBAC a
// pre-fix build may have minted from the foreign config. On a fixed build
// none of it exists and the deletes are no-ops; namespaced objects (the
// ServiceAccount, the DaemonSet) are garbage collected with the namespace.
func cleanupSBRBoundaryAgentRBAC(ctx context.Context, namespace string) {
	bindingNames := []string{
		fmt.Sprintf(sbrparams.SBRAgentClusterRoleBindingFormat,
			namespace, sbrparams.SBRBoundaryFakeConfigName),
		fmt.Sprintf(sbrparams.SBRAgentPrivilegedSCCBindingFormat, namespace),
	}

	for _, bindingName := range bindingNames {
		binding := &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: bindingName},
		}
		if err := APIClient.Delete(ctx, binding); err != nil && !k8serrors.IsNotFound(err) {
			GinkgoWriter.Printf("WARNING: failed to delete ClusterRoleBinding %q: %v\n",
				bindingName, err)
		}
	}
}

// printCRYaml dumps the live foreign-namespace CR as YAML through
// GinkgoWriter, so a failed run's output shows exactly what was created and
// what the controller did -- or did not do -- to it: a pre-fix build that
// processes the CR leaves a finalizer and status conditions visible right in
// the failure log. GinkgoWriter emits on failure (or with
// -ginkgo.always-emit-ginkgo-writer), so a passing run stays quiet.
func printCRYaml(
	ctx context.Context, gvk schema.GroupVersionKind, message, crName, namespace string,
) {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(gvk)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		GinkgoWriter.Printf("%s: failed to get %s %s/%s: %v\n",
			message, gvk.Kind, namespace, crName, err)

		return
	}

	yamlBytes, err := yaml.Marshal(liveCR.Object)
	if err != nil {
		GinkgoWriter.Printf("%s: failed to marshal %s %s/%s: %v\n",
			message, gvk.Kind, namespace, crName, err)

		return
	}

	GinkgoWriter.Printf("%s:\n%s\n", message, string(yamlBytes))
}

// printSBRManagerLogs dumps the controller-manager pod-log lines that
// mention the foreign CR, fetched from every replica behind the deployment
// and bounded to the moment just before the CR started being created. Only
// the leader replica reconciles, but leadership can move mid-spec, so every
// replica is checked and prefixed with its pod name. Like the CR YAML dump
// this goes to GinkgoWriter: emitted on failure (or with
// -ginkgo.always-emit-ginkgo-writer), quiet on pass. It is reporting
// evidence only - the spec's assertions use the event and the CR invariants,
// never these logs.
func printSBRManagerLogs(ctx context.Context, createdTime *metav1.Time, crName string) {
	sbrDeployment, err := deployment.Pull(
		APIClient, sbrparams.OperatorDeploymentName, medik8sparams.OperatorNs)
	if err != nil {
		GinkgoWriter.Printf("controller logs: failed to pull the SBR deployment: %v\n", err)

		return
	}

	podList := &corev1.PodList{}
	if err := APIClient.List(ctx, podList,
		client.InNamespace(medik8sparams.OperatorNs),
		client.MatchingLabels(sbrDeployment.Definition.Spec.Selector.MatchLabels),
	); err != nil {
		GinkgoWriter.Printf("controller logs: failed to list SBR controller pods: %v\n", err)

		return
	}

	for podIdx := range podList.Items {
		pod := &podList.Items[podIdx]
		logs, logErr := APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).GetLogs(
			pod.Name, &corev1.PodLogOptions{SinceTime: createdTime}).DoRaw(ctx)
		if logErr != nil {
			GinkgoWriter.Printf("controller logs: failed to get logs from pod %s: %v\n",
				pod.Name, logErr)

			continue
		}

		matching := filterLinesMentioningCR(string(logs), crName)
		if matching == "" {
			GinkgoWriter.Printf(
				"controller logs: pod %s has no lines mentioning %q or untrusted-namespace handling\n",
				pod.Name, crName)

			continue
		}

		GinkgoWriter.Printf("SBR controller-manager %s, lines mentioning %q:\n%s\n",
			pod.Name, crName, matching)
	}
}

// printSBRAgentLogs dumps the sbr-agent pod-log lines that mention the
// foreign CR from every agent pod cluster-wide. The gated remediation
// reconciler - the only component that can positively acknowledge ignoring
// a foreign StorageBasedRemediation - runs inside the agent, so these lines
// are the primary evidence for the remediation spec; the manager's silence
// (see printSBRManagerLogs) is by design, it never watches remediation CRs.
// When no agent is running the helper says so explicitly, which doubles as
// the in-log explanation of why the spec skipped the positive
// acknowledgement. Reporting evidence only.
func printSBRAgentLogs(ctx context.Context, createdTime *metav1.Time, crName string) {
	podList := &corev1.PodList{}
	if err := APIClient.List(ctx, podList,
		client.MatchingLabels{sbrparams.SBRAgentDaemonSetAppLabelKey: sbrparams.SBRAgentName},
	); err != nil {
		GinkgoWriter.Printf("agent logs: failed to list sbr-agent pods: %v\n", err)

		return
	}

	if len(podList.Items) == 0 {
		GinkgoWriter.Printf(
			"agent logs: no sbr-agent pods are running - nothing watches " +
				"StorageBasedRemediation CRs on this cluster\n")

		return
	}

	for podIdx := range podList.Items {
		pod := &podList.Items[podIdx]
		logs, logErr := APIClient.CoreV1Interface.Pods(pod.Namespace).GetLogs(
			pod.Name, &corev1.PodLogOptions{SinceTime: createdTime}).DoRaw(ctx)
		if logErr != nil {
			GinkgoWriter.Printf("agent logs: failed to get logs from pod %s/%s: %v\n",
				pod.Namespace, pod.Name, logErr)

			continue
		}

		matching := filterLinesMentioningCR(string(logs), crName)
		if matching == "" {
			GinkgoWriter.Printf(
				"agent logs: pod %s/%s has no lines mentioning %q or untrusted-namespace handling\n",
				pod.Namespace, pod.Name, crName)

			continue
		}

		GinkgoWriter.Printf("sbr-agent %s/%s, lines mentioning %q:\n%s\n",
			pod.Namespace, pod.Name, crName, matching)
	}
}

// filterLinesMentioningCR keeps the pod-log lines that mention the foreign
// CR by name or any untrusted-namespace handling, mirroring the SNR boundary
// suite's dump helper.
func filterLinesMentioningCR(logs, crName string) string {
	var matching []string

	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, crName) ||
			strings.Contains(strings.ToLower(line), "untrusted") {
			matching = append(matching, line)
		}
	}

	return strings.Join(matching, "\n")
}

// bypassSBRWebhookForNamespace temporarily changes the namespace selector of
// the named SBR admission webhook so it no longer matches the generated test
// namespace, allowing the boundary CRs to reach storage and exercise the
// controller-side Gate. The exclusion is surgical: a
// kubernetes.io/metadata.name NotIn expression is appended to the selector's
// existing terms, so every other namespace keeps its current admission
// behavior.
func bypassSBRWebhookForNamespace(
	ctx context.Context, webhookName, namespaceName string,
) (*sbrWebhookState, error) {
	if namespaceName == "" {
		return nil, fmt.Errorf("cannot bypass webhook %q for an empty namespace", webhookName)
	}

	configuration, index, err := findSBRWebhookEntry(ctx, webhookName)
	if err != nil {
		return nil, err
	}

	// Deep-copy the original selector: the bypass PATCH decodes the server
	// response into configuration, and with a non-nil selector that decode
	// overwrites the very LabelSelector a plain pointer assignment would
	// alias - the restore would then reapply the bypass selector and leak
	// the exclusion. DeepCopy on a nil selector returns nil, which the
	// restore writes back as no selector at all.
	originalSelector := configuration.Webhooks[index].NamespaceSelector.DeepCopy()
	selector := originalSelector.DeepCopy()
	if selector == nil {
		selector = &metav1.LabelSelector{}
	}
	selector.MatchExpressions = append(selector.MatchExpressions, metav1.LabelSelectorRequirement{
		Key:      corev1.LabelMetadataName,
		Operator: metav1.LabelSelectorOpNotIn,
		Values:   []string{namespaceName},
	})

	if err := patchSBRWebhookNamespaceSelector(ctx, configuration, index, selector); err != nil {
		return nil, err
	}

	GinkgoWriter.Printf("SBR webhook %s temporarily bypassed for namespace %s\n",
		webhookName, namespaceName)

	return &sbrWebhookState{
		configuration:    configuration,
		index:            index,
		originalSelector: originalSelector,
	}, nil
}

// restoreSBRWebhookNamespaceSelector restores the exact original namespace
// selector captured before the temporary bypass.
func restoreSBRWebhookNamespaceSelector(
	ctx context.Context, state *sbrWebhookState,
) error {
	if state == nil || state.configuration == nil {
		return nil
	}

	return patchSBRWebhookNamespaceSelector(
		ctx, state.configuration, state.index, state.originalSelector)
}

// errSBRWebhookNotFound is the sentinel for "the named webhook entry is
// absent from every ValidatingWebhookConfiguration". Callers distinguish it
// from lookup failures with errors.Is: a transient API failure must never be
// mistaken for a deployment mode (a missing config webhook means the dev
// overlay is not deployed; a missing remediation webhook means the deployed
// bundle predates the boundary).
var errSBRWebhookNotFound = errors.New("SBR admission webhook not found")

// findSBRWebhookEntry locates the named SBR admission webhook entry
// dynamically rather than assuming the enclosing ValidatingWebhookConfiguration
// name: on OLM installs OLM derives the configuration from the CSV webhook
// definition. Absence is reported through errSBRWebhookNotFound so callers
// can tell it apart from a failed lookup.
func findSBRWebhookEntry(
	ctx context.Context, webhookName string,
) (*admissionregistrationv1.ValidatingWebhookConfiguration, int, error) {
	configList := &admissionregistrationv1.ValidatingWebhookConfigurationList{}
	if err := APIClient.List(ctx, configList); err != nil {
		return nil, -1, fmt.Errorf("failed to list ValidatingWebhookConfigurations: %w", err)
	}

	for configIdx := range configList.Items {
		configuration := &configList.Items[configIdx]

		for webhookIdx := range configuration.Webhooks {
			if configuration.Webhooks[webhookIdx].Name == webhookName {
				return configuration, webhookIdx, nil
			}
		}
	}

	return nil, -1, fmt.Errorf(
		"%w: no ValidatingWebhookConfiguration contains webhook %q",
		errSBRWebhookNotFound, webhookName)
}

// patchSBRWebhookNamespaceSelector applies a JSON Patch to one field of one
// webhook entry, avoiding a whole-object update of shared admission state.
func patchSBRWebhookNamespaceSelector(
	ctx context.Context,
	configuration *admissionregistrationv1.ValidatingWebhookConfiguration,
	index int,
	selector *metav1.LabelSelector,
) error {
	patch := []jsonPatchOperation{{
		Op:    "add",
		Path:  "/webhooks/" + strconv.Itoa(index) + "/namespaceSelector",
		Value: selector,
	}}
	patchBytes, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("failed to marshal SBR webhook JSON patch: %w", err)
	}

	if err := APIClient.Patch(
		ctx, configuration, client.RawPatch(types.JSONPatchType, patchBytes),
	); err != nil {
		return fmt.Errorf("failed to patch SBR webhook %q: %w",
			configuration.Webhooks[index].Name, err)
	}

	return nil
}

// cleanupForeignCR force-removes the foreign-namespace boundary CR: when a
// pre-fix controller has added its finalizer, the finalizer is stripped
// first (the Gate would release only SBR-owned finalizers on a fixed
// build), the CR is deleted and waited for. Safe to call when the CR was
// never created or is already gone.
func cleanupForeignCR(ctx context.Context, resource *unstructured.Unstructured) {
	if resource == nil {
		return
	}

	current := resource.DeepCopy()

	Eventually(func() error {
		liveCR := &unstructured.Unstructured{}
		liveCR.SetGroupVersionKind(current.GroupVersionKind())
		err := APIClient.Get(ctx, client.ObjectKey{
			Name:      current.GetName(),
			Namespace: current.GetNamespace(),
		}, liveCR)
		if k8serrors.IsNotFound(err) {
			return nil
		}

		if err != nil {
			return err
		}

		// A pre-fix controller may hold the CR with its finalizer; strip it
		// and let the controller settle. The strip stays conditional, but
		// the delete runs for every still-present CR - deletes are
		// idempotent, so this both performs the first delete and retries
		// one that failed transiently, including for untouched CRs that
		// never carry finalizers on a fixed build.
		if len(liveCR.GetFinalizers()) > 0 {
			stripped := liveCR.DeepCopy()
			stripped.SetFinalizers(nil)
			if updateErr := APIClient.Update(ctx, stripped); updateErr != nil &&
				!k8serrors.IsNotFound(updateErr) && !k8serrors.IsConflict(updateErr) {
				return updateErr
			}
		}

		if deleteErr := APIClient.Delete(ctx, liveCR); deleteErr != nil && !k8serrors.IsNotFound(deleteErr) {
			return deleteErr
		}

		return fmt.Errorf("%s %s/%s is still present",
			current.GetKind(), current.GetNamespace(), current.GetName())
	}, medik8sparams.DefaultTimeout, sbrparams.DefaultPollInterval).Should(Succeed(),
		"%s %s/%s must be deleted during cleanup",
		current.GetKind(), current.GetNamespace(), current.GetName())
}
