package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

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
	"sigs.k8s.io/yaml"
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
				labels.DisruptionNonDestructive,
				labels.PlatformAny,
				labels.FrequencyNightly,
				labels.ComponentController,
				labels.StabilityCandidate,
			),
			func() {
				// The CR targets the fake node snrparams.SNRTestNodeName, never a
				// real one: the trusted-namespace gate runs before the reconciler
				// ever looks the node up, so the ignore is observable through the
				// warning event and the CR staying untouched. A pre-fix build that
				// honors the CR instead adds a finalizer and NodeNotFound status
				// conditions -- a safe assertion failure, because no agent or node
				// named snrparams.SNRTestNodeName exists to remediate.
				By("Verifying the fake target node name does not belong to a real cluster node")

				node := &corev1.Node{}
				nodeErr := APIClient.Get(ctx, client.ObjectKey{Name: snrparams.SNRTestNodeName}, node)
				Expect(k8serrors.IsNotFound(nodeErr)).To(BeTrue(),
					"Node %q must not exist in the cluster; otherwise the controller test could reboot it",
					snrparams.SNRTestNodeName)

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

				By("Creating a foreign-namespace SelfNodeRemediation for the fake node")

				foreignCR := buildSNRCRInNamespace(
					"SelfNodeRemediation", snrparams.SNRTestNodeName, nil, namespace.Name)
				createdTime := metav1.Now()
				Expect(APIClient.Create(ctx, foreignCR)).To(Succeed(),
					"Failed to create the foreign-namespace SelfNodeRemediation for node %q",
					snrparams.SNRTestNodeName)
				printSNRCRYaml(ctx, "Created foreign-namespace SelfNodeRemediation",
					snrparams.SNRTestNodeName, namespace.Name)

				// DeferCleanup runs LIFO, so these are registered in reverse
				// execution order: the log dump and the CR dump run before the
				// delete and capture the evidence -- how the controller reacted,
				// and the CR's final state. That is what distinguishes an ignored
				// CR (untouched, no gate log) from one a pre-fix controller
				// processed (finalizer, NodeNotFound conditions).
				DeferCleanup(func() {
					By("DeferCleanup: deleting the foreign-namespace SelfNodeRemediation")
					deleteForeignNamespaceSNRCR(ctx, foreignCR)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the live foreign-namespace SelfNodeRemediation")
					printSNRCRYaml(ctx, "Live foreign-namespace SelfNodeRemediation at teardown",
						snrparams.SNRTestNodeName, namespace.Name)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the SNR controller logs that mention the foreign CR")
					printSNRControllerLogs(ctx, &createdTime, snrparams.SNRTestNodeName)
				})
				DeferCleanup(func() {
					By("DeferCleanup: taking an snr-watch.sh cluster snapshot")
					printSNRWatchSnapshot(ctx)
				})

				By("Waiting for the controller to report that the foreign CR is ignored")

				Eventually(func() error {
					if err := verifyForeignSNRIsIgnored(
						ctx, snrparams.SNRTestNodeName, namespace.Name); err != nil {
						return err
					}

					events, listErr := helpers.ListEventsForObject(ctx, EventsClient,
						helpers.InvolvedObjectRef{
							Kind:      "SelfNodeRemediation",
							Name:      snrparams.SNRTestNodeName,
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
						snrparams.RemediationIgnoredWrongNamespaceReason,
						namespace.Name, snrparams.SNRTestNodeName)
				}, snrparams.NamespaceBoundaryEventTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
					"The SNR controller must positively acknowledge that it ignores a foreign-namespace CR")

				By("Verifying the foreign CR is never processed")

				Consistently(func() error {
					return verifyForeignSNRIsIgnored(
						ctx, snrparams.SNRTestNodeName, namespace.Name)
				}, snrparams.NamespaceBoundaryObservationWindow, snrparams.DefaultPollInterval).Should(Succeed(),
					"The SNR controller must never process a foreign-namespace SelfNodeRemediation")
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

// verifyForeignSNRIsIgnored checks every externally observable invariant that
// distinguishes an ignored foreign-namespace CR from one that reaches the real
// reconciler: an honored CR gains a finalizer and status conditions (a
// NodeNotFound error, since the CR targets a node that does not exist), while
// an ignored one is never touched.
func verifyForeignSNRIsIgnored(ctx context.Context, crName, namespace string) error {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(snrGVK)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		return fmt.Errorf("failed to get foreign SelfNodeRemediation %s/%s: %w",
			namespace, crName, err)
	}

	if finalizers := liveCR.GetFinalizers(); len(finalizers) > 0 {
		return fmt.Errorf("foreign SelfNodeRemediation %s/%s must not gain finalizers, got %v",
			namespace, crName, finalizers)
	}

	conditions, _, err := unstructured.NestedSlice(liveCR.Object, "status", "conditions")
	if err != nil {
		return fmt.Errorf("failed to read status conditions from SelfNodeRemediation %s/%s: %w",
			namespace, crName, err)
	}

	if len(conditions) > 0 {
		return fmt.Errorf("foreign SelfNodeRemediation %s/%s must not gain status conditions, got %d",
			namespace, crName, len(conditions))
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

// printSNRCRYaml dumps the live foreign-namespace CR as YAML through
// GinkgoWriter, so a failed run's output shows exactly what was created and
// what the controller did -- or did not do -- to it: a pre-fix build that
// processes the CR leaves a finalizer and NodeNotFound status conditions
// visible right in the failure log. GinkgoWriter emits on failure (or with
// -ginkgo.always-emit-ginkgo-writer), so a passing run stays quiet.
func printSNRCRYaml(ctx context.Context, message, crName, namespace string) {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(snrGVK)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		GinkgoWriter.Printf("%s: failed to get SelfNodeRemediation %s/%s: %v\n",
			message, namespace, crName, err)

		return
	}

	yamlBytes, err := yaml.Marshal(liveCR.Object)
	if err != nil {
		GinkgoWriter.Printf("%s: failed to marshal SelfNodeRemediation %s/%s: %v\n",
			message, namespace, crName, err)

		return
	}

	GinkgoWriter.Printf("%s:\n%s\n", message, string(yamlBytes))
}

// printSNRControllerLogs dumps the controller-manager pod-log lines that
// mention the foreign CR, fetched from every replica behind the deployment and
// bounded to the moment just before the CR was created. Only the leader
// replica reconciles, but leadership can move mid-spec, so every replica is
// checked and prefixed with its pod name. Like the CR YAML dump this goes to
// GinkgoWriter: emitted on failure (or with -ginkgo.always-emit-ginkgo-writer),
// quiet on pass. It is reporting evidence only -- the spec's assertions use
// the event and the CR invariants, never these logs.
func printSNRControllerLogs(ctx context.Context, createdTime *metav1.Time, crName string) {
	snrDeployment, err := deployment.Pull(
		APIClient, snrparams.OperatorDeploymentName, medik8sparams.OperatorNs)
	if err != nil {
		GinkgoWriter.Printf("controller logs: failed to pull the SNR deployment: %v\n", err)

		return
	}

	podList := &corev1.PodList{}
	if err := APIClient.List(ctx, podList,
		client.InNamespace(medik8sparams.OperatorNs),
		client.MatchingLabels(snrDeployment.Definition.Spec.Selector.MatchLabels),
	); err != nil {
		GinkgoWriter.Printf("controller logs: failed to list SNR controller pods: %v\n", err)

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

		GinkgoWriter.Printf("SNR controller-manager %s, lines mentioning %q:\n%s\n",
			pod.Name, crName, matching)
	}
}

// printSNRWatchSnapshot runs tools/watch/snr-watch.sh once and pipes its
// cluster snapshot -- nodes, remediation CRs, the live
// minPeersForRemediation and the agent pods -- into GinkgoWriter, so a failed
// run's log carries the cluster view alongside the controller logs and the CR
// YAML. The foreign-namespace CR is visible in the snapshot's remediation CRs
// block before cleanup deletes it. The script is read-only and this is
// reporting evidence only: the spec's assertions never read the snapshot.
func printSNRWatchSnapshot(ctx context.Context) {
	scriptPath := findSNRWatchScript()
	if scriptPath == "" {
		GinkgoWriter.Printf(
			"snr-watch: tools/watch/snr-watch.sh not found; skipping the cluster snapshot\n")

		return
	}

	watchCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	output, err := exec.CommandContext(watchCtx, scriptPath).CombinedOutput()
	if err != nil {
		GinkgoWriter.Printf("snr-watch: snapshot exited with %v; output follows:\n%s\n",
			err, string(output))

		return
	}

	GinkgoWriter.Printf("snr-watch.sh snapshot:\n%s\n", string(output))
}

// findSNRWatchScript locates tools/watch/snr-watch.sh relative to this source
// file's compile-time location, falling back to walking up from the working
// directory. Returns "" when the script is not present -- e.g. a compiled test
// binary run without the source tree -- which the caller reports and skips.
func findSNRWatchScript() string {
	_, filename, _, _ := runtime.Caller(0)
	sourceRelative := filepath.Join(
		filepath.Dir(filename), "..", "..", "..", "tools", "watch", "snr-watch.sh")
	if fileExists(sourceRelative) {
		return sourceRelative
	}

	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}

	for dir := cwd; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		candidate := filepath.Join(dir, "tools", "watch", "snr-watch.sh")
		if fileExists(candidate) {
			return candidate
		}
	}

	return ""
}

// fileExists reports whether the path names an existing file.
func fileExists(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}

// filterLinesMentioningCR keeps log lines that name the CR or reference
// untrusted-namespace handling, dropping the reconcile/operator noise around
// them. A pre-fix build logs NodeNotFound processing errors naming the CR; a
// fixed build's gate logs the ignore (or, if it only emits the event, the
// filter says so by matching nothing).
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
