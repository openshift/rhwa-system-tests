package tests

import (
	"context"
	"fmt"
	"math/rand"
	"slices"
	"sort"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/nmo-operator/internal/nmoparams"
)

// The control-plane variant of the NMO+NHC node lease interop test (OCP-66800) ports
// the Python test_nhc_node_lease_on_cp: the flow of the worker variant (OCP-65652) on
// a control-plane node, whose NHC CR selects node-role.kubernetes.io/master. While NHC
// remediates a master (kubelet stopped), NHC holds the node's lease in medik8s-leases
// and a NodeMaintenance CR created for that node must not complete -- it stays Running
// with status.lastError naming the NHC as the lease holder. When kubelet is restarted,
// remediation ends, the same NodeMaintenance completes and NMO takes over the lease;
// deleting it leaves no lease in the namespace. Two details differ from the worker
// variant: the NodeMaintenance is only created after the NMO controller deployment is
// verified Ready (the Python reference checks it in this variant alone), and the spec
// skips on topologies that cannot spare a control-plane node -- a single-replica
// control plane, fewer than three control-plane nodes, an etcd quorum PodDisruptionBudget
// that cannot be assessed or does not tolerate exactly one disruption, or no eligible
// master after excluding the NMO controller's and the SSH bastion's nodes -- mirroring
// the guards of the control-plane quorum spec, because putting a master under
// maintenance must not threaten etcd quorum.
var _ = Describe("NMO Maintenance Blocked by NHC Node Lease on Control-Plane",
	Serial,
	Ordered,
	Label(
		labels.OperatorNMO,
		labels.OperatorNHC,
		labels.OperatorInterop,
		labels.TierInterop,
		labels.DisruptionDestructive,
		labels.PlatformAny,
		labels.FrequencyWeekly,
		labels.ComponentRemediation,
		labels.StabilityCandidate,
	),
	func() {
		var (
			targetNodeName string
			nmCRName       string
		)

		BeforeAll(func() {
			ctx := context.Background()
			targetNodeName = leaseInteropBeforeAll(ctx, leaseInteropVariant{
				selectTarget:   selectLeaseTargetControlPlaneNode,
				preCleanBudget: nmoparams.ControlPlaneMaintenanceTimeout,
				variantGuards:  cpLeaseTopologyGuards,
			})
			nmCRName = nmoparams.NMNamePrefix + targetNodeName
		})

		It("Verify NMO does not maintain a control-plane node leased by NHC and maintains it once remediation ends",
			reportxml.ID("66800"),
			func() {
				ctx := context.Background()
				timeline := map[string]string{}

				// Registered before anything disruptive: a failure in any later step
				// must still delete the CRs and recover the node. The timeline is
				// reported from the cleanup so a failed spec still carries the
				// partial timeline -- the best forensic record of a lease hand-over.
				DeferCleanup(func() {
					AddReportEntry("lease-blocked-cp-timeline", timeline)
					recoverLeaseTestControlPlaneNode(targetNodeName, nmCRName, nmoparams.NHCLeaseCRName)
				})

				verifyNHCRemediatesAndHoldsLease(
					ctx, targetNodeName, nmoparams.NHCLeaseControlPlaneSelectorKey, timeline)

				By("Verifying the NMO controller deployment is Ready before creating the NodeMaintenance")
				assertNMODeploymentReady()
				timeline["nmoDeploymentVerified"] = time.Now().UTC().Format(time.RFC3339)
				verifyMaintenanceBlockedByNHCLease(
					ctx, targetNodeName, nmCRName, nmoparams.NHCLeaseCPBlockedReason, timeline)
				verifyMaintenanceSucceedsAfterLeaseRelease(
					ctx, targetNodeName, nmCRName,
					nmoparams.ControlPlaneMaintenanceTimeout, nmoparams.ControlPlaneMaintenanceTimeout,
					timeline)
			})
	})

// cpLeaseTopologyGuards skips topologies that cannot spare a control-plane node for
// the lease interop test. The shared control-plane safety guards (single-replica
// topology, etcd quorum, admission webhook) come from
// skipUnlessControlPlaneMaintenanceSafe; on top of those, this spec requires enough
// nodes carrying the master role label for its NHC CR's minHealthy arithmetic,
// counted with the same label the NHC CR selects on so the guard and the node
// selection judge the same set.
func cpLeaseTopologyGuards(ctx context.Context) {
	GinkgoHelper()
	skipUnlessControlPlaneMaintenanceSafe(ctx)

	By("Counting nodes carrying the master role label the NHC CR selects on")
	nodeList := &corev1.NodeList{}
	Expect(APIClient.List(ctx, nodeList)).To(Succeed(), "Failed to list nodes")
	masterCount := 0
	for i := range nodeList.Items {
		if _, isMaster := nodeList.Items[i].Labels[nmoparams.NHCLeaseControlPlaneSelectorKey]; isMaster {
			masterCount++
		}
	}

	if masterCount < nmoparams.MinControlPlaneNodesForQuorum {
		Skip(fmt.Sprintf(
			"Control-plane lease interop test requires at least %d nodes labeled %s, found %d",
			nmoparams.MinControlPlaneNodesForQuorum, nmoparams.NHCLeaseControlPlaneSelectorKey, masterCount))
	}
}

// selectLeaseTargetControlPlaneNode returns the name of a random Ready, schedulable
// control-plane node carrying the master role label -- the exact label the NHC CR
// selects on, so a node this function returns is always one the NHC CR observes --
// excluding the node hosting the NMO controller pod and the nodes hosting the SSH
// bastion. The maintenance drain evicts everything from the target -- including the
// NMO controller, whose deployment the spec verifies Ready before creating the
// NodeMaintenance, and on AWS the ssh-bastion pod that recovery SSH depends on. The
// eligibility guard runs over the same filtered candidate set as the selection, so a
// guard pass can never be followed by the selection picking an excluded node. The
// Python reference picked any master-label node without these filters.
func selectLeaseTargetControlPlaneNode(ctx context.Context) string {
	GinkgoHelper()
	By("Selecting a control-plane node that hosts neither the NMO controller pod nor the SSH bastion")
	_, nmoPodNodeName := nmoControllerPod()
	bastionNodes, err := helpers.SSHBastionNodes(ctx, APIClient)
	Expect(err).ToNot(HaveOccurred(), "Failed to list SSH bastion nodes")
	excluded := append([]string{nmoPodNodeName}, bastionNodes...)
	nodeList := &corev1.NodeList{}
	Expect(APIClient.List(ctx, nodeList)).To(Succeed(), "Failed to list nodes")
	candidates := make([]corev1.Node, 0, len(nodeList.Items))
	for i := range nodeList.Items {
		node := &nodeList.Items[i]
		if node.Spec.Unschedulable || !helpers.IsNodeReady(node) {
			continue
		}

		if _, isMaster := node.Labels[nmoparams.NHCLeaseControlPlaneSelectorKey]; !isMaster {
			continue
		}

		if slices.Contains(excluded, node.Name) {
			continue
		}

		candidates = append(candidates, *node)
	}

	if len(candidates) == 0 {
		Skip(fmt.Sprintf(
			"No eligible Ready schedulable control-plane node found for the NHC lease interop "+
				"test excluding %v (the NMO controller and SSH bastion nodes)",
			excluded))
	}

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })

	return candidates[rand.Intn(len(candidates))].Name
}

// recoverLeaseTestControlPlaneNode restores the cluster after the control-plane lease
// interop scenario. The NodeMaintenance CR is deleted first, with a control-plane-scale
// budget: NMO's stopMaintenance uncordons and untaints through the API and needs no
// running kubelet, and deleting it first also closes the window in which the NHC CR's
// deletion could release the lease and let the still-existing blocked maintenance
// start draining a master whose kubelet is stopped. The NHC CR follows, then kubelet is
// restarted over SSH only when the node is actually NotReady (a start on a running
// kubelet is a no-op, but flaky SSH against a healthy node would burn the full retry
// budget), and finally the node is waited back to Ready, uncordoned and free of both
// maintenance taints with a control-plane-scale budget. A failed kubelet restart is
// reported rather than raised to a failure: failing inside DeferCleanup would abort
// the TestRemediation fixture teardown registered earlier, leaking cluster-scoped
// CRDs -- the report entry surfaces the NotReady master instead.
func recoverLeaseTestControlPlaneNode(nodeName, nmName, nhcName string) {
	cleanupCtx := context.Background()

	By(fmt.Sprintf("Cleanup: deleting NodeMaintenance CR %s if it still exists", nmName))
	deleteNMControlPlaneBestEffort(cleanupCtx, nmName)

	By(fmt.Sprintf("Cleanup: deleting NodeHealthCheck CR %s if it still exists", nhcName))
	nhc := &unstructured.Unstructured{}
	nhc.SetGroupVersionKind(nhcGVK)
	nhc.SetName(nhcName)
	deleteObjectBestEffort(cleanupCtx, nhc, "NodeHealthCheck "+nhcName)

	By(fmt.Sprintf("Cleanup: starting kubelet on node %s if it is NotReady", nodeName))
	restartKubeletIfNotReadyBestEffort(cleanupCtx, nodeName, "lease-interop-cp-kubelet-restart-failed")

	By(fmt.Sprintf("Cleanup: waiting for control-plane node %s to become Ready, uncordoned and untainted", nodeName))
	waitForControlPlaneRecovery(cleanupCtx, nodeName)
}
