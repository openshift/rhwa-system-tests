package tests

import (
	"context"
	"encoding/json"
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
	corev1 "k8s.io/api/core/v1"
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

// Both specs are nondestructive by construction: every StorageBasedRemediation
// they create targets the fake node sbrparams.SBRBoundaryFakeNodeName, which
// the specs first verify does not exist. On a fixed build the controller-side
// Gate ignores the foreign CR before the node is ever looked up; on a pre-fix
// build the controller processes it and can only reach a NodeNotFound error -
// a safe assertion failure, because no node or agent by that name exists to
// remediate. Neither spec depends on cluster size, worker roles or storage.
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

			By("Sweeping leaked namespace-boundary namespaces from previous runs")

			sweepSBRBoundaryNamespaces(ctx)
		})

		It("Verify the SBR webhook rejects a StorageBasedRemediation outside the operator namespace",
			reportxml.ID("2350"),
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
			reportxml.ID("2350"),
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

				webhookState, bypassErr := bypassSBRWebhookForNamespace(ctx, namespace.Name)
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
				DeferCleanup(func() {
					By("DeferCleanup: deleting the foreign-namespace StorageBasedRemediation")
					cleanupForeignSBRCR(ctx, foreignCR)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the live foreign-namespace StorageBasedRemediation")
					printSBRCRYaml(ctx,
						"Live foreign-namespace StorageBasedRemediation at teardown",
						sbrparams.SBRBoundaryFakeNodeName, namespace.Name)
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
				printSBRCRYaml(ctx, "Created foreign-namespace StorageBasedRemediation",
					sbrparams.SBRBoundaryFakeNodeName, namespace.Name)

				By("Waiting for the controller to report that the foreign CR is ignored")

				// Invariant violations are terminal: a finalizer or status
				// condition on the CR means a pre-fix controller processed it,
				// and retrying the wait could let a later poll pass after the
				// CR state changed back. Only the missing acknowledgement is
				// retryable.
				Eventually(func() error {
					if err := verifyForeignSBRIsIgnored(
						ctx, sbrparams.SBRBoundaryFakeNodeName, namespace.Name); err != nil {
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
					"The SBR controller must positively acknowledge that it ignores a foreign-namespace CR")

				By("Verifying the foreign CR is never processed")

				Consistently(func() error {
					return verifyForeignSBRIsIgnored(
						ctx, sbrparams.SBRBoundaryFakeNodeName, namespace.Name)
				}, sbrparams.NamespaceBoundaryObservationWindow, sbrparams.DefaultPollInterval).Should(Succeed(),
					"A foreign-namespace StorageBasedRemediation must never be processed")
			})
	})

// sweepSBRBoundaryNamespaces deletes namespaces leaked by a previous run that
// was hard-killed before its DeferCleanup could run. The webhook selector
// restore suffers the same fate, but a leaked NotIn expression only excludes a
// namespace that no longer exists, so sweeping the namespaces is enough to
// make the leftover selector inert.
func sweepSBRBoundaryNamespaces(ctx context.Context) {
	nsList := &corev1.NamespaceList{}
	err := APIClient.List(ctx, nsList)
	Expect(err).ToNot(HaveOccurred(), "Failed to list namespaces for the boundary sweep")

	for nsIdx := range nsList.Items {
		leakedNamespace := &nsList.Items[nsIdx]
		if !strings.HasPrefix(leakedNamespace.Name, "sbr-namespace-boundary-") {
			continue
		}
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
	return &unstructured.Unstructured{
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
}

// createSBRBoundaryNamespace creates a generated namespace for one
// namespace-boundary spec.
func createSBRBoundaryNamespace(ctx context.Context) *corev1.Namespace {
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "sbr-namespace-boundary-",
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

// verifyForeignSBRIsIgnored checks every externally observable invariant that
// distinguishes an ignored foreign-namespace CR from one a pre-fix controller
// processes: an honored CR gains the operator's finalizer and status
// conditions (a NodeNotFound error, since the CR targets a node that does not
// exist), while an ignored one is never touched. The boundary Gate runs before
// the reconciler's node lookup, so these invariants hold exactly when the
// gate is enforced.
func verifyForeignSBRIsIgnored(ctx context.Context, crName, namespace string) error {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(sbrBoundaryGVK)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		return fmt.Errorf("failed to get foreign StorageBasedRemediation %s/%s: %w",
			namespace, crName, err)
	}

	if finalizers := liveCR.GetFinalizers(); len(finalizers) > 0 {
		return fmt.Errorf("foreign StorageBasedRemediation %s/%s must not gain finalizers, got %v",
			namespace, crName, finalizers)
	}

	conditions, _, err := unstructured.NestedSlice(liveCR.Object, "status", "conditions")
	if err != nil {
		return fmt.Errorf("failed to read status conditions from StorageBasedRemediation %s/%s: %w",
			namespace, crName, err)
	}

	if len(conditions) > 0 {
		return fmt.Errorf("foreign StorageBasedRemediation %s/%s must not gain status conditions, got %d",
			namespace, crName, len(conditions))
	}

	return nil
}

// printSBRCRYaml dumps the live foreign-namespace CR as YAML through
// GinkgoWriter, so a failed run's output shows exactly what was created and
// what the controller did -- or did not do -- to it: a pre-fix build that
// processes the CR leaves a finalizer and status conditions visible right in
// the failure log. GinkgoWriter emits on failure (or with
// -ginkgo.always-emit-ginkgo-writer), so a passing run stays quiet.
func printSBRCRYaml(ctx context.Context, message, crName, namespace string) {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(sbrBoundaryGVK)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		GinkgoWriter.Printf("%s: failed to get StorageBasedRemediation %s/%s: %v\n",
			message, namespace, crName, err)

		return
	}

	yamlBytes, err := yaml.Marshal(liveCR.Object)
	if err != nil {
		GinkgoWriter.Printf("%s: failed to marshal StorageBasedRemediation %s/%s: %v\n",
			message, namespace, crName, err)

		return
	}

	GinkgoWriter.Printf("%s:\n%s\n", message, string(yamlBytes))
}

// bypassSBRWebhookForNamespace temporarily changes the SBR remediation
// webhook's namespace selector so it no longer matches the generated test
// namespace, allowing a StorageBasedRemediation to reach storage and exercise
// the controller-side Gate. The exclusion is surgical: a
// kubernetes.io/metadata.name NotIn expression is appended to the selector's
// existing terms, so every other namespace keeps its current admission
// behavior.
func bypassSBRWebhookForNamespace(
	ctx context.Context, namespaceName string,
) (*sbrWebhookState, error) {
	if namespaceName == "" {
		return nil, fmt.Errorf("cannot bypass the SBR webhook for an empty namespace")
	}

	configuration, index, err := findSBRValidatingWebhook(ctx)
	if err != nil {
		return nil, err
	}

	originalSelector := configuration.Webhooks[index].NamespaceSelector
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

	GinkgoWriter.Printf("SBR webhook temporarily bypassed for namespace %s\n", namespaceName)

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

// findSBRValidatingWebhook locates the SBR remediation admission webhook
// entry dynamically rather than assuming the enclosing
// ValidatingWebhookConfiguration name: on OLM installs OLM derives the
// configuration from the CSV webhook definition.
func findSBRValidatingWebhook(
	ctx context.Context,
) (*admissionregistrationv1.ValidatingWebhookConfiguration, int, error) {
	configList := &admissionregistrationv1.ValidatingWebhookConfigurationList{}
	if err := APIClient.List(ctx, configList); err != nil {
		return nil, -1, fmt.Errorf("failed to list ValidatingWebhookConfigurations: %w", err)
	}

	for configIdx := range configList.Items {
		configuration := &configList.Items[configIdx]

		for webhookIdx := range configuration.Webhooks {
			if configuration.Webhooks[webhookIdx].Name == sbrparams.ValidatingWebhookName {
				return configuration, webhookIdx, nil
			}
		}
	}

	return nil, -1, fmt.Errorf(
		"no ValidatingWebhookConfiguration contains webhook %q", sbrparams.ValidatingWebhookName)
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
			sbrparams.ValidatingWebhookName, err)
	}

	return nil
}

// cleanupForeignSBRCR force-removes the foreign-namespace
// StorageBasedRemediation: when a pre-fix controller has added its finalizer,
// the finalizer is stripped first (the Gate would release only SBR-owned
// finalizers on a fixed build), the CR is deleted and waited for. Safe to
// call when the CR was never created or is already gone.
func cleanupForeignSBRCR(ctx context.Context, resource *unstructured.Unstructured) {
	if resource == nil {
		return
	}

	current := resource.DeepCopy()
	current.SetGroupVersionKind(sbrBoundaryGVK)

	if err := APIClient.Delete(ctx, current); err != nil && !k8serrors.IsNotFound(err) {
		GinkgoWriter.Printf("WARNING: failed to delete StorageBasedRemediation %s/%s: %v\n",
			current.GetNamespace(), current.GetName(), err)
	}

	Eventually(func() error {
		liveCR := &unstructured.Unstructured{}
		liveCR.SetGroupVersionKind(sbrBoundaryGVK)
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

		// A pre-fix controller may hold the CR with its finalizer; strip it,
		// let the controller settle, and delete again.
		if len(liveCR.GetFinalizers()) > 0 {
			stripped := liveCR.DeepCopy()
			stripped.SetFinalizers(nil)
			if updateErr := APIClient.Update(ctx, stripped); updateErr != nil &&
				!k8serrors.IsNotFound(updateErr) && !k8serrors.IsConflict(updateErr) {
				return updateErr
			}

			if deleteErr := APIClient.Delete(ctx, stripped); deleteErr != nil && !k8serrors.IsNotFound(deleteErr) {
				return deleteErr
			}
		}

		return fmt.Errorf("StorageBasedRemediation %s/%s is still present",
			current.GetNamespace(), current.GetName())
	}, medik8sparams.DefaultTimeout, sbrparams.DefaultPollInterval).Should(Succeed(),
		"StorageBasedRemediation %s/%s must be deleted during cleanup",
		current.GetNamespace(), current.GetName())
}
