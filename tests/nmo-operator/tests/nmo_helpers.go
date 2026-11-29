package tests

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	nmov1beta1 "github.com/medik8s/node-maintenance-operator/api/v1beta1"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/nmo-operator/internal/nmoparams"
)

// isControlPlane reports whether the node carries a master or control-plane role label.
// On compact topologies control-plane nodes also carry the worker label, so they must be
// filtered out: putting one under maintenance can trip the etcd-quorum webhook and reject
// the first (expected-to-succeed) NodeMaintenance for reasons unrelated to these tests.
func isControlPlane(node *corev1.Node) bool {
	if _, ok := node.Labels["node-role.kubernetes.io/master"]; ok {
		return true
	}

	if _, ok := node.Labels["node-role.kubernetes.io/control-plane"]; ok {
		return true
	}

	return false
}

// listSchedulableWorkers returns Ready, schedulable, non-control-plane worker nodes. This is
// the Go equivalent of the Python get_schedulable_nodes_list(node_role=WORKER_ROLE) helper.
func listSchedulableWorkers(ctx context.Context) ([]corev1.Node, error) {
	nodeList := &corev1.NodeList{}
	if err := APIClient.List(ctx, nodeList,
		client.MatchingLabels{"node-role.kubernetes.io/worker": ""}); err != nil {
		return nil, fmt.Errorf("listing worker nodes: %w", err)
	}

	var eligible []corev1.Node

	for i := range nodeList.Items {
		node := &nodeList.Items[i]

		if node.Spec.Unschedulable || isControlPlane(node) {
			continue
		}

		if helpers.IsNodeReady(node) {
			eligible = append(eligible, *node)
		}
	}

	return eligible, nil
}

// selectSchedulableWorker returns the name of a random Ready, schedulable, non-control-plane
// worker node (Python: choice(get_schedulable_nodes_list(WORKER_ROLE))). It retries until an
// eligible node appears, so a node still uncordoning from a prior interrupted run does not
// cause a one-shot failure.
func selectSchedulableWorker(ctx context.Context) string {
	GinkgoHelper()

	return selectSchedulableWorkerExcluding(ctx, "")
}

// selectSchedulableWorkerExcluding is selectSchedulableWorker with one node name removed from
// the candidate set. A caller that is about to drain a node passes the node hosting the NMO
// controller pod: draining it would evict the controller, which then reschedules under a new
// name and invalidates any assertion keyed on the pod name. FAR does the same thing for its
// leader node (helpers.SelectWorkerNode with the leader excluded).
func selectSchedulableWorkerExcluding(ctx context.Context, excludeNode string) string {
	GinkgoHelper()

	var selected string

	Eventually(func() (int, error) {
		eligible, err := listSchedulableWorkers(ctx)
		if err != nil {
			return 0, err
		}

		candidates := make([]corev1.Node, 0, len(eligible))

		for _, node := range eligible {
			if node.Name != excludeNode {
				candidates = append(candidates, node)
			}
		}

		if len(candidates) == 0 {
			return 0, nil
		}

		sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })
		selected = candidates[rand.Intn(len(candidates))].Name

		return len(candidates), nil
	}, nmoparams.UncordonTimeout, nmoparams.DefaultPollInterval).Should(BeNumerically(">", 0),
		"no eligible schedulable non-control-plane worker node found (excluding %q)", excludeNode)

	return selected
}

// newNodeMaintenance builds a NodeMaintenance CR for the given name and node using the
// shared collision-test reason.
func newNodeMaintenance(name, nodeName string) *nmov1beta1.NodeMaintenance {
	return newNodeMaintenanceWithReason(name, nodeName, nmoparams.CollisionReason)
}

// newNodeMaintenanceWithReason builds a NodeMaintenance CR recording why the test put the node
// under maintenance. The reason surfaces on the CR and in NMO's events, so each scenario
// supplies its own rather than sharing one.
func newNodeMaintenanceWithReason(name, nodeName, reason string) *nmov1beta1.NodeMaintenance {
	return &nmov1beta1.NodeMaintenance{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Spec: nmov1beta1.NodeMaintenanceSpec{
			NodeName: nodeName,
			Reason:   reason,
		},
	}
}

// waitForMaintenanceSucceeded blocks until the named NodeMaintenance reaches the Succeeded
// phase, re-fetching the CR each poll and failing fast when the CR disappears mid-wait.
// The optional budget overrides the default worker-scale MaintenanceTimeout; the
// control-plane lease interop variant passes ControlPlaneMaintenanceTimeout, because
// control-plane drains are slower than worker drains.
func waitForMaintenanceSucceeded(ctx context.Context, name string, budget ...time.Duration) {
	GinkgoHelper()
	timeout := nmoparams.MaintenanceTimeout
	if len(budget) > 0 {
		timeout = budget[0]
	}

	Eventually(func() (nmov1beta1.MaintenancePhase, error) {
		current := &nmov1beta1.NodeMaintenance{}
		getErr := APIClient.Get(ctx, client.ObjectKey{Name: name}, current)
		if errors.IsNotFound(getErr) {
			// The CR we are waiting on is gone -- no point retrying, fail immediately.
			return "", StopTrying(fmt.Sprintf(
				"NodeMaintenance %s disappeared while awaiting Succeeded phase", name)).Wrap(getErr)
		}

		if getErr != nil {
			return "", fmt.Errorf("getting NodeMaintenance %s: %w", name, getErr)
		}

		return current.Status.Phase, nil
	}, timeout, nmoparams.DefaultPollInterval).Should(Equal(nmov1beta1.MaintenanceSucceeded),
		"NodeMaintenance %s did not reach Succeeded phase", name)
}

// assertMaintenanceSucceeded verifies a node has fully entered maintenance, mirroring the
// Python is_maintenance_succeeded helper: the NodeMaintenance reaches Succeeded, the node is
// cordoned and carries both maintenance NoSchedule taints, and the drain has completed (all
// pods evicted). This also guarantees the node is Unschedulable, which is what lets a
// subsequent selectSchedulableWorker deterministically pick a different node for a
// name-collision test. The optional budget paces the waits, defaulting to the worker-scale
// MaintenanceTimeout (see waitForMaintenanceSucceeded).
func assertMaintenanceSucceeded(ctx context.Context, name, nodeName string, budget ...time.Duration) {
	GinkgoHelper()
	timeout := nmoparams.MaintenanceTimeout
	if len(budget) > 0 {
		timeout = budget[0]
	}

	waitForMaintenanceSucceeded(ctx, name, timeout)
	assertNodeCordonAndTaint(nodeName, true, timeout)
	assertNodeUnschedulableTaint(nodeName)
	assertDrainCompleted(ctx, name, timeout)
}

// restartKubeletIfNotReadyBestEffort restarts kubelet over SSH when the node is NotReady,
// warning and recording a report entry on failure instead of failing: it runs inside
// DeferCleanup, where a failure would abort the cleanups registered after it. A node read
// failure also triggers the restart attempt: starting an already-running kubelet is a
// no-op, a missed restart is not.
func restartKubeletIfNotReadyBestEffort(ctx context.Context, nodeName, reportEntryName string) {
	node := &corev1.Node{}
	getErr := APIClient.Get(ctx, client.ObjectKey{Name: nodeName}, node)
	if getErr != nil || !helpers.IsNodeReady(node) {
		if sshErr := helpers.StartKubeletSSHWithRetry(
			ctx, APIClient, nodeName, nmoparams.RebootTimeout, GinkgoWriter.Printf,
		); sshErr != nil {
			GinkgoWriter.Printf("WARNING: failed to restart kubelet on node %s: %v\n", nodeName, sshErr)
			AddReportEntry(reportEntryName, fmt.Sprintf("node %s: %v", nodeName, sshErr))
		}
	}
}

// assertNMODeploymentReady verifies the NMO controller deployment is Ready. Callers wrap
// it with their own By() step so the Ginkgo output names the scenario-specific reason
// for the check (a readiness precondition, or the control-plane lease variant's
// pre-creation controller check).
func assertNMODeploymentReady() {
	GinkgoHelper()
	nmoDeployment, err := deployment.Pull(
		APIClient, nmoparams.OperatorDeploymentName, medik8sparams.OperatorNs)
	Expect(err).ToNot(HaveOccurred(), "Failed to get NMO deployment")
	Expect(nmoDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
		"NMO deployment is not Ready")
}

// deleteNMBestEffort deletes the named NodeMaintenance and waits until it is gone. It is safe
// to call from cleanup: it uses wait.PollUntilContextTimeout (never Fail/panic) and retries
// through any transient (non-NotFound) API error until the timeout, logging a warning, so a
// single blip on a busy cluster does not abandon the deletion.
func deleteNMBestEffort(ctx context.Context, name string) {
	deleteObjectBestEffort(ctx,
		&nmov1beta1.NodeMaintenance{ObjectMeta: metav1.ObjectMeta{Name: name}},
		"NodeMaintenance "+name)
}

// deleteObjectBestEffort deletes the given object and waits until it is gone. It is safe
// to call from cleanup for the same reasons as deleteNMBestEffort, and generalizes it to
// any typed object, so fixture resources (Deployments, PodDisruptionBudgets) share one
// retry loop instead of each test growing its own variant.
func deleteObjectBestEffort(ctx context.Context, obj client.Object, description string) {
	waitErr := wait.PollUntilContextTimeout(ctx, nmoparams.DefaultPollInterval, nmoparams.CRDeletionTimeout, true,
		func(ctx context.Context) (bool, error) {
			if delErr := APIClient.Delete(ctx, obj); delErr != nil && !errors.IsNotFound(delErr) {
				GinkgoWriter.Printf("WARNING: deleting %s failed, retrying: %v\n", description, delErr)

				return false, nil
			}

			getErr := APIClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)
			if getErr != nil && !errors.IsNotFound(getErr) {
				GinkgoWriter.Printf("WARNING: checking %s after delete failed, retrying: %v\n", description, getErr)

				return false, nil
			}

			return errors.IsNotFound(getErr), nil
		})
	if waitErr != nil {
		GinkgoWriter.Printf("WARNING: %s not confirmed deleted within timeout: %v\n", description, waitErr)
	}
}

// waitForNodeRecoveryBestEffort waits until the node is Ready, uncordoned, and free of the
// drain taint. Like deleteNMBestEffort it is cleanup-safe (wait.PollUntilContextTimeout, warn
// only) and retries through any transient error until the timeout.
func waitForNodeRecoveryBestEffort(ctx context.Context, nodeName string) {
	waitErr := wait.PollUntilContextTimeout(ctx, nmoparams.DefaultPollInterval, nmoparams.UncordonTimeout, true,
		func(ctx context.Context) (bool, error) {
			node := &corev1.Node{}
			if err := APIClient.Get(ctx, client.ObjectKey{Name: nodeName}, node); err != nil {
				GinkgoWriter.Printf("WARNING: getting node %s during recovery, retrying: %v\n", nodeName, err)

				return false, nil
			}

			if node.Spec.Unschedulable || hasDrainTaint(node.Spec.Taints) {
				return false, nil
			}

			return helpers.IsNodeReady(node), nil
		})
	if waitErr != nil {
		GinkgoWriter.Printf("WARNING: node %s did not fully recover (Ready, uncordoned, untainted) within timeout: %v\n",
			nodeName, waitErr)
	}
}

// cleanupCollisionNMs deletes the given NodeMaintenance CRs and waits for the target node to
// return to a Ready, uncordoned state. All steps are best-effort (no Fail/panic) so a slow
// node recovery cannot leave earlier deletions unattempted. This mirrors the Python
// teardown_method, which deletes every NodeMaintenance object left by the test.
func cleanupCollisionNMs(ctx context.Context, nodeName string, names ...string) {
	for _, name := range names {
		deleteNMBestEffort(ctx, name)
	}

	if nodeName != "" {
		waitForNodeRecoveryBestEffort(ctx, nodeName)
	}
}
