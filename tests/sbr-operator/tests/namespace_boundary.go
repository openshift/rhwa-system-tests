package tests

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"
	"sigs.k8s.io/yaml"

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
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// sbrBoundaryGVK is the GroupVersionKind of StorageBasedRemediation CRs.
var sbrBoundaryGVK = schema.GroupVersionKind{
	Group:   sbrparams.CRDGroup,
	Version: sbrparams.CRDVersion,
	Kind:    "StorageBasedRemediation",
}

// Both specs are nondestructive on a fixed build: the webhook denies the
// create synchronously, so no CR ever reaches etcd, and neither spec depends
// on cluster size, worker roles or storage - the admission path involves
// only the API server and the webhook endpoint, never the sbr-agent.
//
// The fake-node spec targets sbrparams.SBRBoundaryFakeNodeName, which the
// spec first verifies does not exist: even on a build without the webhook it
// is safe by construction, because the controller can only reach a
// NodeNotFound error - there is no node or agent by that name to remediate.
//
// The real-node spec targets a live cluster node - the shape an attacker
// would actually create. BeforeAll guarantees the webhook is registered, so
// the create can only be admitted when the boundary logic itself is broken -
// exactly the regression the spec detects - and the DeferCleanup namespace
// deletion removes any persisted CR immediately after.
var _ = Describe("SBR Security - Namespace Boundary",
	Serial,
	Ordered,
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

				expectForeignRemediationCreateRejected(ctx,
					sbrparams.SBRBoundaryFakeNodeName, namespace.Name)
			})

		It("Verify the SBR webhook rejects a StorageBasedRemediation for a real cluster node outside the operator namespace",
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
				By("Selecting a real cluster node as the remediation target")

				nodeName := pickSBRBoundaryRealNodeName(ctx)

				By("Creating a foreign namespace for the admission test")

				namespace := createSBRBoundaryNamespace(ctx)
				DeferCleanup(func() {
					Expect(deleteSBRBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Attempting to create a StorageBasedRemediation for the real node in the foreign namespace")

				expectForeignRemediationCreateRejected(ctx, nodeName, namespace.Name)
			})
	})

// sweepSBRBoundaryNamespaces deletes namespaces leaked by a previous run that
// was hard-killed before its DeferCleanup could run.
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

// expectForeignRemediationCreateRejected attempts to create a
// StorageBasedRemediation named after the given node in the foreign
// namespace and asserts the admission denial end to end: the create must be
// rejected by the SBR remediation webhook with the trusted-namespace
// boundary message naming both a trusted namespace and the rejected
// namespace, and the CR must never be persisted.
func expectForeignRemediationCreateRejected(ctx context.Context, nodeName, namespaceName string) {
	foreignCR := buildSBRBoundaryCR(nodeName, namespaceName)

	By("Dumping the StorageBasedRemediation CR before the admission attempt")
	printBoundaryCRYaml(
		fmt.Sprintf("StorageBasedRemediation %s/%s submitted for admission", namespaceName, nodeName),
		foreignCR)
	createdTime := metav1.Now()
	createErr := APIClient.Create(ctx, foreignCR)
	GinkgoWriter.Printf("admission result for StorageBasedRemediation %s/%s: %v\n",
		namespaceName, nodeName, createErr)
	Expect(createErr).To(HaveOccurred(),
		"Creating a StorageBasedRemediation outside %q must be rejected",
		medik8sparams.OperatorNs)
	// The assertions below pin the stable parts of the denial only:
	// PR #240 renders the trusted set (the operator's own
	// deployment namespace plus the openshift-workload-availability
	// prefix) in api/v1alpha1/boundary_webhook.go, and that
	// rendering may still change over the PR's review lifetime.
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
		fmt.Sprintf(sbrparams.SBRForeignNamespaceErrMsgRejectedFormat, namespaceName)),
		"The admission error must name the rejected namespace")

	By("Dumping the controller-manager webhook log lines for the denied create")
	printSBRWebhookDenialLogs(ctx, &createdTime, nodeName, namespaceName)

	By("Verifying the rejected StorageBasedRemediation was not persisted")

	// A webhook denial is synchronous: the CR never reaches etcd.
	// The window only needs to outlast a delayed cache update, not
	// a whole remediation cycle.
	Consistently(func() bool {
		liveCR := &unstructured.Unstructured{}
		liveCR.SetGroupVersionKind(sbrBoundaryGVK)

		return k8serrors.IsNotFound(APIClient.Get(ctx, client.ObjectKey{
			Name:      nodeName,
			Namespace: namespaceName,
		}, liveCR))
	}, sbrparams.NamespaceBoundaryRejectionCheckWindow, sbrparams.DefaultPollInterval).Should(BeTrue(),
		"A rejected StorageBasedRemediation must never be persisted")
}

// printBoundaryCRYaml dumps the CR exactly as it will be submitted to the
// API server, so the test log shows what the webhook is asked to admit
// before the admission attempt happens. GinkgoWriter output appears with
// --always-emit-ginkgo-writer (or on any spec failure).
func printBoundaryCRYaml(message string, cr *unstructured.Unstructured) {
	yamlBytes, err := yaml.Marshal(cr.Object)
	if err != nil {
		GinkgoWriter.Printf("%s: failed to marshal the CR: %v\n", message, err)

		return
	}

	GinkgoWriter.Printf("%s:\n%s\n", message, string(yamlBytes))
}

// printSBRWebhookDenialLogs dumps the controller-manager pod-log lines that
// show the admission webhook handling the denied create: the validator
// invocation line (storagebasedremediation-resource validate create {...})
// and anything else mentioning the CR. The webhook call is synchronous, so
// the lines exist once the create has returned; the fetch is retried
// briefly in case the pod-log API lags. Reporting evidence only - a build
// that predates the validator logging, or a denied pod-log request, never
// fails the spec; the denial itself is asserted from the create error.
func printSBRWebhookDenialLogs(ctx context.Context, sinceTime *metav1.Time, nodeName, namespaceName string) {
	const logWait = 15 * time.Second

	deadline := time.Now().Add(logWait)
	var output string

	for {
		output = collectWebhookLogLines(ctx, sinceTime, nodeName, namespaceName)
		if output != "" {
			GinkgoWriter.Printf("controller-manager webhook log lines for the denied create:\n%s\n", output)

			return
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(2 * time.Second)
	}

	GinkgoWriter.Printf(
		"controller-manager webhook log lines for the denied create: none found within %s "+
			"(the deployed build may predate the storagebasedremediation-resource logging, "+
			"or the pod-log API is unavailable)\n", logWait)
}

// collectWebhookLogLines fetches the controller-manager pod logs bounded to
// the moment just before the denied create was submitted and returns the
// lines that reflect the webhook handling it. Both replicas are checked: the
// webhook server runs in every controller pod, so any of them may have
// served the request.
func collectWebhookLogLines(ctx context.Context, sinceTime *metav1.Time, nodeName, namespaceName string) string {
	podList := &corev1.PodList{}
	if err := APIClient.List(ctx, podList,
		client.InNamespace(medik8sparams.OperatorNs),
		client.MatchingLabels{
			"app.kubernetes.io/name": sbrparams.OperatorControllerPodLabel,
			"control-plane":          "controller-manager",
		}); err != nil {
		return ""
	}

	var output []string

	for podIdx := range podList.Items {
		pod := &podList.Items[podIdx]
		logs, logErr := APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).GetLogs(
			pod.Name, &corev1.PodLogOptions{SinceTime: sinceTime}).DoRaw(ctx)
		if logErr != nil {
			continue
		}
		if matching := filterWebhookLogLines(string(logs), nodeName, namespaceName); matching != "" {
			output = append(output, fmt.Sprintf("pod %s:\n%s", pod.Name, matching))
		}
	}

	return strings.Join(output, "\n")
}

// filterWebhookLogLines keeps pod-log lines that reflect the webhook
// handling the denied create: the validator invocation lines, plus any line
// mentioning the CR by both name and namespace.
func filterWebhookLogLines(logs, nodeName, namespaceName string) string {
	var matching []string

	for line := range strings.SplitSeq(logs, "\n") {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "validate create") ||
			strings.Contains(lower, "validate update") ||
			(strings.Contains(line, nodeName) && strings.Contains(line, namespaceName)) {
			matching = append(matching, line)
		}
	}

	return strings.Join(matching, "\n")
}

// pickSBRBoundaryRealNodeName returns the name of a real, Ready cluster node
// to target in the real-node admission spec - the shape an attacker would
// actually create. Worker nodes are preferred: if the webhook ever fails
// open, the persisted CR could be picked up by a running sbr-agent, and a
// worker fence is the least damaging observable failure. Clusters without a
// Ready worker (e.g. SNO) fall back to any Ready node. The names are sorted
// so the pick is deterministic between runs.
func pickSBRBoundaryRealNodeName(ctx context.Context) string {
	readyNames := func(nodeList *corev1.NodeList) []string {
		var names []string

		for nodeIdx := range nodeList.Items {
			node := &nodeList.Items[nodeIdx]
			for condIdx := range node.Status.Conditions {
				condition := &node.Status.Conditions[condIdx]
				if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
					names = append(names, node.Name)

					break
				}
			}
		}
		sort.Strings(names)

		return names
	}

	workerList := &corev1.NodeList{}
	err := APIClient.List(ctx, workerList,
		client.MatchingLabels{sbrparams.WorkerNodeRoleLabel: ""})
	Expect(err).ToNot(HaveOccurred(), "Failed to list worker nodes for the boundary target")
	if workers := readyNames(workerList); len(workers) > 0 {
		GinkgoWriter.Printf("Real-node boundary target (worker): %s\n", workers[0])

		return workers[0]
	}

	allList := &corev1.NodeList{}
	err = APIClient.List(ctx, allList)
	Expect(err).ToNot(HaveOccurred(), "Failed to list nodes for the boundary target")
	ready := readyNames(allList)
	Expect(ready).ToNot(BeEmpty(),
		"no Ready cluster node found to target in the real-node boundary spec")
	GinkgoWriter.Printf("Real-node boundary target (any Ready node): %s\n", ready[0])

	return ready[0]
}

// sbrBoundaryNamespaceLabel marks the namespaces this suite creates, so the
// startup sweep can delete leaked ones without ever touching an unrelated
// namespace that happens to share a name prefix.
const (
	sbrBoundaryNamespaceLabel      = "test.medik8s.io/sbr-namespace-boundary"
	sbrBoundaryNamespaceLabelValue = "true"
)

// createSBRBoundaryNamespace creates a generated namespace for the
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

// verifySBRBoundaryBuild fails fast when the cluster runs an SBR build or
// deployment mode that predates - or disables - the trusted-namespace
// admission boundary (medik8s/storage-based-remediation#240, the webhook-only
// CVE-2026-133354 fix). A deployment without the boundary passes the Ready
// check in BeforeAll and then fails the spec with a confusing timeout: it has
// no admission webhook to deny foreign CRs. Two deployment-level markers
// separate the deployments cheaply, without depending on image tags or log
// access: only boundary builds give the controller-manager the
// DEPLOYMENT_NAMESPACE env (the webhook resolves it as its only trust source
// and fails closed without it), and only a deployment that serves the
// validating webhook rejects foreign CRs - a bundle that ships the boundary
// image without the webhook (an OLM CSV without webhookdefinitions, or a
// manager started with --enable-webhooks=false) carries the fix inert.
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
			"has no %s env. Deploy medik8s/storage-based-remediation#240 (webhook-only CVE fix), "+
			"not an upstream main snapshot",
		sbrparams.DeploymentNamespaceEnvVar)

	// The remediation admission webhook must be present: it is the
	// enforcement of record in the webhook-only fix, so a deployment without
	// it does not enforce the boundary at all.
	_, _, err := findSBRWebhookEntry(ctx, sbrparams.ValidatingWebhookName)
	switch {
	case err == nil:
	case errors.Is(err, errSBRWebhookNotFound):
		Expect(err).ToNot(HaveOccurred(),
			"the deployed SBR bundle predates or disables the trusted-namespace boundary: %v. "+
				"Deploy medik8s/storage-based-remediation#240 with the admission webhook served",
			err)
	default:
		// A transient lookup failure is not a bundle verdict.
		Expect(err).ToNot(HaveOccurred(), "failed to look up the SBR remediation admission webhook")
	}
}

// errSBRWebhookNotFound is the sentinel for "the named webhook entry is
// absent from every ValidatingWebhookConfiguration". Callers distinguish it
// from lookup failures with errors.Is: a transient API failure must never be
// mistaken for a deployment mode (a missing remediation webhook means the
// deployed bundle predates or disables the boundary).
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
