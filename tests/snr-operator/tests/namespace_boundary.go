package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/snr-operator/internal/snrparams"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// snrWebhookState captures the validating-webhook configuration and the
// original namespace selector that must be restored after the test bypasses
// admission for its generated namespace.
type snrWebhookState struct {
	config           *admissionregistrationv1.ValidatingWebhookConfiguration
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

var _ = Describe("SNR Security - Namespace Boundary",
	Serial,
	Ordered,
	ContinueOnFailure,
	Label(labels.OperatorSNR, snrparams.Label),
	func() {
		ctx := context.Background()

		BeforeAll(func() {
			By("Verifying the SNR controller-manager deployment is ready")

			snrDeployment, err := deployment.Pull(
				APIClient, snrparams.OperatorDeploymentName, medik8sparams.OperatorNs)
			Expect(err).ToNot(HaveOccurred(), "Failed to get SNR deployment")
			Expect(snrDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
				"SNR deployment is not Ready")
		})

		It("Verify the SNR webhook rejects a SelfNodeRemediation outside the operator namespace",
			reportxml.ID("2442"),
			Label(
				labels.TierAcceptance,
				labels.DisruptionNonDestructive,
				labels.PlatformAny,
				labels.FrequencyPresubmit,
				labels.ComponentWebhook,
				labels.StabilityCandidate,
			),
			func() {
				By("Creating a foreign namespace for the admission test")

				namespace := createNamespaceBoundaryNamespace(ctx)
				DeferCleanup(func() {
					Expect(deleteNamespaceBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Verifying the fake target node name does not belong to a real cluster node")

				node := &corev1.Node{}
				nodeErr := APIClient.Get(ctx, client.ObjectKey{Name: snrparams.SNRTestNodeName}, node)
				Expect(k8serrors.IsNotFound(nodeErr)).To(BeTrue(),
					"Node %q must not exist in the cluster; otherwise the admission test could reboot it",
					snrparams.SNRTestNodeName)

				By("Attempting to create a SelfNodeRemediation in the foreign namespace")

				foreignCR := buildSNRCRInNamespace(
					"SelfNodeRemediation", snrparams.SNRTestNodeName, nil, namespace.Name)
				createErr := APIClient.Create(ctx, foreignCR)
				expectedErr := fmt.Sprintf(
					snrparams.SNRForeignNamespaceErrMsgFormat,
					snrparams.SNRTestNodeName,
					medik8sparams.OperatorNs,
					medik8sparams.OperatorNs,
					namespace.Name)
				Expect(createErr).To(HaveOccurred(),
					"Creating a SelfNodeRemediation outside %q must be rejected",
					medik8sparams.OperatorNs)
				GinkgoWriter.Printf(
					"API server blocked SelfNodeRemediation %s/%s through admission webhook %q: %v\n",
					namespace.Name, snrparams.SNRTestNodeName, snrparams.ValidatingWebhookName, createErr)
				Expect(createErr.Error()).To(ContainSubstring(expectedErr),
					"The admission error must name the trusted namespaces and the rejected namespace")

				By("Verifying the rejected SelfNodeRemediation was not persisted")

				Consistently(func() bool {
					liveCR := &unstructured.Unstructured{}
					liveCR.SetGroupVersionKind(snrGVK)

					return k8serrors.IsNotFound(APIClient.Get(ctx, client.ObjectKey{
						Name:      snrparams.SNRTestNodeName,
						Namespace: namespace.Name,
					}, liveCR))
				}, snrparams.NamespaceBoundaryObservationWindow, snrparams.DefaultPollInterval).Should(BeTrue(),
					"A rejected SelfNodeRemediation must never be persisted")
			})

		It("Verify the SNR controller ignores a foreign-namespace SelfNodeRemediation",
			reportxml.ID("2442"),
			Label(
				labels.TierResiliency,
				labels.DisruptionDestructive,
				labels.PlatformAny,
				labels.FrequencyNightly,
				labels.ComponentController,
				labels.StabilityCandidate,
			),
			func() {
				By("Verifying the cluster has enough Ready worker nodes")

				readyWorkerCount, countErr := helpers.CountReadyWorkerNodes(ctx, APIClient)
				Expect(countErr).ToNot(HaveOccurred(), "Failed to count Ready worker nodes")
				if readyWorkerCount < snrparams.NamespaceBoundaryMinWorkers {
					Skip(fmt.Sprintf(
						"namespace-boundary controller test needs at least %d Ready worker nodes, found %d",
						snrparams.NamespaceBoundaryMinWorkers, readyWorkerCount))
				}

				By("Selecting a Ready worker node without SNR remediation taints")

				targetNode, selectErr := helpers.SelectWorkerNode(ctx, APIClient)
				Expect(selectErr).ToNot(HaveOccurred(), "Failed to select the worker node under test")
				Expect(helpers.IsNodeReady(targetNode)).To(BeTrue(),
					"Target worker %q must be Ready before the test starts", targetNode.Name)

				By("Pre-cleaning any stale SelfNodeRemediation for the target worker")

				cleanupSNRCR(targetNode.Name)
				Expect(nodeHasSNRRemediationTaint(targetNode)).To(BeFalse(),
					"Target worker %q must not carry an SNR remediation taint before the test starts",
					targetNode.Name)
				originalBootID, bootErr := helpers.GetNodeBootIDFromAPI(ctx, APIClient, targetNode.Name)
				Expect(bootErr).ToNot(HaveOccurred(),
					"Must read the boot ID from worker %q", targetNode.Name)
				originalCreationTimestamp := targetNode.CreationTimestamp

				By("Creating a foreign namespace that bypasses the SNR webhook")

				namespace := createNamespaceBoundaryNamespace(ctx)
				DeferCleanup(func() {
					Expect(deleteNamespaceBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Patching the SNR webhook to exclude only the generated namespace")

				webhookState, bypassErr := bypassSNRWebhookForNamespace(ctx, namespace.Name)
				Expect(bypassErr).ToNot(HaveOccurred(),
					"Failed to scope the SNR webhook away from namespace %q", namespace.Name)
				DeferCleanup(func() {
					Eventually(func() error {
						return restoreSNRWebhookNamespaceSelector(ctx, webhookState)
					}, medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
						"SNR webhook namespace selector must be restored")
				})

				By("Creating a foreign-namespace SelfNodeRemediation for the target worker")

				foreignCR := buildSNRCRInNamespace(
					"SelfNodeRemediation", targetNode.Name, nil, namespace.Name)
				Expect(APIClient.Create(ctx, foreignCR)).To(Succeed(),
					"Failed to create the foreign-namespace SelfNodeRemediation for node %q",
					targetNode.Name)

				DeferCleanup(func() {
					By("DeferCleanup: deleting the foreign-namespace SelfNodeRemediation")
					deleteForeignNamespaceSNRCR(ctx, foreignCR)

					By("DeferCleanup: waiting for the target worker to become Ready")
					if readyErr := helpers.WaitForNodeReady(
						ctx, APIClient, targetNode.Name,
						snrparams.DefaultPollInterval, snrparams.NodeReadyTimeout,
						GinkgoWriter.Printf,
					); readyErr != nil {
						GinkgoWriter.Printf(
							"WARNING: worker %s did not become Ready within %s: %v\n",
							targetNode.Name, snrparams.NodeReadyTimeout, readyErr)
						AddReportEntry("namespace-boundary-recovery-failed",
							fmt.Sprintf("worker %s did not recover: %v", targetNode.Name, readyErr))
					}
				})

				By("Waiting for the controller to report that the foreign CR is ignored")

				Eventually(func() error {
					if err := verifyForeignSNRIsNotRemediated(
						ctx, targetNode.Name, namespace.Name, originalBootID,
						originalCreationTimestamp,
					); err != nil {
						return err
					}

					events, listErr := helpers.ListEventsForObject(ctx, EventsClient,
						helpers.InvolvedObjectRef{
							Kind:      "SelfNodeRemediation",
							Name:      targetNode.Name,
							Namespace: namespace.Name,
							UID:       string(foreignCR.GetUID()),
						})
					if listErr != nil {
						return listErr
					}

					for eventIdx := range events {
						event := &events[eventIdx]
						if event.Reason == snrparams.RemediationIgnoredWrongNamespaceReason &&
							event.Type == corev1.EventTypeWarning {
							return nil
						}
					}

					return fmt.Errorf(
						"waiting for %s warning event on SelfNodeRemediation %s/%s",
						snrparams.RemediationIgnoredWrongNamespaceReason, namespace.Name, targetNode.Name)
				}, snrparams.NamespaceBoundaryEventTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
					"The SNR controller must positively acknowledge that it ignores a foreign-namespace CR")

				By("Verifying the target worker is not remediated")

				Consistently(func() error {
					return verifyForeignSNRIsNotRemediated(
						ctx, targetNode.Name, namespace.Name, originalBootID,
						originalCreationTimestamp,
					)
				}, snrparams.NamespaceBoundaryObservationWindow, snrparams.DefaultPollInterval).Should(Succeed(),
					"Worker %q must not be remediated by a foreign-namespace SelfNodeRemediation",
					targetNode.Name)
			})
	})

// createNamespaceBoundaryNamespace creates a generated namespace carrying the
// label that the temporary webhook namespace selector excludes.
func createNamespaceBoundaryNamespace(ctx context.Context) *corev1.Namespace {
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "snr-namespace-boundary-",
			Labels: map[string]string{
				snrparams.WebhookBypassLabelKey: snrparams.WebhookBypassLabelValue,
			},
		},
	}
	Expect(APIClient.Create(ctx, namespace)).To(Succeed(),
		"Failed to create the namespace-boundary test namespace")
	GinkgoWriter.Printf("Namespace boundary test namespace: %s\n", namespace.Name)

	return namespace
}

// deleteNamespaceBoundaryNamespace deletes the generated namespace and waits
// until it is gone. A missing namespace is already clean.
func deleteNamespaceBoundaryNamespace(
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
	}, medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(BeTrue(),
		"Namespace %q must be deleted during cleanup", namespace.Name)

	return nil
}

// nodeHasSNRRemediationTaint reports whether the node carries either taint SNR
// can apply while remediating it.
func nodeHasSNRRemediationTaint(node *corev1.Node) bool {
	for _, taint := range node.Spec.Taints {
		if taint.Key == snrparams.SelfNodeRemediationTaintKey ||
			taint.Key == snrparams.OutOfServiceTaintKey {
			return true
		}
	}

	return false
}

// verifyForeignSNRIsNotRemediated checks every externally observable invariant
// that distinguishes an ignored foreign-namespace CR from one that is honored.
func verifyForeignSNRIsNotRemediated(
	ctx context.Context,
	nodeName, namespace, originalBootID string,
	originalCreationTimestamp metav1.Time,
) error {
	node := &corev1.Node{}
	if err := APIClient.Get(ctx, client.ObjectKey{Name: nodeName}, node); err != nil {
		return fmt.Errorf("failed to get worker %q: %w", nodeName, err)
	}

	if !helpers.IsNodeReady(node) {
		return fmt.Errorf("worker %q must remain Ready; a foreign-namespace CR must not remediate it", nodeName)
	}

	currentBootID, err := helpers.GetNodeBootIDFromAPI(ctx, APIClient, nodeName)
	if err != nil {
		return err
	}

	if currentBootID != originalBootID {
		return fmt.Errorf("worker %q rebooted: boot ID %q -> %q; a foreign-namespace CR must not remediate it",
			nodeName, originalBootID, currentBootID)
	}

	if !node.CreationTimestamp.Equal(&originalCreationTimestamp) {
		return fmt.Errorf("worker %q was recreated: creation timestamp %q -> %q",
			nodeName, originalCreationTimestamp, node.CreationTimestamp)
	}

	if nodeHasSNRRemediationTaint(node) {
		return fmt.Errorf("worker %q carries an SNR remediation taint; a foreign-namespace CR must not remediate it",
			nodeName)
	}

	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(snrGVK)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      nodeName,
		Namespace: namespace,
	}, liveCR); err != nil {
		return fmt.Errorf("failed to get foreign SelfNodeRemediation %s/%s: %w",
			namespace, nodeName, err)
	}

	if finalizers := liveCR.GetFinalizers(); len(finalizers) > 0 {
		return fmt.Errorf("foreign SelfNodeRemediation %s/%s must not gain finalizers, got %v",
			namespace, nodeName, finalizers)
	}

	conditions, _, err := unstructured.NestedSlice(liveCR.Object, "status", "conditions")
	if err != nil {
		return fmt.Errorf("failed to read status conditions from SelfNodeRemediation %s/%s: %w",
			namespace, nodeName, err)
	}

	if len(conditions) > 0 {
		return fmt.Errorf("foreign SelfNodeRemediation %s/%s must not gain status conditions, got %d",
			namespace, nodeName, len(conditions))
	}

	return nil
}

// bypassSNRWebhookForNamespace temporarily changes the SNR webhook's namespace
// selector so it does not match the generated test namespace, allowing a CR to
// reach storage and exercise the controller-side guard.
func bypassSNRWebhookForNamespace(
	ctx context.Context, namespaceName string,
) (*snrWebhookState, error) {
	if namespaceName == "" {
		return nil, fmt.Errorf("cannot bypass the SNR webhook for an empty namespace")
	}

	config, index, err := findSNRValidatingWebhook(ctx)
	if err != nil {
		return nil, err
	}

	originalSelector := config.Webhooks[index].NamespaceSelector
	selector := &metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{{
			Key:      snrparams.WebhookBypassLabelKey,
			Operator: metav1.LabelSelectorOpDoesNotExist,
		}},
	}

	if err := patchWebhookNamespaceSelector(ctx, config, index, selector); err != nil {
		return nil, err
	}

	GinkgoWriter.Printf("SNR webhook temporarily bypassed for namespace %s\n", namespaceName)

	return &snrWebhookState{
		config:           config,
		index:            index,
		originalSelector: originalSelector,
	}, nil
}

// restoreSNRWebhookNamespaceSelector restores the exact original namespace
// selector captured before the temporary bypass.
func restoreSNRWebhookNamespaceSelector(
	ctx context.Context, state *snrWebhookState,
) error {
	if state == nil || state.config == nil {
		return nil
	}

	return patchWebhookNamespaceSelector(
		ctx, state.config, state.index, state.originalSelector)
}

// findSNRValidatingWebhook locates the SNR admission webhook entry dynamically
// rather than assuming the enclosing ValidatingWebhookConfiguration name.
func findSNRValidatingWebhook(
	ctx context.Context,
) (*admissionregistrationv1.ValidatingWebhookConfiguration, int, error) {
	configList := &admissionregistrationv1.ValidatingWebhookConfigurationList{}
	if err := APIClient.List(ctx, configList); err != nil {
		return nil, -1, fmt.Errorf("failed to list ValidatingWebhookConfigurations: %w", err)
	}

	for configIdx := range configList.Items {
		config := &configList.Items[configIdx]

		for webhookIdx := range config.Webhooks {
			if config.Webhooks[webhookIdx].Name == snrparams.ValidatingWebhookName {
				return config, webhookIdx, nil
			}
		}
	}

	return nil, -1, fmt.Errorf(
		"no ValidatingWebhookConfiguration contains webhook %q", snrparams.ValidatingWebhookName)
}

// patchWebhookNamespaceSelector applies a JSON Patch to one field of one
// webhook entry, avoiding a whole-object update of shared admission state.
func patchWebhookNamespaceSelector(
	ctx context.Context,
	config *admissionregistrationv1.ValidatingWebhookConfiguration,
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
		return fmt.Errorf("failed to marshal SNR webhook JSON patch: %w", err)
	}

	if err := APIClient.Patch(
		ctx, config, client.RawPatch(types.JSONPatchType, patchBytes),
	); err != nil {
		return fmt.Errorf("failed to patch SNR webhook %q: %w",
			snrparams.ValidatingWebhookName, err)
	}

	return nil
}

// deleteForeignNamespaceSNRCR deletes the foreign-namespace CR and waits for it
// to disappear. It is safe to call when the CR was never created or is already
// gone.
func deleteForeignNamespaceSNRCR(
	ctx context.Context, resource *unstructured.Unstructured,
) {
	if resource == nil {
		return
	}

	current := resource.DeepCopy()
	current.SetGroupVersionKind(snrGVK)

	if err := APIClient.Delete(ctx, current); err != nil && !k8serrors.IsNotFound(err) {
		GinkgoWriter.Printf("WARNING: failed to delete SelfNodeRemediation %s/%s: %v\n",
			current.GetNamespace(), current.GetName(), err)

		return
	}

	Eventually(func() bool {
		liveCR := &unstructured.Unstructured{}
		liveCR.SetGroupVersionKind(snrGVK)

		return k8serrors.IsNotFound(APIClient.Get(ctx, client.ObjectKey{
			Name:      current.GetName(),
			Namespace: current.GetNamespace(),
		}, liveCR))
	}, snrparams.RemediationCRDeletionTimeout, snrparams.DefaultPollInterval).Should(BeTrue(),
		"SelfNodeRemediation %s/%s must be deleted during cleanup",
		current.GetNamespace(), current.GetName())
}
