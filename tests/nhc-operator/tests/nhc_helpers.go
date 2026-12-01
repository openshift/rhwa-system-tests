package tests

import (
	"context"
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/pod"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/nhc-operator/internal/nhcparams"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// nhcGVK is the GroupVersionKind for NodeHealthCheck CRs.
var nhcGVK = schema.GroupVersionKind{
	Group:   nhcparams.CRDGroup,
	Version: nhcparams.CRDVersion,
	Kind:    "NodeHealthCheck",
}

// snrGVK is the GroupVersionKind for SelfNodeRemediation CRs.
var snrGVK = schema.GroupVersionKind{
	Group:   nhcparams.SNRCRDGroup,
	Version: nhcparams.SNRCRDVersion,
	Kind:    "SelfNodeRemediation",
}

var snrListGVK = schema.GroupVersionKind{
	Group:   nhcparams.SNRCRDGroup,
	Version: nhcparams.SNRCRDVersion,
	Kind:    "SelfNodeRemediationList",
}

// snrtGVK is the GroupVersionKind for SelfNodeRemediationTemplate CRs.
var snrtGVK = schema.GroupVersionKind{
	Group:   nhcparams.SNRCRDGroup,
	Version: nhcparams.SNRCRDVersion,
	Kind:    nhcparams.SNRTemplateKind,
}

// buildSNRT builds an unstructured SelfNodeRemediationTemplate CR.
func buildSNRT(name string) *unstructured.Unstructured {
	snrt := &unstructured.Unstructured{}
	snrt.SetGroupVersionKind(snrtGVK)
	snrt.SetName(name)
	snrt.SetNamespace(medik8sparams.OperatorNs)
	snrt.Object["spec"] = map[string]interface{}{
		"template": map[string]interface{}{
			"spec": map[string]interface{}{
				"remediationStrategy": "ResourceDeletion",
			},
		},
	}

	return snrt
}

// verifyDefaultSNRTemplateReady waits for the SNR controller to create the template used by NHC tests.
func verifyDefaultSNRTemplateReady(ctx context.Context) {
	GinkgoHelper()
	Eventually(func() error {
		template := &unstructured.Unstructured{}
		template.SetGroupVersionKind(snrtGVK)

		return APIClient.Get(ctx, client.ObjectKey{
			Name: nhcparams.SNRTemplateName, Namespace: medik8sparams.OperatorNs,
		}, template)
	}, nhcparams.DefaultSNRTemplateTimeout, nhcparams.DefaultPollInterval).Should(Succeed(),
		"SNR template %s/%s must exist before NHC is created",
		medik8sparams.OperatorNs, nhcparams.SNRTemplateName)
}

// cleanupSNRT safely deletes a SelfNodeRemediationTemplate CR by name.
func cleanupSNRT(ctx context.Context, name string) {
	gone := helpers.DeleteRemediationCR(
		ctx, APIClient, snrtGVK, name, medik8sparams.OperatorNs,
		nhcparams.DefaultPollInterval, nhcparams.RemediationCRDeletionTimeout,
		GinkgoWriter.Printf)
	if !gone {
		AddReportEntry("nhc-snrt-cleanup-failed",
			fmt.Sprintf("SelfNodeRemediationTemplate %s still exists and may affect later specs", name))
	}
}

// buildNHCWithSNRT builds an NHC CR that uses a specific SNRT as the remediator.
func buildNHCWithSNRT(nhcName, snrtName string) *unstructured.Unstructured {
	nhc := buildNHCForWorkers(nhcName)
	spec := nhcSpec(nhc)
	spec["remediationTemplate"] = map[string]interface{}{
		"apiVersion": nhcparams.SNRCRDGroup + "/" + nhcparams.SNRCRDVersion,
		"kind":       nhcparams.SNRTemplateKind,
		"name":       snrtName,
		"namespace":  medik8sparams.OperatorNs,
	}

	return nhc
}

// buildNHCForWorkers builds an unstructured NodeHealthCheck CR that monitors
// worker nodes. Uses SNR as the remediator for these tests; NHC works with
// any operator that provides a remediation template CRD.
func buildNHCForWorkers(name string) *unstructured.Unstructured {
	return buildNHC(name, "node-role.kubernetes.io/worker", "Exists", nil)
}

// buildNHCWithHostnameSelectorAndTemplate builds a single-node NHC CR using
// the named SNR template. It uses minHealthy=0 because a single-node selector
// with minHealthy=1 blocks remediation entirely (0/1 healthy < 1 required).
func buildNHCWithHostnameSelectorAndTemplate(name, hostname, templateName string) *unstructured.Unstructured {
	nhc := buildNHC(name, "", "", map[string]interface{}{
		"kubernetes.io/hostname": hostname,
	})

	// Override minHealthy for single-node selector.
	nhcSpec(nhc)["minHealthy"] = int64(0)
	nhcSpec(nhc)["remediationTemplate"] = map[string]interface{}{
		"apiVersion": nhcparams.SNRCRDGroup + "/" + nhcparams.SNRCRDVersion,
		"kind":       nhcparams.SNRTemplateKind,
		"name":       templateName,
		"namespace":  medik8sparams.OperatorNs,
	}

	return nhc
}

// buildNHC builds an unstructured NodeHealthCheck CR with configurable selector.
func buildNHC(name, selectorKey, selectorOp string, matchLabels map[string]interface{}) *unstructured.Unstructured {
	nhc := &unstructured.Unstructured{}
	nhc.SetGroupVersionKind(nhcGVK)
	nhc.SetName(name)
	spec := map[string]interface{}{
		"remediationTemplate": map[string]interface{}{
			"apiVersion": nhcparams.SNRCRDGroup + "/" + nhcparams.SNRCRDVersion,
			"kind":       nhcparams.SNRTemplateKind,
			"name":       nhcparams.SNRTemplateName,
			"namespace":  medik8sparams.OperatorNs,
		},
		"minHealthy": int64(1),
		"unhealthyConditions": []interface{}{
			map[string]interface{}{
				"type":     "Ready",
				"status":   "False",
				"duration": "60s",
			},
			map[string]interface{}{
				"type":     "Ready",
				"status":   "Unknown",
				"duration": "60s",
			},
		},
	}

	if matchLabels != nil {
		spec["selector"] = map[string]interface{}{
			"matchLabels": matchLabels,
		}
	} else {
		spec["selector"] = map[string]interface{}{
			"matchExpressions": []interface{}{
				map[string]interface{}{
					"key":      selectorKey,
					"operator": selectorOp,
				},
			},
		}
	}

	nhc.Object["spec"] = spec

	return nhc
}

// isSNRCRDInstalled checks whether the SelfNodeRemediation CRD is registered.
func isSNRCRDInstalled(ctx context.Context) bool {
	crd := &apiextensionsv1.CustomResourceDefinition{}
	err := APIClient.Get(
		ctx,
		types.NamespacedName{Name: nhcparams.SNRCRDName},
		crd,
	)
	if err == nil {
		return true
	}

	if k8serrors.IsNotFound(err) {
		return false
	}

	Fail(fmt.Sprintf("isSNRCRDInstalled: unexpected error checking CRD %s: %v",
		nhcparams.SNRCRDName, err))

	return false
}

// stopKubeletForRemediation stops kubelet on the target node to trigger
// remediation. SSH is the default because:
//   - oc debug can timeout for 5+ minutes on Prow AWS (unreliable)
//   - SSH is deterministic and fast (~1s via ssh-bastion proxy)
//   - Matches the Python reference implementation (invoke_ssh_on_the_node)
//
// On Prow AWS, SSH traffic is proxied through the ssh-bastion service.
func stopKubeletForRemediation(ctx context.Context, nodeName string) error {
	if medik8sparams.KubeletStopViaOCDebug {
		err := helpers.StopKubelet(
			ctx, nodeName, nhcparams.OCDebugKubeletStopTimeout, GinkgoWriter.Printf,
		)
		if err == nil {
			return nil
		}

		// Stopping kubelet kills the debug pod that ran the command, so oc debug
		// routinely reports failure even when the stop succeeded.
		// Only propagate the original error when the node
		// is still Ready, which means the kubelet did not actually stop.
		if waitErr := helpers.WaitForNodeNotReady(
			ctx, APIClient, nodeName, nhcparams.DefaultPollInterval,
			nhcparams.NodeNotReadyTimeout, GinkgoWriter.Printf,
		); waitErr == nil {
			GinkgoWriter.Printf(
				"oc debug reported an error on %s but the node is NotReady, "+
					"continuing (oc debug error: %v)\n",
				nodeName, err,
			)

			return nil
		}

		return err
	}

	return helpers.StopKubeletSSH(ctx, APIClient, nodeName, nhcparams.SSHTimeout)
}

// startKubeletForRemediation starts kubelet on the target node via SSH.
// SSH is required because oc debug cannot schedule a pod on a node
// whose kubelet is stopped. Used by test 4 (OCP-66814) and as a
// safety-net recovery step in JustAfterEach for all destructive tests.
func startKubeletForRemediation(ctx context.Context, nodeName string) error {
	return helpers.StartKubeletSSH(ctx, APIClient, nodeName, nhcparams.SSHTimeout)
}

// startKubeletForRemediationRetrying retries start like EnableKubeletSSH.
// Used by TestRemediation specs: that dummy remediator does not reboot, so
// recovery depends on a successful SSH start. Uses NodeReadyTimeout so SSH is
// not abandoned while WaitForNodeReady is still allowed to run.
func startKubeletForRemediationRetrying(ctx context.Context, nodeName string) error {
	return helpers.StartKubeletSSHWithRetry(
		ctx, APIClient, nodeName, nhcparams.NodeReadyTimeout, GinkgoWriter.Printf)
}

// isSSHAvailable returns true if an SSH key can be found.
// Used to skip tests that require SSH (e.g. manual kubelet restart).
func isSSHAvailable() bool {
	_, err := helpers.FindSSHKey()

	return err == nil
}

// cleanupNHCCR safely deletes a NodeHealthCheck CR by name and returns true when
// it is confirmed gone. NHC CRs are cluster-scoped (namespace is empty).
func cleanupNHCCR(ctx context.Context, name string) bool {
	gone := helpers.DeleteRemediationCR(
		ctx, APIClient, nhcGVK, name, "",
		nhcparams.DefaultPollInterval, nhcparams.RemediationCRDeletionTimeout,
		GinkgoWriter.Printf)
	if !gone {
		AddReportEntry("nhc-cleanup-failed",
			fmt.Sprintf("NodeHealthCheck %s still exists and may remediate nodes in later specs", name))
	}

	return gone
}

// listNHCsSelectingNode returns the names of the NHC CRs whose spec.selector
// matches the given node labels. A CR without a selector matches every node.
// NHC remediates only one CR at a time, so a spec that needs its own CR to
// reach Remediating must first clear any of these left behind by an
// interrupted sibling spec.
func listNHCsSelectingNode(ctx context.Context, nodeLabels map[string]string) ([]string, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(nhcGVK.GroupVersion().WithKind(nhcGVK.Kind + "List"))

	if err := APIClient.List(ctx, list); err != nil {
		return nil, fmt.Errorf("list NHC CRs: %w", err)
	}

	nodeLabelSet := labels.Set(nodeLabels)
	names := make([]string, 0, len(list.Items))

	for idx := range list.Items {
		selector, err := nhcSelector(&list.Items[idx])
		if err != nil {
			return nil, err
		}

		if selector.Matches(nodeLabelSet) {
			names = append(names, list.Items[idx].GetName())
		}
	}

	return names, nil
}

// nhcSelector converts an NHC CR's spec.selector into a labels.Selector. An
// absent selector is the empty LabelSelector, which matches every node.
func nhcSelector(nhc *unstructured.Unstructured) (labels.Selector, error) {
	rawSelector, found, err := unstructured.NestedMap(nhc.Object, "spec", "selector")
	if err != nil {
		return nil, fmt.Errorf("read spec.selector of NHC CR %s: %w", nhc.GetName(), err)
	}

	var selector metav1.LabelSelector

	if found {
		convErr := runtime.DefaultUnstructuredConverter.FromUnstructured(rawSelector, &selector)
		if convErr != nil {
			return nil, fmt.Errorf("parse spec.selector of NHC CR %s: %w", nhc.GetName(), convErr)
		}
	}

	return metav1.LabelSelectorAsSelector(&selector)
}

// listStaleTestNHCs returns the NHC CRs left by an earlier spec (names
// starting with nhcparams.TestNHCNamePrefix). A leftover NHC keeps watching all
// workers and takes ownership of remediation CRs for nodes that later specs disrupt.
func listStaleTestNHCs(ctx context.Context) ([]string, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(nhcGVK.GroupVersion().WithKind(nhcGVK.Kind + "List"))

	if err := APIClient.List(ctx, list); err != nil {
		return nil, fmt.Errorf("list NHC CRs: %w", err)
	}

	var names []string

	for i := range list.Items {
		if name := list.Items[i].GetName(); strings.HasPrefix(name, nhcparams.TestNHCNamePrefix) {
			names = append(names, name)
		}
	}

	return names, nil
}

// sweepStaleTestNHCs deletes every leftover test NHC CR and fails when one
// remains. The List is retried so a transient API error after an earlier
// destructive spec does not fail setup; each delete is retried by
// cleanupNHCCR itself. leftoverImpact explains what a leftover NHC would break.
func sweepStaleTestNHCs(ctx context.Context, leftoverImpact string) {
	GinkgoHelper()

	var staleNHCs []string

	Eventually(func() error {
		var listErr error
		staleNHCs, listErr = listStaleTestNHCs(ctx)

		return listErr
	}).WithContext(ctx).
		WithTimeout(nhcparams.StaleNHCListTimeout).
		WithPolling(nhcparams.DefaultPollInterval).
		Should(Succeed(), "Failed to list leftover test NHC CRs")

	var remaining []string

	for _, name := range staleNHCs {
		GinkgoWriter.Printf("sweepStaleTestNHCs: deleting leftover NHC %s\n", name)

		if !cleanupNHCCR(ctx, name) {
			remaining = append(remaining, name)
		}
	}

	Expect(remaining).To(BeEmpty(), leftoverImpact)
}

// cleanupSNRCR safely deletes a SelfNodeRemediation CR by name.
// SNR CRs are namespaced in the operator namespace.
func cleanupSNRCR(ctx context.Context, name string) {
	items, err := listSNRCRsForNode(ctx, name)
	if err != nil {
		GinkgoWriter.Printf("cleanupSNRCR: failed to list SNR CRs for %s: %v\n", name, err)

		return
	}

	for i := range items {
		snrName := items[i].GetName()
		gone := helpers.DeleteRemediationCR(
			ctx, APIClient, snrGVK, snrName, medik8sparams.OperatorNs,
			nhcparams.DefaultPollInterval, nhcparams.RemediationCRDeletionTimeout,
			GinkgoWriter.Printf)
		if !gone {
			AddReportEntry("nhc-snr-cleanup-failed",
				fmt.Sprintf("SelfNodeRemediation %s still exists and may remediate nodes in later specs", snrName))
		}
	}
}

func listSNRCRsForNode(ctx context.Context, nodeName string) ([]unstructured.Unstructured, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(snrListGVK)

	if err := APIClient.List(ctx, list, client.InNamespace(medik8sparams.OperatorNs)); err != nil {
		return nil, fmt.Errorf("list SNR CRs: %w", err)
	}

	items := make([]unstructured.Unstructured, 0, 1)

	for i := range list.Items {
		item := list.Items[i]
		if snrCRMatchesNode(item.GetName(), item.GetAnnotations(), nodeName) {
			items = append(items, item)
		}
	}

	return items, nil
}

// snrCRMatchesNode reports whether an SNR CR belongs to the named node. NHC
// creates SNR CRs named either exactly after the node or with a random suffix
// (e.g. "worker-0-8lwbf"), so both forms must match -- the separator is required
// so that node "worker-0" does not claim a CR belonging to "worker-01".
// listSNRCRsForNode and snrCRExists share this so the create-gate, the cleanup
// and the completion wait cannot disagree about which CRs exist.
func snrCRMatchesNode(crName string, annotations map[string]string, nodeName string) bool {
	return crName == nodeName ||
		strings.HasPrefix(crName, nodeName+"-") ||
		annotations["remediation.medik8s.io/node-name"] == nodeName
}

// getNHCPhase returns the current .status.phase of the named NHC CR.
func getNHCPhase(ctx context.Context, name string) (string, error) {
	nhc := &unstructured.Unstructured{}
	nhc.SetGroupVersionKind(nhcGVK)

	if err := APIClient.Get(ctx, client.ObjectKey{Name: name}, nhc); err != nil {
		return "", fmt.Errorf("get NHC %s phase: %w", name, err)
	}

	phase, found, err := unstructured.NestedString(nhc.Object, "status", "phase")
	if err != nil || !found {
		return "", fmt.Errorf("NHC %s has no status.phase", name)
	}

	return phase, nil
}

// getNHCStatusInt64 returns an int64 status field from the named NHC CR.
func getNHCStatusInt64(ctx context.Context, name, field string) (int64, error) {
	nhc := &unstructured.Unstructured{}
	nhc.SetGroupVersionKind(nhcGVK)

	if err := APIClient.Get(ctx, client.ObjectKey{Name: name}, nhc); err != nil {
		return 0, fmt.Errorf("get NHC %s: %w", name, err)
	}

	value, found, err := unstructured.NestedInt64(nhc.Object, "status", field)
	if err != nil || !found {
		return 0, fmt.Errorf("NHC %s has no status.%s", name, field)
	}

	return value, nil
}

// getNHCStatusString returns a string status field from the named NHC CR.
func getNHCStatusString(ctx context.Context, name, field string) (string, error) {
	nhc := &unstructured.Unstructured{}
	nhc.SetGroupVersionKind(nhcGVK)

	if err := APIClient.Get(ctx, client.ObjectKey{Name: name}, nhc); err != nil {
		return "", fmt.Errorf("get NHC %s: %w", name, err)
	}

	value, found, err := unstructured.NestedString(nhc.Object, "status", field)
	if err != nil || !found {
		return "", fmt.Errorf("NHC %s has no status.%s", name, field)
	}

	return value, nil
}

// getNHCObservedNodes returns the .status.observedNodes count from the named NHC CR.
func getNHCObservedNodes(ctx context.Context, name string) (int64, error) {
	return getNHCStatusInt64(ctx, name, "observedNodes")
}

// getNHCHealthyNodes returns the .status.healthyNodes count from the named NHC CR.
func getNHCHealthyNodes(ctx context.Context, name string) (int64, error) {
	return getNHCStatusInt64(ctx, name, "healthyNodes")
}

// getNHCReason returns the current .status.reason of the named NHC CR.
func getNHCReason(ctx context.Context, name string) (string, error) {
	return getNHCStatusString(ctx, name, "reason")
}

// waitForNHCPhase polls until the NHC CR reaches the expected phase.
// Transient API errors are retried; NotFound, Forbidden and Unauthorized fail
// fast because retrying cannot fix them.
// On timeout the error names the last observed phase and the last API error,
// so a stuck phase is not reported as an unrelated client error from the final poll.
func waitForNHCPhase(ctx context.Context, name, expectedPhase string, timeout time.Duration) error {
	lastPhase := "<not observed>"

	var lastErr error

	err := wait.PollUntilContextTimeout(
		ctx, nhcparams.DefaultPollInterval, timeout, true,
		func(pollCtx context.Context) (bool, error) {
			phase, err := getNHCPhase(pollCtx, name)
			if err != nil {
				// "has no status.phase" means the CR exists but the controller
				// hasn't reconciled yet -- retry. An error caused by the poll
				// deadline itself (for example the client rate limiter refusing
				// to wait past it) is a timeout, not an API failure.
				if strings.Contains(err.Error(), "has no status.phase") || helpers.IsPollDeadlineError(pollCtx, err) {
					return false, nil
				}

				if k8serrors.IsNotFound(err) || k8serrors.IsForbidden(err) || k8serrors.IsUnauthorized(err) {
					return false, err
				}

				// Other API errors (throttling, connection resets) may be transient -- retry.
				lastErr = err

				return false, nil
			}

			lastPhase = phase
			lastErr = nil

			return phase == expectedPhase, nil
		},
	)
	if err != nil && wait.Interrupted(err) {
		if lastErr != nil {
			return fmt.Errorf("NHC %s did not reach phase %s within %s (last phase: %s, last API error: %w): %w",
				name, expectedPhase, timeout, lastPhase, lastErr, err)
		}

		return fmt.Errorf("NHC %s did not reach phase %s within %s (last phase: %s): %w",
			name, expectedPhase, timeout, lastPhase, err)
	}

	return err
}

// waitForSNRRemediationComplete polls until the SNR remediation cycle finishes
// for the given node: SNR CR deleted + boot ID changed.
func waitForSNRRemediationComplete(
	ctx context.Context, nodeName, previousBootID string,
) error {
	var snrSeen bool

	return wait.PollUntilContextTimeout(
		ctx, nhcparams.DestructivePollInterval, nhcparams.RemediationCompletionTimeout, true,
		func(ctx context.Context) (bool, error) {
			items, err := listSNRCRsForNode(ctx, nodeName)
			if err != nil {
				return false, err
			}

			if len(items) > 0 {
				if !snrSeen {
					GinkgoWriter.Printf(
						"SNR CR %s detected for node %s -- remediation in progress\n",
						items[0].GetName(), nodeName)
					snrSeen = true
				}

				return false, nil
			}

			// SNR CR gone. Check if boot ID changed (node rebooted).
			currentBootID, bootErr := helpers.GetNodeBootIDFromAPI(ctx, APIClient, nodeName)
			if bootErr != nil {
				return false, nil
			}

			if currentBootID != previousBootID {
				if snrSeen {
					GinkgoWriter.Printf("SNR remediation complete: boot ID changed for %s\n", nodeName)
				} else {
					GinkgoWriter.Printf(
						"SNR CR already gone, boot ID changed -- "+
							"remediation completed before observation for %s\n", nodeName)
				}

				return true, nil
			}

			return false, nil
		},
	)
}

// logNHCControllerState logs NHC controller pod states for failure triage.
func logNHCControllerState() {
	pods, err := pod.List(APIClient, medik8sparams.OperatorNs,
		metav1.ListOptions{LabelSelector: nhcparams.OperatorControllerPodLabelSelector})
	if err != nil {
		GinkgoWriter.Printf("logNHCControllerState: failed to list pods: %v\n", err)

		return
	}

	GinkgoWriter.Printf("=== NHC Controller State (%d pods) ===\n", len(pods))

	for _, controllerPod := range pods {
		phase := controllerPod.Object.Status.Phase
		ready := "ready"

		for _, cs := range controllerPod.Object.Status.ContainerStatuses {
			if !cs.Ready {
				ready = "not-ready"

				break
			}
		}

		if len(controllerPod.Object.Status.ContainerStatuses) == 0 {
			ready = "no-containers"
		}

		GinkgoWriter.Printf("  %s: phase=%s containers=%s node=%s\n",
			controllerPod.Object.Name, phase, ready, controllerPod.Object.Spec.NodeName)
	}
}

// countReadyControllerPods returns the number of NHC controller pods that are
// Running with all containers ready.
func countReadyControllerPods(_ context.Context, labelSelector string) (int, error) {
	pods, err := pod.List(APIClient, medik8sparams.OperatorNs,
		metav1.ListOptions{LabelSelector: labelSelector})
	if err != nil {
		return 0, err
	}

	ready := 0

	for _, controllerPod := range pods {
		// Skip terminating pods (being evicted from stopped-kubelet nodes)
		if controllerPod.Object.DeletionTimestamp != nil {
			continue
		}

		if controllerPod.Object.Status.Phase != corev1.PodRunning {
			continue
		}

		// Skip pods with no container statuses yet
		if len(controllerPod.Object.Status.ContainerStatuses) == 0 {
			continue
		}

		allReady := true

		for _, cs := range controllerPod.Object.Status.ContainerStatuses {
			if !cs.Ready {
				allReady = false

				break
			}
		}

		if allReady {
			ready++
		}
	}

	return ready, nil
}

// TestRemediation dummy CRD helpers (for multi-NHC test OCP-66814).

// testRemediationGVK is the GVK for TestRemediation CRs.
var testRemediationGVK = schema.GroupVersionKind{
	Group:   nhcparams.TestRemediationGroup,
	Version: nhcparams.TestRemediationVersion,
	Kind:    "TestRemediation",
}

// multiTemplateGVK is the GVK for the dedicated MultiTemplateRemediationTemplate CRs used by the
// multiple-templates-support acceptance test (OCP-74932). Using a dedicated Kind (not the shared
// TestRemediationTemplate) keeps the webhook's cluster-wide template List scoped to this test's
// two annotated CRs, immune to other specs' TestRemediationTemplate CRs.
var multiTemplateGVK = schema.GroupVersionKind{
	Group:   nhcparams.TestRemediationGroup,
	Version: nhcparams.TestRemediationVersion,
	Kind:    nhcparams.MultiTemplateKind,
}

// buildTestCRD creates a cluster-scoped CRD with spec/status preserve-unknown schema.
func buildTestCRD(
	name, kind, plural, singular, shortName string,
) *apiextensionsv1.CustomResourceDefinition {
	return &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: nhcparams.TestRemediationGroup,
			Scope: apiextensionsv1.ClusterScoped,
			Names: apiextensionsv1.CustomResourceDefinitionNames{
				Kind:       kind,
				Plural:     plural,
				Singular:   singular,
				ShortNames: []string{shortName},
			},
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
				Name:    nhcparams.TestRemediationVersion,
				Served:  true,
				Storage: true,
				Subresources: &apiextensionsv1.CustomResourceSubresources{
					Status: &apiextensionsv1.CustomResourceSubresourceStatus{},
				},
				Schema: &apiextensionsv1.CustomResourceValidation{
					OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
						Type: "object",
						Properties: map[string]apiextensionsv1.JSONSchemaProps{
							"spec":   {Type: "object", XPreserveUnknownFields: ptr.To(true)},
							"status": {Type: "object", XPreserveUnknownFields: ptr.To(true)},
						},
					},
				},
			}},
		},
	}
}

// setupTestRemediationResources creates the dummy TestRemediation CRDs,
// template CR, and RBAC needed for multi-NHC tests.
func setupTestRemediationResources(ctx context.Context) {
	By("Creating TestRemediationTemplate CRD")

	trtCRD := buildTestCRD(nhcparams.TestRemediationTemplateCRDName,
		"TestRemediationTemplate", "testremediationtemplates", "testremediationtemplate", "trt")

	if err := APIClient.Create(ctx, trtCRD); err != nil && !k8serrors.IsAlreadyExists(err) {
		Fail(fmt.Sprintf("Failed to create TestRemediationTemplate CRD: %v", err))
	}

	By("Creating TestRemediation CRD")

	trCRD := buildTestCRD(nhcparams.TestRemediationCRDName,
		"TestRemediation", "testremediations", "testremediation", "tr")

	if err := APIClient.Create(ctx, trCRD); err != nil && !k8serrors.IsAlreadyExists(err) {
		Fail(fmt.Sprintf("Failed to create TestRemediation CRD: %v", err))
	}

	By("Waiting for CRDs to become Established")

	waitForCRDEstablished(ctx, nhcparams.TestRemediationTemplateCRDName)
	waitForCRDEstablished(ctx, nhcparams.TestRemediationCRDName)

	By("Creating TestRemediationTemplate CR")

	trtCR := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": nhcparams.TestRemediationGroup + "/" + nhcparams.TestRemediationVersion,
			"kind":       "TestRemediationTemplate",
			"metadata": map[string]interface{}{
				"name": nhcparams.TestRemediationTemplateName,
			},
			"spec": map[string]interface{}{
				"template": map[string]interface{}{
					"spec": map[string]interface{}{
						"strategy": map[string]interface{}{
							"retryLimit": int64(1),
							"timeout":    "5m0s",
							"type":       "Wait",
						},
					},
				},
			},
		},
	}

	if err := APIClient.Create(ctx, trtCR); err != nil && !k8serrors.IsAlreadyExists(err) {
		Fail(fmt.Sprintf("Failed to create TestRemediationTemplate CR: %v", err))
	}

	By("Creating RBAC for NHC to manage TestRemediation CRs")

	clusterRole := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{
			Name: nhcparams.TestRemediationClusterRoleName,
		},
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{nhcparams.TestRemediationGroup},
			Resources: []string{"testremediations", "testremediations/status", "testremediationtemplates"},
			Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		}},
	}

	if err := APIClient.Create(ctx, clusterRole); err != nil && !k8serrors.IsAlreadyExists(err) {
		Fail(fmt.Sprintf("Failed to create ClusterRole: %v", err))
	}

	clusterRoleBinding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name: nhcparams.TestRemediationClusterRoleBindingName,
		},
		Subjects: []rbacv1.Subject{{
			Kind:      "ServiceAccount",
			Name:      nhcparams.NHCControllerServiceAccount,
			Namespace: medik8sparams.OperatorNs,
		}},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "ClusterRole",
			Name:     nhcparams.TestRemediationClusterRoleName,
		},
	}

	if err := APIClient.Create(ctx, clusterRoleBinding); err != nil && !k8serrors.IsAlreadyExists(err) {
		Fail(fmt.Sprintf("Failed to create ClusterRoleBinding: %v", err))
	}
}

// cleanupTestRemediationResources removes all TestRemediation CRDs, CRs, and RBAC.
// Uses retry + NotFound handling consistent with cleanupNHCCR/cleanupSNRCR.
func cleanupTestRemediationResources(ctx context.Context) {
	deleteWithRetry := func(obj client.Object, desc string) {
		if waitErr := wait.PollUntilContextTimeout(
			ctx, nhcparams.DefaultPollInterval, nhcparams.RemediationCRDeletionTimeout, true,
			func(ctx context.Context) (bool, error) {
				if err := APIClient.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
					if k8serrors.IsNotFound(err) {
						return true, nil
					}

					return false, nil
				}

				if delErr := APIClient.Delete(ctx, obj); delErr != nil {
					if k8serrors.IsNotFound(delErr) {
						return true, nil
					}

					return false, nil
				}

				return false, nil
			},
		); waitErr != nil {
			GinkgoWriter.Printf("Warning: %s not fully deleted within %s: %v\n",
				desc, nhcparams.RemediationCRDeletionTimeout, waitErr)
		}
	}

	// Delete CRs first
	trtCR := &unstructured.Unstructured{}
	trtCR.SetGroupVersionKind(schema.GroupVersionKind{
		Group: nhcparams.TestRemediationGroup, Version: nhcparams.TestRemediationVersion, Kind: "TestRemediationTemplate",
	})
	trtCR.SetName(nhcparams.TestRemediationTemplateName)
	deleteWithRetry(trtCR, "TestRemediationTemplate CR")

	// Delete RBAC
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: nhcparams.TestRemediationClusterRoleBindingName},
	}
	deleteWithRetry(crb, "ClusterRoleBinding")
	clusterRole := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: nhcparams.TestRemediationClusterRoleName},
	}
	deleteWithRetry(clusterRole, "ClusterRole")

	// Delete CRDs (this also GCs all CRs)
	crd := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: nhcparams.TestRemediationCRDName},
	}
	deleteWithRetry(crd, "TestRemediation CRD")
	templateCRD := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: nhcparams.TestRemediationTemplateCRDName},
	}
	deleteWithRetry(templateCRD, "TestRemediationTemplate CRD")
}

// buildNHCWithTestRemediation builds an NHC CR that uses the TestRemediation
// template instead of SNR, with a 10s unhealthy duration. Reuses
// buildNHCForWorkers for the base spec and overrides the remediator.
func buildNHCWithTestRemediation(name string) *unstructured.Unstructured {
	nhc := buildNHCForWorkers(name)
	spec := nhcSpec(nhc)

	// TestRemediationTemplate is cluster-scoped, so no namespace is needed.
	spec["remediationTemplate"] = map[string]interface{}{
		"apiVersion": nhcparams.TestRemediationGroup + "/" + nhcparams.TestRemediationVersion,
		"kind":       "TestRemediationTemplate",
		"name":       nhcparams.TestRemediationTemplateName,
	}
	spec["unhealthyConditions"] = []interface{}{
		map[string]interface{}{
			"type": "Ready", "status": "False", "duration": nhcparams.TestRemediationUnhealthyDuration,
		},
		map[string]interface{}{
			"type": "Ready", "status": "Unknown", "duration": nhcparams.TestRemediationUnhealthyDuration,
		},
	}

	return nhc
}

// escalationStep describes one remediator entry for buildNHCWithEscalation.
type escalationStep struct {
	templateAPIVersion string
	templateKind       string
	templateName       string
	templateNamespace  string
	order              int64
	timeout            string
}

// remediatorConfig holds the template coordinates for a remediator type.
type remediatorConfig struct {
	apiVersion string
	kind       string
	name       string
	namespace  string
}

var snrRemediator = remediatorConfig{
	apiVersion: nhcparams.SNRCRDGroup + "/" + nhcparams.SNRCRDVersion,
	kind:       nhcparams.SNRTemplateKind,
	name:       nhcparams.SNRTemplateName,
	namespace:  medik8sparams.OperatorNs,
}

var testRemediator = remediatorConfig{
	apiVersion: nhcparams.TestRemediationGroup + "/" + nhcparams.TestRemediationVersion,
	kind:       "TestRemediationTemplate",
	name:       nhcparams.TestRemediationTemplateName,
}

// newEscalationStep returns a typed escalation step for the given remediator.
func newEscalationStep(remediator remediatorConfig, order int64, timeout string) escalationStep {
	return escalationStep{
		templateAPIVersion: remediator.apiVersion,
		templateKind:       remediator.kind,
		templateName:       remediator.name,
		templateNamespace:  remediator.namespace,
		order:              order,
		timeout:            timeout,
	}
}

// snrEscalationStep returns an escalation step configured for SNR.
func snrEscalationStep(order int64, timeout string) escalationStep {
	return newEscalationStep(snrRemediator, order, timeout)
}

// testRemediationEscalationStep returns an escalation step configured for TestRemediation.
func testRemediationEscalationStep(order int64, timeout string) escalationStep {
	return newEscalationStep(testRemediator, order, timeout)
}

// buildNHCWithEscalation builds an NHC CR that uses escalatingRemediations
// instead of a single remediationTemplate. The unhealthy condition duration
// uses nhcparams.EscalationUnhealthyDuration so remediation triggers after that duration.
func buildNHCWithEscalation(name string, steps []escalationStep) *unstructured.Unstructured {
	nhc := buildNHCForWorkers(name)
	spec := nhcSpec(nhc)
	delete(spec, "remediationTemplate")
	escalations := make([]interface{}, len(steps))
	for stepIndex, step := range steps {
		tmpl := map[string]interface{}{
			"apiVersion": step.templateAPIVersion,
			"kind":       step.templateKind,
			"name":       step.templateName,
		}
		if step.templateNamespace != "" {
			tmpl["namespace"] = step.templateNamespace
		}

		escalations[stepIndex] = map[string]interface{}{
			"remediationTemplate": tmpl,
			"order":               step.order,
			"timeout":             step.timeout,
		}
	}

	spec["escalatingRemediations"] = escalations
	spec["unhealthyConditions"] = []interface{}{
		map[string]interface{}{
			"type": "Ready", "status": "False", "duration": nhcparams.EscalationUnhealthyDuration,
		},
		map[string]interface{}{
			"type": "Ready", "status": "Unknown", "duration": nhcparams.EscalationUnhealthyDuration,
		},
	}

	return nhc
}

// buildNHCWithEscalationRaw builds an NHC CR with a raw escalatingRemediations
// slice for negative validation tests that need intentionally invalid specs
// (e.g., missing required fields, duplicate values).
func buildNHCWithEscalationRaw(name string, rawSteps []map[string]interface{}) *unstructured.Unstructured {
	nhc := buildNHCForWorkers(name)
	spec := nhcSpec(nhc)
	delete(spec, "remediationTemplate")
	steps := make([]interface{}, len(rawSteps))
	for i, s := range rawSteps {
		steps[i] = s
	}

	spec["escalatingRemediations"] = steps

	return nhc
}

// newEscalationStepRaw returns a raw escalation step map for the given remediator.
// Callers can delete keys to create intentionally invalid specs.
func newEscalationStepRaw(remediator remediatorConfig, order int64, timeout string) map[string]interface{} {
	tmpl := map[string]interface{}{
		"apiVersion": remediator.apiVersion,
		"kind":       remediator.kind,
		"name":       remediator.name,
	}
	if remediator.namespace != "" {
		tmpl["namespace"] = remediator.namespace
	}

	return map[string]interface{}{
		"remediationTemplate": tmpl,
		"order":               order,
		"timeout":             timeout,
	}
}

// validEscalationStepRaw returns a valid raw escalation step for SNR.
func validEscalationStepRaw(order int64, timeout string) map[string]interface{} {
	return newEscalationStepRaw(snrRemediator, order, timeout)
}

// testRemediationStepRaw returns a valid raw escalation step for TestRemediation.
func testRemediationStepRaw(order int64, timeout string) map[string]interface{} {
	return newEscalationStepRaw(testRemediator, order, timeout)
}

// multiTemplateStepRaw returns a raw escalation step referencing a MultiTemplateRemediationTemplate
// CR by name. Used to build an escalation chain with two same-Kind templates that both carry
// the multiple-templates-support annotation (OCP-74932).
func multiTemplateStepRaw(templateName string, order int64, timeout string) map[string]interface{} {
	return newEscalationStepRaw(remediatorConfig{
		apiVersion: nhcparams.TestRemediationGroup + "/" + nhcparams.TestRemediationVersion,
		kind:       nhcparams.MultiTemplateKind,
		name:       templateName,
	}, order, timeout)
}

// buildAnnotatedMultiTemplate builds a MultiTemplateRemediationTemplate CR carrying the
// multiple-templates-support annotation, so the NHC webhook permits multiple templates of
// this Kind within one escalation chain.
func buildAnnotatedMultiTemplate(name string) *unstructured.Unstructured {
	tmpl := &unstructured.Unstructured{}
	tmpl.SetGroupVersionKind(multiTemplateGVK)
	tmpl.SetName(name)
	tmpl.SetAnnotations(map[string]string{nhcparams.MultipleTemplatesSupportAnnotation: "true"})

	return tmpl
}

// setupMultipleTemplateSupport installs the test provider and its two annotated templates.
func setupMultipleTemplateSupport(ctx context.Context) (string, string) {
	removeStaleMultiTemplateRBAC(ctx)

	By("Creating the MultiTemplateRemediationTemplate CRD")

	crd := buildTestCRD(nhcparams.MultiTemplateCRDName, nhcparams.MultiTemplateKind,
		nhcparams.MultiTemplateResource, "multitemplateremediationtemplate", "mtrt")
	Expect(client.IgnoreAlreadyExists(APIClient.Create(ctx, crd))).To(Succeed())
	waitForCRDEstablished(ctx, nhcparams.MultiTemplateCRDName)

	By("Creating two annotated MultiTemplateRemediationTemplate objects")

	for _, name := range []string{nhcparams.MultiTemplateName1, nhcparams.MultiTemplateName2} {
		tmpl := buildAnnotatedMultiTemplate(name)
		err := APIClient.Create(ctx, tmpl)
		if k8serrors.IsAlreadyExists(err) {
			err = APIClient.Get(ctx, client.ObjectKey{Name: name}, tmpl)
		}
		Expect(err).ToNot(HaveOccurred(), "Create or read %s %q", nhcparams.MultiTemplateKind, name)
		Expect(tmpl.GetAnnotations()).To(HaveKeyWithValue(nhcparams.MultipleTemplatesSupportAnnotation, "true"),
			"Existing template %q must match the annotated test fixture", name)
		Expect(tmpl.GetOwnerReferences()).To(BeEmpty(), "Template %q has another owner", name)
		uid := tmpl.GetUID()
		DeferCleanup(func() error {
			return client.IgnoreNotFound(APIClient.Delete(ctx, tmpl, client.Preconditions{UID: &uid}))
		})
	}

	providerRule := installMultiTemplateProviderRole(ctx)
	waitForMultiTemplateListPermission(ctx, providerRule)

	return nhcparams.MultiTemplateName1, nhcparams.MultiTemplateName2
}

// removeStaleMultiTemplateRBAC deletes test RBAC that an interrupted run left behind. Older
// versions of OCP-74932 bound the test role directly to NHC instead of aggregating it.
func removeStaleMultiTemplateRBAC(ctx context.Context) {
	By("Removing test RBAC left by an interrupted run")

	err := APIClient.ClusterRoleBindings().Delete(ctx, nhcparams.LegacyMultiTemplateBindingName, metav1.DeleteOptions{})
	Expect(client.IgnoreNotFound(err)).To(Succeed(),
		"Remove ClusterRoleBinding %q", nhcparams.LegacyMultiTemplateBindingName)
	err = APIClient.ClusterRoles().Delete(ctx, nhcparams.MultiTemplateClusterRoleName, metav1.DeleteOptions{})
	Expect(client.IgnoreNotFound(err)).To(Succeed(),
		"Remove ClusterRole %q", nhcparams.MultiTemplateClusterRoleName)
}

// installMultiTemplateProviderRole creates the labeled provider role and returns its rule.
func installMultiTemplateProviderRole(ctx context.Context) rbacv1.PolicyRule {
	By("Installing the labeled provider ClusterRole")

	rule := rbacv1.PolicyRule{
		APIGroups: []string{nhcparams.TestRemediationGroup},
		Resources: []string{nhcparams.MultiTemplateResource},
		Verbs:     []string{"get", "list", "watch"},
	}
	role := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{
			Name:   nhcparams.MultiTemplateClusterRoleName,
			Labels: map[string]string{nhcparams.RemediationAggregationLabel: "true"},
		},
		Rules: []rbacv1.PolicyRule{rule},
	}
	roles := APIClient.ClusterRoles()
	installed, err := roles.Create(ctx, role, metav1.CreateOptions{})
	Expect(err).ToNot(HaveOccurred(), "Install provider ClusterRole %q", role.Name)
	DeferCleanup(func() error {
		return client.IgnoreNotFound(roles.Delete(ctx, installed.Name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &installed.UID},
		}))
	})

	return rule
}

// reviewMultiTemplateList asks the API server whether a ServiceAccount in the operator namespace
// can list the test provider's templates cluster-wide.
func reviewMultiTemplateList(
	ctx context.Context, serviceAccount string,
) (*authorizationv1.SubjectAccessReviewStatus, error) {
	namespace := medik8sparams.OperatorNs
	review := &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{
		User:   fmt.Sprintf("system:serviceaccount:%s:%s", namespace, serviceAccount),
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + namespace, "system:authenticated"},
		ResourceAttributes: &authorizationv1.ResourceAttributes{
			Group: nhcparams.TestRemediationGroup, Resource: nhcparams.MultiTemplateResource, Verb: "list",
		},
	}}
	result, err := APIClient.K8sClient.AuthorizationV1().SubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		return nil, err
	}

	return &result.Status, nil
}

// waitForMultiTemplateListPermission checks both the aggregated rule and NHC's effective access.
func waitForMultiTemplateListPermission(ctx context.Context, providerRule rbacv1.PolicyRule) {
	By("Waiting for NHC to receive permission to list the provider's templates through aggregation")

	Eventually(ctx, func(check Gomega, pollCtx context.Context) {
		aggregate, err := APIClient.ClusterRoles().Get(pollCtx, nhcparams.NHCAggregateRoleName, metav1.GetOptions{})
		check.Expect(err).ToNot(HaveOccurred())
		check.Expect(aggregate.Rules).To(ContainElement(providerRule),
			"ClusterRole %q must include the provider rule", aggregate.Name)
		status, err := reviewMultiTemplateList(pollCtx, nhcparams.NHCControllerServiceAccount)
		check.Expect(err).ToNot(HaveOccurred())
		check.Expect(status.Allowed).To(BeTrue(), "List permission for %s on %s: %+v",
			nhcparams.NHCControllerServiceAccount, nhcparams.MultiTemplateCRDName, status)
	}, nhcparams.MultiTemplateAccessTimeout, nhcparams.DefaultPollInterval).Should(Succeed())
}

// describeWAOMultiTemplateAccess reports whether WAO's account, which serves NHC admission when WAO
// installs NHC, can list the test provider's templates. It explains admission failures under WAO.
func describeWAOMultiTemplateAccess(ctx context.Context) string {
	namespace, account := medik8sparams.OperatorNs, nhcparams.WAOControllerServiceAccount
	_, err := APIClient.K8sClient.CoreV1().ServiceAccounts(namespace).Get(ctx, account, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return fmt.Sprintf("ServiceAccount %s/%s does not exist, so WAO does not serve NHC admission", namespace, account)
	}

	if err != nil {
		return fmt.Sprintf("Could not read ServiceAccount %s/%s: %v", namespace, account, err)
	}

	status, err := reviewMultiTemplateList(ctx, account)
	if err != nil {
		return fmt.Sprintf("SubjectAccessReview for %s/%s failed: %v", namespace, account, err)
	}

	return fmt.Sprintf("WAO account %s/%s can list %s: %t (reason: %q)",
		namespace, account, nhcparams.MultiTemplateCRDName, status.Allowed, status.Reason)
}

// cleanupTestRemediationCR safely deletes a TestRemediation CR by name.
func cleanupTestRemediationCR(ctx context.Context, name string) {
	gone := helpers.DeleteRemediationCR(
		ctx, APIClient, testRemediationGVK, name, "",
		nhcparams.DefaultPollInterval, nhcparams.RemediationCRDeletionTimeout,
		GinkgoWriter.Printf)
	if !gone {
		AddReportEntry("nhc-testremediation-cleanup-failed",
			fmt.Sprintf("TestRemediation %s still exists and may remediate nodes in later specs", name))
	}
}

// testRemediationCRExists checks if a TestRemediation CR exists for the given node.
// Returns (bool, error) so Gomega propagates API failures instead of treating
// transient errors as "not found".
func testRemediationCRExists(ctx context.Context, nodeName string) (bool, error) {
	tr := &unstructured.Unstructured{}
	tr.SetGroupVersionKind(testRemediationGVK)
	err := APIClient.Get(ctx, client.ObjectKey{Name: nodeName}, tr)
	if err == nil {
		return true, nil
	}

	if k8serrors.IsNotFound(err) {
		return false, nil
	}

	return false, err
}

// waitForCRDEstablished polls until a CRD's Established condition is True.
// This is needed after creating a CRD before creating CRs of that type,
// because the API server needs time to register the new resource.
func waitForCRDEstablished(ctx context.Context, crdName string) {
	if waitErr := wait.PollUntilContextTimeout(
		ctx, 2*time.Second, 60*time.Second, true,
		func(ctx context.Context) (bool, error) {
			crd := &apiextensionsv1.CustomResourceDefinition{}
			if err := APIClient.Get(ctx, types.NamespacedName{Name: crdName}, crd); err != nil {
				return false, nil
			}

			for _, cond := range crd.Status.Conditions {
				if cond.Type == apiextensionsv1.Established && cond.Status == apiextensionsv1.ConditionTrue {
					return true, nil
				}
			}

			return false, nil
		},
	); waitErr != nil {
		Fail(fmt.Sprintf("CRD %s did not become Established within 60s: %v", crdName, waitErr))
	}
}

// snrCRExists checks if a SelfNodeRemediation CR exists for the given node.
// NHC creates SNR CRs with the node name as a prefix plus a random suffix
// (e.g. "worker-0-8lwbf"), so this uses List + prefix match instead of
// exact Get (matching the Python reference: re.search(node_name, cr.name)).
// Returns (bool, error) so Gomega propagates API failures instead of treating
// transient errors as "not found".
func snrCRExists(ctx context.Context, nodeName string) (bool, error) {
	snrList := &unstructured.UnstructuredList{}
	snrList.SetGroupVersionKind(snrGVK)

	if err := APIClient.List(ctx, snrList, client.InNamespace(medik8sparams.OperatorNs)); err != nil {
		return false, err
	}

	for i := range snrList.Items {
		if snrCRMatchesNode(
			snrList.Items[i].GetName(), snrList.Items[i].GetAnnotations(), nodeName) {
			return true, nil
		}
	}

	return false, nil
}

// nhcSpec returns the spec map of an NHC unstructured object built by the
// local builders. It fails the test if the shape is unexpected.
func nhcSpec(nhc *unstructured.Unstructured) map[string]interface{} {
	GinkgoHelper()
	spec, ok := nhc.Object["spec"].(map[string]interface{})
	Expect(ok).To(BeTrue(), "NHC object has no map spec")

	return spec
}

// nhcUnhealthyConditions returns the unhealthyConditions slice from an NHC spec.
func nhcUnhealthyConditions(spec map[string]interface{}) []interface{} {
	GinkgoHelper()
	conditions, ok := spec["unhealthyConditions"].([]interface{})
	Expect(ok).To(BeTrue(), "NHC spec has no unhealthyConditions slice")

	return conditions
}

// verifyNHCNodeCount polls until the given int64 status field matches the expected value.
// Used for healthyNodes and observedNodes assertions.
func verifyNHCNodeCount(
	ctx context.Context,
	getter func(context.Context, string) (int64, error),
	expected int64, msg string,
) {
	GinkgoHelper()
	nhcName := nhcparams.NHCCustomTemplateTestName

	Eventually(func(g Gomega) {
		value, err := getter(ctx, nhcName)
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(value).To(Equal(expected), msg)
	}).WithPolling(nhcparams.DefaultPollInterval).
		WithTimeout(nhcparams.NodeNotReadyTimeout).Should(Succeed())
}

// verifyNHCDeploymentReady checks that the NHC controller deployment exists and is ready.
func verifyNHCDeploymentReady() {
	GinkgoHelper()
	nhcDeployment, err := deployment.Pull(
		APIClient, nhcparams.OperatorDeploymentName, medik8sparams.OperatorNs)
	Expect(err).ToNot(HaveOccurred(), "Failed to get NHC deployment")
	Expect(nhcDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
		"NHC deployment is not Ready")
}

// verifyNHCNotCreated asserts that an NHC CR with the given name does not exist.
// Used after webhook-rejected creation attempts where the API server synchronously
// refused the request, so the CR should never appear.
func verifyNHCNotCreated(ctx context.Context, nhcName string) {
	notCreated := &unstructured.Unstructured{}
	notCreated.SetGroupVersionKind(nhcGVK)
	getErr := APIClient.Get(ctx, client.ObjectKey{Name: nhcName}, notCreated)
	if getErr == nil {
		Fail(fmt.Sprintf("NHC CR %q exists but should not have been created", nhcName))
	}

	Expect(k8serrors.IsNotFound(getErr)).To(BeTrue(),
		"NHC CR %q: expected NotFound, got: %v", nhcName, getErr)
}

// verifyNHCPhaseAndReason waits for NHC to reach the expected phase and then
// verifies the status.reason contains the expected substring.
func verifyNHCPhaseAndReason(ctx context.Context, nhcName, phase, expectedReason string, timeout time.Duration) {
	GinkgoHelper()
	Expect(waitForNHCPhase(ctx, nhcName, phase, timeout)).To(Succeed(),
		"NHC %q should reach phase %s", nhcName, phase)

	Eventually(func(g Gomega) {
		reason, err := getNHCReason(ctx, nhcName)
		g.Expect(err).ToNot(HaveOccurred(), "Failed to get NHC %q reason", nhcName)
		g.Expect(reason).To(ContainSubstring(expectedReason),
			"NHC %q reason should contain %q", nhcName, expectedReason)
	}).WithPolling(nhcparams.DefaultPollInterval).
		WithTimeout(timeout).Should(Succeed())
}

// verifyNHCDisabledWithReason waits for NHC to reach Disabled phase and then
// verifies the status.reason contains RemediationTemplateNotFound.
func verifyNHCDisabledWithReason(ctx context.Context, nhcName string) {
	GinkgoHelper()
	verifyNHCPhaseAndReason(ctx, nhcName, nhcparams.NHCPhaseDisabled,
		nhcparams.NHCReasonTemplateNotFound, nhcparams.NodeNotReadyTimeout)
}

// waitForNHCGone polls until the named NHC CR is confirmed deleted.
// Returns (bool, error) so Gomega fails fast on non-NotFound API errors
// instead of retrying until timeout.
func waitForNHCGone(ctx context.Context, nhcName string) {
	GinkgoHelper()

	Eventually(ctx, func() (bool, error) {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(nhcGVK)
		err := APIClient.Get(ctx, client.ObjectKey{Name: nhcName}, obj)
		if k8serrors.IsNotFound(err) {
			return true, nil
		}

		if err != nil {
			return false, err
		}

		return false, nil
	}).WithPolling(nhcparams.DefaultPollInterval).
		WithTimeout(nhcparams.RemediationCRDeletionTimeout).Should(BeTrue(),
		"NHC CR %q still exists after cleanup", nhcName)
}
