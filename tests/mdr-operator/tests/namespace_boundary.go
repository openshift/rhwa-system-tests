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
	"github.com/medik8s/system-tests/tests/mdr-operator/internal/mdrparams"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// mdrBoundaryGVK is the GroupVersionKind of MachineDeletionRemediation CRs.
var mdrBoundaryGVK = schema.GroupVersionKind{
	Group:   mdrparams.CRDGroup,
	Version: mdrparams.CRDVersion,
	Kind:    "MachineDeletionRemediation",
}

// Both specs are nondestructive on a fixed build: the webhook denies the
// create synchronously, so no CR ever reaches etcd, and neither spec depends
// on cluster size, worker roles or storage - the admission path involves
// only the API server and the webhook endpoint, never the controller.
//
// The fake-node spec targets mdrparams.MDRBoundaryFakeNodeName, which the
// spec first verifies does not exist: even on a build without the webhook it
// is safe by construction, because the controller can only reach a
// NodeNotFound error - there is no node or machine by that name to remediate.
//
// The real-node spec targets a live cluster node - the shape MachineHealthCheck
// would actually create when it triggers MDR in a supported namespace.
// BeforeAll guarantees the webhook is registered, so the create can only be
// admitted when the boundary logic itself is broken - exactly the regression
// the spec detects - and the DeferCleanup namespace deletion removes any
// persisted CR immediately after.
var _ = Describe("MDR Security - Namespace Boundary",
	Serial,
	Ordered,
	Label(labels.OperatorMDR, mdrparams.Label),
	func() {
		ctx := context.Background()

		BeforeAll(func() {
			By("Verifying the MDR controller-manager deployment is ready")

			mdrDeployment, err := deployment.Pull(
				APIClient, mdrparams.OperatorDeploymentName, medik8sparams.OperatorNs)
			Expect(err).ToNot(HaveOccurred(), "Failed to get MDR deployment")
			Expect(mdrDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
				"MDR deployment is not Ready")

			By("Verifying the deployed MDR build enforces the trusted-namespace boundary")

			verifyMDRBoundaryBuild(ctx, mdrDeployment)

			By("Sweeping leaked namespace-boundary namespaces from previous runs")

			sweepMDRBoundaryNamespaces(ctx)
		})

		It("Verify the MDR webhook rejects a MachineDeletionRemediation outside the operator namespace",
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
				nodeErr := APIClient.Get(ctx, client.ObjectKey{Name: mdrparams.MDRBoundaryFakeNodeName}, node)
				Expect(k8serrors.IsNotFound(nodeErr)).To(BeTrue(),
					"Node %q must not exist in the cluster; otherwise the admission test could remediate it",
					mdrparams.MDRBoundaryFakeNodeName)

				By("Creating a foreign namespace for the admission test")

				namespace := createMDRBoundaryNamespace(ctx)
				DeferCleanup(func() {
					Expect(deleteMDRBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Attempting to create a MachineDeletionRemediation in the foreign namespace")

				expectForeignRemediationCreateRejected(ctx,
					mdrparams.MDRBoundaryFakeNodeName, namespace.Name)
			})

		It("Verify the MDR webhook rejects a MachineDeletionRemediation for a real node outside the operator namespace",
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

				nodeName := pickMDRBoundaryRealNodeName(ctx)

				By("Creating a foreign namespace for the admission test")

				namespace := createMDRBoundaryNamespace(ctx)
				DeferCleanup(func() {
					Expect(deleteMDRBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Attempting to create a MachineDeletionRemediation for the real node in the foreign namespace")

				expectForeignRemediationCreateRejected(ctx, nodeName, namespace.Name)
			})
	})

// sweepMDRBoundaryNamespaces deletes namespaces leaked by a previous run that
// was hard-killed before its DeferCleanup could run.
func sweepMDRBoundaryNamespaces(ctx context.Context) {
	// Only namespaces this suite created are swept: the generated names
	// carry a suite label, so an unrelated namespace that happens to share
	// the prefix - created by an operator or a human - is never deleted.
	nsList := &corev1.NamespaceList{}
	err := APIClient.List(ctx, nsList,
		client.MatchingLabels{mdrBoundaryNamespaceLabel: mdrBoundaryNamespaceLabelValue})
	Expect(err).ToNot(HaveOccurred(), "Failed to list namespaces for the boundary sweep")

	for nsIdx := range nsList.Items {
		leakedNamespace := &nsList.Items[nsIdx]
		if leakedNamespace.DeletionTimestamp != nil {
			continue
		}

		GinkgoWriter.Printf("Sweeping leaked namespace %s from a previous run\n", leakedNamespace.Name)
		Expect(deleteMDRBoundaryNamespace(ctx, leakedNamespace)).To(Succeed(),
			"failed to sweep leaked namespace %q", leakedNamespace.Name)
	}
}

// buildMDRBoundaryCR builds an unstructured MachineDeletionRemediation named
// after the target node in the given namespace. The MDR operator identifies
// the target node by metadata.name; spec is intentionally empty, matching
// buildMDR and the operator's own boundary e2e.
func buildMDRBoundaryCR(nodeName, namespace string) *unstructured.Unstructured {
	remediation := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": mdrparams.CRDGroup + "/" + mdrparams.CRDVersion,
			"kind":       "MachineDeletionRemediation",
			"metadata": map[string]interface{}{
				"name":      nodeName,
				"namespace": namespace,
			},
			"spec": map[string]interface{}{},
		},
	}
	remediation.SetGroupVersionKind(mdrBoundaryGVK)

	return remediation
}

// expectForeignRemediationCreateRejected attempts to create a
// MachineDeletionRemediation named after the given node in the foreign
// namespace and asserts the admission denial end to end: the create must be
// rejected by the MDR remediation webhook with the trusted-namespace
// boundary message naming both a trusted namespace and the rejected
// namespace, and the CR must never be persisted.
func expectForeignRemediationCreateRejected(ctx context.Context, nodeName, namespaceName string) {
	foreignCR := buildMDRBoundaryCR(nodeName, namespaceName)

	By("Dumping the MachineDeletionRemediation CR before the admission attempt")
	printBoundaryCRYaml(
		fmt.Sprintf("MachineDeletionRemediation %s/%s submitted for admission", namespaceName, nodeName),
		foreignCR)
	createdTime := metav1.Now()
	createErr := APIClient.Create(ctx, foreignCR)
	GinkgoWriter.Printf("admission result for MachineDeletionRemediation %s/%s: %v\n",
		namespaceName, nodeName, createErr)
	Expect(createErr).To(HaveOccurred(),
		"Creating a MachineDeletionRemediation outside %q must be rejected",
		medik8sparams.OperatorNs)
	// The assertions below pin the stable parts of the denial only:
	// PR #234 renders the trusted set (the operator's own deployment
	// namespace, the openshift-machine-api namespace, and the
	// openshift-workload-availability prefix) in api/v1alpha1/boundary_webhook.go,
	// and that rendering may still change over the PR's review lifetime.
	// The webhook that denied, the boundary message, the trusted
	// prefix being named at all and the rejected namespace are
	// rendering-independent.
	Expect(createErr.Error()).To(ContainSubstring(
		fmt.Sprintf("admission webhook %q denied the request", mdrparams.ValidatingWebhookName)),
		"The denial must come from the MDR remediation webhook")
	Expect(createErr.Error()).To(ContainSubstring(mdrparams.MDRForeignNamespaceErrMsgCore),
		"The admission error must name the trusted-namespace boundary")
	Expect(createErr.Error()).To(ContainSubstring(medik8sparams.OperatorNs),
		"The admission error must name a trusted namespace")
	Expect(createErr.Error()).To(ContainSubstring(
		fmt.Sprintf(mdrparams.MDRForeignNamespaceErrMsgRejectedFormat, namespaceName)),
		"The admission error must name the rejected namespace")

	By("Dumping the controller-manager webhook log lines for the denied create")
	printMDRWebhookDenialLogs(ctx, &createdTime, nodeName, namespaceName)

	By("Verifying the rejected MachineDeletionRemediation was not persisted")

	// A webhook denial is synchronous: the CR never reaches etcd.
	// The window only needs to outlast a delayed cache update, not
	// a whole remediation cycle.
	Consistently(func() bool {
		liveCR := &unstructured.Unstructured{}
		liveCR.SetGroupVersionKind(mdrBoundaryGVK)

		return k8serrors.IsNotFound(APIClient.Get(ctx, client.ObjectKey{
			Name:      nodeName,
			Namespace: namespaceName,
		}, liveCR))
	}, mdrparams.NamespaceBoundaryRejectionCheckWindow, mdrparams.DefaultPollInterval).Should(BeTrue(),
		"A rejected MachineDeletionRemediation must never be persisted")
}

// pickMDRBoundaryRealNodeName returns the name of a real, Ready cluster node
// to target in the real-node admission spec - the shape MachineHealthCheck
// would actually create when it triggers MDR. Worker nodes are preferred:
// if the webhook ever fails open, the persisted CR could be picked up by the
// MDR controller, and a worker deletion is the least damaging observable
// failure. Clusters without a Ready worker (e.g. SNO) fall back to any Ready
// node. The names are sorted so the pick is deterministic between runs.
func pickMDRBoundaryRealNodeName(ctx context.Context) string {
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
		client.MatchingLabels{mdrparams.WorkerRoleLabel: ""})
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

// mdrBoundaryNamespaceLabel marks the namespaces this suite creates, so the
// startup sweep can delete leaked ones without ever touching an unrelated
// namespace that happens to share a name prefix.
const (
	mdrBoundaryNamespaceLabel      = "test.medik8s.io/mdr-namespace-boundary"
	mdrBoundaryNamespaceLabelValue = "true"
)

// createMDRBoundaryNamespace creates a generated namespace for the
// namespace-boundary spec.
func createMDRBoundaryNamespace(ctx context.Context) *corev1.Namespace {
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "mdr-namespace-boundary-",
			Labels: map[string]string{
				mdrBoundaryNamespaceLabel: mdrBoundaryNamespaceLabelValue,
			},
		},
	}
	Expect(APIClient.Create(ctx, namespace)).To(Succeed(),
		"Failed to create the namespace-boundary test namespace")
	GinkgoWriter.Printf("Namespace boundary test namespace: %s\n", namespace.Name)

	return namespace
}

// deleteMDRBoundaryNamespace deletes the generated namespace and waits until
// it is gone. A missing namespace is already clean.
func deleteMDRBoundaryNamespace(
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
	}, medik8sparams.DefaultTimeout, mdrparams.DefaultPollInterval).Should(BeTrue(),
		"Namespace %q must be deleted during cleanup", namespace.Name)

	return nil
}

// verifyMDRBoundaryBuild fails fast when the cluster runs an MDR build or
// deployment mode that predates - or disables - the trusted-namespace
// admission boundary (medik8s/machine-deletion-remediation#234, the
// webhook-only CVE-2026-133354 fix). A deployment without the boundary passes
// the Ready check in BeforeAll and then fails the spec with a confusing
// timeout: it has no admission webhook to deny foreign CRs. Two
// deployment-level markers separate the deployments cheaply, without
// depending on image tags or log access: only boundary builds give the
// controller-manager the DEPLOYMENT_NAMESPACE env (the webhook resolves it as
// its only trust source and fails closed without it), and only a deployment
// that serves the validating webhook rejects foreign CRs - a bundle that
// ships the boundary image without the webhook (an OLM CSV without
// webhookdefinitions, or a manager started with webhooks disabled) carries
// the fix inert.
func verifyMDRBoundaryBuild(ctx context.Context, mdrDeployment *deployment.Builder) {
	Expect(mdrDeployment.Definition.Spec.Template.Spec.Containers).ToNot(BeEmpty(),
		"MDR deployment has no containers")
	envFound := false

	for _, envVar := range mdrDeployment.Definition.Spec.Template.Spec.Containers[0].Env {
		if envVar.Name == mdrparams.DeploymentNamespaceEnvVar {
			envFound = true

			break
		}
	}

	Expect(envFound).To(BeTrue(),
		"the deployed MDR build predates the trusted-namespace boundary: the controller-manager "+
			"has no %s env. Deploy medik8s/machine-deletion-remediation#234 (webhook-only CVE fix), "+
			"not an upstream main snapshot",
		mdrparams.DeploymentNamespaceEnvVar)

	// The remediation admission webhook must be present: it is the
	// enforcement of record in the webhook-only fix, so a deployment without
	// it does not enforce the boundary at all.
	_, _, err := findMDRWebhookEntry(ctx, mdrparams.ValidatingWebhookName)
	switch {
	case err == nil:
	case errors.Is(err, errMDRWebhookNotFound):
		Expect(err).ToNot(HaveOccurred(),
			"the deployed MDR bundle predates or disables the trusted-namespace boundary: %v. "+
				"Deploy medik8s/machine-deletion-remediation#234 with the admission webhook served",
			err)
	default:
		// A transient lookup failure is not a bundle verdict.
		Expect(err).ToNot(HaveOccurred(), "failed to look up the MDR remediation admission webhook")
	}
}

// errMDRWebhookNotFound is the sentinel for "the named webhook entry is
// absent from every ValidatingWebhookConfiguration". Callers distinguish it
// from lookup failures with errors.Is: a transient API failure must never be
// mistaken for a deployment mode (a missing remediation webhook means the
// deployed bundle predates or disables the boundary).
var errMDRWebhookNotFound = errors.New("MDR admission webhook not found")

// findMDRWebhookEntry locates the named MDR admission webhook entry
// dynamically rather than assuming the enclosing ValidatingWebhookConfiguration
// name: on OLM installs OLM derives the configuration from the CSV webhook
// definition. Absence is reported through errMDRWebhookNotFound so callers
// can tell it apart from a failed lookup.
func findMDRWebhookEntry(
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
		errMDRWebhookNotFound, webhookName)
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

// printMDRWebhookDenialLogs dumps the controller-manager pod-log lines that
// show the admission webhook handling the denied create: the validator
// invocation line (machinedeletionremediation-webhook validate create {...})
// and the denial itself (machinedeletionremediation-webhook Admission denied
// {... "reason": ...}), which the MDR validator logs in addition to the
// invocation. The webhook call is synchronous, so the lines exist once the
// create has returned; the fetch is retried briefly in case the pod-log API
// lags. Reporting evidence only - a build that predates the validator
// logging, or a denied pod-log request, never fails the spec; the denial
// itself is asserted from the create error.
func printMDRWebhookDenialLogs(ctx context.Context, sinceTime *metav1.Time, nodeName, namespaceName string) {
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
			"(the deployed build may predate the machinedeletionremediation-webhook logging, "+
			"or the pod-log API is unavailable)\n", logWait)
}

// collectWebhookLogLines fetches the controller-manager pod logs bounded to
// the moment just before the denied create was submitted and returns the
// lines that reflect the webhook handling it. MDR controller pods only carry
// the ambiguous control-plane=controller-manager label, which every medik8s
// operator shares in openshift-workload-availability, so the pods are
// selected by their deployment-name prefix instead.
func collectWebhookLogLines(ctx context.Context, sinceTime *metav1.Time, nodeName, namespaceName string) string {
	podList := &corev1.PodList{}
	if err := APIClient.List(ctx, podList,
		client.InNamespace(medik8sparams.OperatorNs)); err != nil {
		return ""
	}

	var output []string

	podPrefix := mdrparams.OperatorDeploymentName + "-"
	for podIdx := range podList.Items {
		pod := &podList.Items[podIdx]
		if !strings.HasPrefix(pod.Name, podPrefix) {
			continue
		}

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
// handling the denied create: the validator invocation and denial lines, plus
// any line mentioning the CR by both name and namespace.
func filterWebhookLogLines(logs, nodeName, namespaceName string) string {
	var matching []string

	for line := range strings.SplitSeq(logs, "\n") {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "validate create") ||
			strings.Contains(lower, "validate update") ||
			strings.Contains(lower, "admission denied") ||
			(strings.Contains(line, nodeName) && strings.Contains(line, namespaceName)) {
			matching = append(matching, line)
		}
	}

	return strings.Join(matching, "\n")
}
