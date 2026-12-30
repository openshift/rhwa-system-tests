package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/nhc-operator/internal/nhcparams"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	nodeUIDAnnotation             = "remediation.medik8s.io/node-uid"
	currentMachineConfigKey       = "machineconfiguration.openshift.io/currentConfig"
	nodeRolePrefix                = "node-role.kubernetes.io/"
	interruptibleInstanceLabel    = "machine.openshift.io/interruptible-instance"
	replacedNodeTestConditionType = "NHCReplacedNodeTest"
)

var _ = Describe("NHC replaced Node", Ordered, Serial, func() {
	var (
		ctx     = context.Background()
		oldNode *corev1.Node
	)

	BeforeAll(func() {
		if os.Getenv(nhcparams.ReplacedNodeEnvVar) != "true" {
			Skip(fmt.Sprintf("NHC reuses the remediation CR of a replaced Node "+
				"(medik8s/node-healthcheck-operator#501): set %s=true to run this spec on a build with the fix",
				nhcparams.ReplacedNodeEnvVar))
		}

		By("Verifying NHC is Ready")
		verifyNHCDeploymentReady()

		// Not in AfterAll: Ginkgo before v2.38.0 runs it before the DeferCleanup of the It, and
		// an NHC whose template is gone never finishes the remediation, so it cannot be deleted.
		DeferCleanup(func() { cleanupTestRemediationResources(ctx) })
		setupTestRemediationResources(ctx)

		By("Removing leftovers of earlier runs")
		Eventually(func() error { return releaseReplacedNodeTestState(ctx) },
			nhcparams.StaleNHCListTimeout, nhcparams.DefaultPollInterval).Should(Succeed(),
			"Leftover pause request and Node condition must be removed")
		sweepStaleTestNHCs(ctx, "A leftover test NHC would remediate the Node under test")

		By("Selecting a worker that can be rebooted and re-registered")
		oldNode = selectReplaceableWorker(ctx)
		competing, err := listNHCsSelectingNode(ctx, oldNode.Labels)
		Expect(err).ToNot(HaveOccurred(), "Existing NHC CRs must be readable")
		if len(competing) != 0 {
			Skip(fmt.Sprintf("Remove NHC CRs %v first: they select Node %s", competing, oldNode.Name))
		}

		cleanupTestRemediationCR(ctx, oldNode.Name)
	})

	It("creates a new remediation CR for a Node that was replaced under the same name",
		reportxml.ID("2488"),
		Label(
			labels.OperatorNHC,
			labels.TierAcceptance,
			labels.ComponentRemediation,
			labels.DisruptionDestructive,
			labels.PlatformAny,
			labels.FrequencyWeekly,
			labels.StabilityCandidate,
		), func() {
			DeferCleanup(func() {
				By("Removing the test condition and the test NHC")
				Eventually(func() error { return releaseReplacedNodeTestState(ctx) },
					nhcparams.StaleNHCListTimeout, nhcparams.DefaultPollInterval).Should(Succeed(),
					"Pause request and Node condition must be removed")
				Expect(cleanupNHCCR(ctx, nhcparams.NHCReplacedNodeTestName)).To(BeTrue(),
					"NHC %s must be deleted", nhcparams.NHCReplacedNodeTestName)
			})

			By("Creating an NHC for one worker with a harmless remediator")
			Expect(APIClient.Create(ctx, buildReplacedNodeNHC(oldNode))).To(Succeed(),
				"NHC %s must be created", nhcparams.NHCReplacedNodeTestName)
			Expect(waitForNHCPhase(ctx, nhcparams.NHCReplacedNodeTestName, nhcparams.NHCPhaseEnabled,
				nhcparams.NodeNotReadyTimeout)).To(Succeed(), "NHC must be Enabled before the Node gets unhealthy")

			By("Triggering remediation of the original Node with a test-only condition")
			Expect(patchReplacedNodeTestCondition(ctx, oldNode, corev1.ConditionTrue)).To(Succeed(),
				"Test condition must be set on Node %s", oldNode.Name)
			var oldCR *unstructured.Unstructured
			Eventually(func() error {
				var err error
				oldCR, err = remediationForNode(ctx, oldNode)

				return err
			}, nhcparams.NodeNotReadyTimeout, nhcparams.DefaultPollInterval).Should(Succeed(),
				"NHC must create a remediation CR for the original Node %s", oldNode.Name)

			By("Pausing the NHC so that the remediation CR outlives the original Node")
			Expect(patchReplacedNodeNHCPause(ctx, []string{"RHWA-2488 replaces the Node"})).To(Succeed(),
				"Pause request must be accepted during remediation")
			Expect(waitForNHCPhase(ctx, nhcparams.NHCReplacedNodeTestName, nhcparams.NHCPhasePaused,
				nhcparams.NodeNotReadyTimeout)).To(Succeed(), "NHC must be Paused before the Node is deleted")

			By("Scheduling a reboot of the worker and deleting its Node object")
			// The delay lets oc debug finish and the Node object disappear while kubelet still runs:
			// kubelet registers a Node only when it starts.
			// Registered on its own, so that a worker which does not come back cannot leave a paused
			// NHC behind, and before oc debug, because a failed oc debug may have scheduled the reboot.
			DeferCleanup(func() {
				By("Restoring the worker")
				Eventually(func() error {
					if _, err := rebootedNode(ctx, oldNode); err != nil {
						return err
					}

					return restoreNodeLabels(ctx, oldNode)
				}, nhcparams.NodeReadyTimeout, nhcparams.DestructivePollInterval).Should(Succeed(),
					"Node %s must be Ready with its original labels after the reboot", oldNode.Name)
			})
			_, err := helpers.RunOnNode(ctx, oldNode.Name, nhcparams.OCDebugRebootTimeout,
				"systemd-run", "--on-active="+nhcparams.ReplacedNodeRebootDelay, "systemctl", "reboot")
			Expect(err).ToNot(HaveOccurred(), "Reboot of Node %s must be scheduled", oldNode.Name)
			bootID, err := helpers.GetNodeBootIDFromAPI(ctx, APIClient, oldNode.Name)
			Expect(err).ToNot(HaveOccurred(), "Boot ID of Node %s must be readable", oldNode.Name)
			Expect(bootID).To(Equal(oldNode.Status.NodeInfo.BootID),
				"Node %s must not be deleted after the reboot, kubelet would not register it again", oldNode.Name)
			Expect(APIClient.Delete(ctx, oldNode.DeepCopy(), client.Preconditions{UID: &oldNode.UID})).To(Succeed(),
				"Node object %s must be deleted", oldNode.Name)

			By("Waiting for the worker to register a new Node under the same name")
			var newNode *corev1.Node
			Eventually(func() error {
				var err error
				newNode, err = rebootedNode(ctx, oldNode)

				return err
			}, nhcparams.NodeReadyTimeout, nhcparams.DestructivePollInterval).Should(Succeed(),
				"Node %s must be registered and Ready after the reboot", oldNode.Name)
			Expect(newNode.UID).ToNot(Equal(oldNode.UID), "Node %s must have a new UID", oldNode.Name)

			By("Verifying the remediation CR of the original Node still exists")
			leftover, err := getTestRemediation(ctx, oldNode.Name)
			Expect(err).ToNot(HaveOccurred(), "Remediation CR %s must outlive the original Node", oldNode.Name)
			Expect(leftover.GetUID()).To(Equal(oldCR.GetUID()), "Paused NHC must not replace remediation CR %s", oldNode.Name)

			By("Making the new Node unhealthy and resuming the NHC")
			Expect(patchReplacedNodeTestCondition(ctx, newNode, corev1.ConditionTrue)).To(Succeed(),
				"Test condition must be set on the new Node %s", newNode.Name)
			// NHC removes the CR of a healthy Node, so a resume that it sees before the condition
			// would replace the stale CR on builds without the fix as well.
			Eventually(func() error { return testConditionExpired(ctx, newNode) },
				nhcparams.NodeNotReadyTimeout, nhcparams.DefaultPollInterval).Should(Succeed(),
				"Test condition must outlast the unhealthy duration on Node %s", newNode.Name)
			Expect(patchReplacedNodeNHCPause(ctx, nil)).To(Succeed(), "Pause request must be removed")

			By("Verifying the new Node gets its own remediation CR")
			var newCR *unstructured.Unstructured
			Eventually(func() error {
				var err error
				newCR, err = remediationForNode(ctx, newNode)

				return err
			}, nhcparams.RemediationCRDeletionTimeout, nhcparams.DefaultPollInterval).Should(Succeed(),
				"NHC must replace the stale remediation CR with one for the new Node %s", newNode.Name)
			Expect(newCR.GetUID()).ToNot(Equal(oldCR.GetUID()), "The stale remediation CR must not be reused")

			By("Verifying the NHC tracks the new remediation CR and keeps it")
			Eventually(func() error {
				return nhcTracksRemediation(ctx, newNode.Name, newCR.GetUID())
			}, nhcparams.NodeNotReadyTimeout, nhcparams.DefaultPollInterval).Should(Succeed(),
				"NHC status must reference only the new remediation CR")
			Consistently(func() error {
				current, err := remediationForNode(ctx, newNode)
				if err != nil {
					return err
				}
				if current.GetUID() != newCR.GetUID() {
					return fmt.Errorf("remediation CR %s was recreated", current.GetName())
				}

				return nhcTracksRemediation(ctx, newNode.Name, newCR.GetUID())
			}, nhcparams.NegativeAssertionHoldDuration, nhcparams.DefaultPollInterval).Should(Succeed(),
				"The new remediation CR must stay while Node %s is unhealthy", newNode.Name)

			AddReportEntry("Replaced Node", fmt.Sprintf("node=%s oldUID=%s newUID=%s oldCR=%s newCR=%s",
				newNode.Name, oldNode.UID, newNode.UID, oldCR.GetUID(), newCR.GetUID()))
		})
})

// selectReplaceableWorker returns a worker whose Node object can be recreated by kubelet alone.
// Kubelet does not restore taints or additional roles, and the reboot must not hit the
// active NHC controller or the SSH bastion.
func selectReplaceableWorker(ctx context.Context) *corev1.Node {
	GinkgoHelper()
	workers, err := helpers.ListSchedulableWorkerNodes(ctx, APIClient)
	Expect(err).ToNot(HaveOccurred(), "Ready workers must be readable")
	if len(workers) < nhcparams.MinWorkersForReplacedNode {
		Skip(fmt.Sprintf("Replacing a Node requires %d Ready, schedulable workers, found %d",
			nhcparams.MinWorkersForReplacedNode, len(workers)))
	}

	excluded, err := helpers.SSHBastionNodes(ctx, APIClient)
	Expect(err).ToNot(HaveOccurred(), "SSH bastion Pods must be readable")
	var leaderNode string
	Eventually(func() error {
		var err error
		leaderNode, err = helpers.GetActiveControllerNode(
			ctx, APIClient, nhcparams.ControllerLeaseName, medik8sparams.OperatorNs)

		return err
	}, nhcparams.LeaderAcquisitionTimeout, nhcparams.DefaultPollInterval).Should(Succeed(),
		"The active NHC controller must be known")
	excluded = append(excluded, leaderNode)

	for index := range workers {
		if !slices.Contains(excluded, workers[index].Name) && isPlainWorker(&workers[index]) {
			return &workers[index]
		}
	}
	Skip(fmt.Sprintf("No worker without taints and additional roles found (excluded: %v)", excluded))

	return nil
}

func isPlainWorker(node *corev1.Node) bool {
	// The Machine API may terminate a spot instance whose Node is missing.
	if _, isSpot := node.Labels[interruptibleInstanceLabel]; isSpot {
		return false
	}
	for key := range node.Labels {
		if strings.HasPrefix(key, nodeRolePrefix) && key != nodeRolePrefix+"worker" {
			return false
		}
	}

	return len(node.Spec.Taints) == 0 && node.Labels[corev1.LabelHostname] != ""
}

func buildReplacedNodeNHC(node *corev1.Node) *unstructured.Unstructured {
	GinkgoHelper()
	nhc := buildNHCWithTestRemediation(nhcparams.NHCReplacedNodeTestName)
	spec := nhcSpec(nhc)
	spec["selector"] = map[string]interface{}{
		"matchLabels": map[string]interface{}{corev1.LabelHostname: node.Labels[corev1.LabelHostname]},
	}
	spec["minHealthy"] = int64(0)
	spec["unhealthyConditions"] = []interface{}{map[string]interface{}{
		"type":     replacedNodeTestConditionType,
		"status":   string(corev1.ConditionTrue),
		"duration": nhcparams.TestRemediationUnhealthyDuration,
	}}

	return nhc
}

// rebootedNode returns the Node with the name of the given one once it runs a new boot and is Ready.
func rebootedNode(ctx context.Context, before *corev1.Node) (*corev1.Node, error) {
	node, err := APIClient.CoreV1Interface.Nodes().Get(ctx, before.Name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if node.Status.NodeInfo.BootID == before.Status.NodeInfo.BootID {
		return nil, fmt.Errorf("node %s has not rebooted yet", node.Name)
	}
	if !helpers.IsNodeReady(node) {
		return nil, fmt.Errorf("node %s is not Ready yet", node.Name)
	}
	// NHC postpones remediation while the current and desired machine configs differ.
	if node.Annotations[currentMachineConfigKey] != before.Annotations[currentMachineConfigKey] {
		return nil, fmt.Errorf("node %s has machine config %q, expected %q", node.Name,
			node.Annotations[currentMachineConfigKey], before.Annotations[currentMachineConfigKey])
	}

	return node, nil
}

func getTestRemediation(ctx context.Context, name string) (*unstructured.Unstructured, error) {
	remediation := &unstructured.Unstructured{}
	remediation.SetGroupVersionKind(testRemediationGVK)
	err := APIClient.Get(ctx, client.ObjectKey{Name: name}, remediation)

	return remediation, err
}

// remediationForNode returns the remediation CR only when it was created for exactly this Node object.
func remediationForNode(ctx context.Context, node *corev1.Node) (*unstructured.Unstructured, error) {
	remediation, err := getTestRemediation(ctx, node.Name)
	if err != nil {
		return nil, err
	}
	if remediation.GetDeletionTimestamp() != nil {
		return nil, fmt.Errorf("remediation CR %s is being deleted", node.Name)
	}
	if uid := remediation.GetAnnotations()[nodeUIDAnnotation]; uid != string(node.UID) {
		return nil, fmt.Errorf("remediation CR %s is for Node UID %q, expected %q", node.Name, uid, node.UID)
	}

	return remediation, nil
}

// nhcTracksRemediation checks that the given CR is the only remediation in the status entry of the Node.
func nhcTracksRemediation(ctx context.Context, nodeName string, remediationUID types.UID) error {
	nhc := &unstructured.Unstructured{}
	nhc.SetGroupVersionKind(nhcGVK)
	if err := APIClient.Get(ctx, client.ObjectKey{Name: nhcparams.NHCReplacedNodeTestName}, nhc); err != nil {
		return err
	}
	unhealthyNodes, _, err := unstructured.NestedSlice(nhc.Object, "status", "unhealthyNodes")
	if err != nil {
		return err
	}
	if len(unhealthyNodes) != 1 {
		return fmt.Errorf("expected one unhealthy node, got %v", unhealthyNodes)
	}
	entry, isMap := unhealthyNodes[0].(map[string]interface{})
	if !isMap || entry["name"] != nodeName {
		return fmt.Errorf("expected unhealthy node %s, got %v", nodeName, unhealthyNodes[0])
	}
	remediations, _, err := unstructured.NestedSlice(entry, "remediations")
	if err != nil {
		return err
	}
	if len(remediations) != 1 {
		return fmt.Errorf("expected one remediation of node %s, got %v", nodeName, remediations)
	}
	remediation, ok := remediations[0].(map[string]interface{})
	if !ok {
		return fmt.Errorf("unexpected remediation entry %v", remediations[0])
	}
	if uid, _, _ := unstructured.NestedString(remediation, "resource", "uid"); uid != string(remediationUID) {
		return fmt.Errorf("NHC status references remediation UID %q, expected %q", uid, remediationUID)
	}

	return nil
}

// releaseReplacedNodeTestState lets NHC finish the remediation, because the webhook rejects
// deletion of a remediating NHC and a paused NHC never finishes. It is safe to call repeatedly.
func releaseReplacedNodeTestState(ctx context.Context) error {
	nodes, err := APIClient.CoreV1Interface.Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for index := range nodes.Items {
		node := &nodes.Items[index]
		if !slices.ContainsFunc(node.Status.Conditions, func(condition corev1.NodeCondition) bool {
			return condition.Type == replacedNodeTestConditionType
		}) {
			continue
		}
		if err := patchReplacedNodeTestCondition(ctx, node, ""); err != nil && !k8serrors.IsNotFound(err) {
			return err
		}
	}

	return client.IgnoreNotFound(patchReplacedNodeNHCPause(ctx, nil))
}

func patchReplacedNodeNHCPause(ctx context.Context, requests []string) error {
	patch, err := json.Marshal(map[string]interface{}{"spec": map[string]interface{}{"pauseRequests": requests}})
	if err != nil {
		return err
	}
	nhc := &unstructured.Unstructured{}
	nhc.SetGroupVersionKind(nhcGVK)
	nhc.SetName(nhcparams.NHCReplacedNodeTestName)

	return APIClient.Patch(ctx, nhc, client.RawPatch(types.MergePatchType, patch))
}

// testConditionExpired checks that the test condition is older than the unhealthy duration of the NHC.
func testConditionExpired(ctx context.Context, node *corev1.Node) error {
	duration, err := time.ParseDuration(nhcparams.TestRemediationUnhealthyDuration)
	if err != nil {
		return err
	}
	current, err := APIClient.CoreV1Interface.Nodes().Get(ctx, node.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	for _, condition := range current.Status.Conditions {
		if condition.Type == replacedNodeTestConditionType && condition.Status == corev1.ConditionTrue &&
			time.Since(condition.LastTransitionTime.Time) > duration {
			return nil
		}
	}

	return fmt.Errorf("test condition of node %s has not been True for %s yet", node.Name, duration)
}

// patchReplacedNodeTestCondition sets the test-only condition, or removes it when status is empty.
func patchReplacedNodeTestCondition(ctx context.Context, node *corev1.Node, status corev1.ConditionStatus) error {
	condition := map[string]interface{}{"type": replacedNodeTestConditionType, "$patch": "delete"}
	if status != "" {
		now := metav1.Now()
		condition = map[string]interface{}{
			"type": replacedNodeTestConditionType, "status": status, "reason": "RegressionTest",
			"message": "Harmless NHC test condition", "lastHeartbeatTime": now, "lastTransitionTime": now,
		}
	}

	return patchNodeByUID(ctx, node, map[string]interface{}{
		"metadata": map[string]interface{}{"uid": node.UID},
		"status":   map[string]interface{}{"conditions": []interface{}{condition}},
	}, "status")
}

// restoreNodeLabels adds the labels that kubelet did not set on the new Node.
func restoreNodeLabels(ctx context.Context, before *corev1.Node) error {
	node, err := APIClient.CoreV1Interface.Nodes().Get(ctx, before.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	missing := map[string]string{}
	for key, value := range before.Labels {
		if _, found := node.Labels[key]; !found {
			missing[key] = value
		}
	}

	return patchNodeByUID(ctx, node, map[string]interface{}{
		"metadata": map[string]interface{}{"uid": node.UID, "labels": missing},
	})
}

func patchNodeByUID(
	ctx context.Context, node *corev1.Node, patch map[string]interface{}, subresources ...string,
) error {
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = APIClient.CoreV1Interface.Nodes().Patch(
		ctx, node.Name, types.StrategicMergePatchType, data, metav1.PatchOptions{}, subresources...)

	return err
}
