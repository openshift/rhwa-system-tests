package tests

import (
	"context"
	"fmt"
	"math/rand"
	"slices"
	"sort"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	configv1 "github.com/openshift/api/config/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/wait"

	nmov1beta1 "github.com/medik8s/node-maintenance-operator/api/v1beta1"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/infrastructure"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/nmo-operator/internal/nmoparams"
)

// The NMO+NHC node lease interop test on a control-plane node (OCP-66801, RHWA-1255)
// ports the Python test_nmo_node_lease_on_cp: the same flow as the worker variant
// (nmo_nhc_lease.go) with the target and the NHC selector moved to control-plane
// nodes. While a master is under NMO maintenance -- so NMO holds its lease in
// medik8s-leases -- an NHC CR selecting control-plane nodes must not remediate it;
// when the NodeMaintenance CR is deleted, NHC takes the lease and remediates; when
// kubelet is restarted, remediation ends and the lease is released. The scenario
// helpers of the worker variant are reused as-is: the flow is identical, only the
// target role changes.
//
// Maintaining a control-plane node is expected to SUCCEED here -- unlike the worker
// selectors, the target is selected among control-plane nodes -- so the spec first
// guards the topology the same way the control-plane quorum spec does: at least
// three control-plane nodes, an etcd PDB tolerating exactly one disruption, and the
// NodeMaintenance admission webhook present. Without those, maintaining a master
// could break etcd quorum, which is an environment limitation, not the behavior
// under test: the spec skips instead. The target also avoids the nodes hosting the
// NMO and NHC controller pods and the SSH bastion: the maintenance drain evicts
// everything from the target, and evicting a controller mid-test would invalidate
// the pod-based checks while the bastion carries the recovery SSH.
var _ = Describe("NMO+NHC Node Lease Interop on Control-Plane",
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
			kubeletStopped bool
		)

		BeforeAll(func() {
			ctx := context.Background()

			By("Checking SSH access is available for kubelet stop/start")
			if !isSSHAvailable() {
				Skip("SSH not available -- the NHC lease interop test needs SSH to stop and " +
					"restart kubelet on the control-plane node")
			}

			By("Registering NMO API scheme")
			err := APIClient.AttachScheme(nmov1beta1.AddToScheme)
			Expect(err).ToNot(HaveOccurred(), "Failed to register NMO scheme")

			By("Verifying NMO deployment is Ready")
			nmoDeployment, err := deployment.Pull(
				APIClient, nmoparams.OperatorDeploymentName, medik8sparams.OperatorNs)
			Expect(err).ToNot(HaveOccurred(), "Failed to get NMO deployment")
			Expect(nmoDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
				"NMO deployment is not Ready")

			By("Verifying NHC is installed")
			if !isCRDInstalled(ctx, nmoparams.NHCCRDName) {
				Skip(fmt.Sprintf("NodeHealthCheck CRD %s not found -- OCP-66801 requires NHC alongside NMO",
					nmoparams.NHCCRDName))
			}

			By("Verifying NHC deployment is Ready")
			nhcDeployment, err := deployment.Pull(
				APIClient, nmoparams.NHCOperatorDeploymentName, medik8sparams.OperatorNs)
			Expect(err).ToNot(HaveOccurred(), "Failed to get NHC deployment")
			Expect(nhcDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
				"NHC deployment is not Ready")

			By("Guarding the topology for a safe control-plane maintenance")
			requireLeaseEligibleControlPlane(ctx)

			// The selection is the last skip guard and runs before any cluster
			// state is mutated: on a cluster whose control-plane nodes all host a
			// controller or the bastion, a skipped run must still leave the
			// cluster untouched.
			By("Selecting a control-plane node that hosts neither controller pod nor the SSH bastion")
			targetNodeName = selectLeaseTargetMaster(ctx)
			nmCRName = nmoparams.NMNamePrefix + targetNodeName
			By(fmt.Sprintf("Selected control-plane node %s", targetNodeName))

			// Every skip guard has run: from here on the spec mutates cluster
			// state, so a skipped run must leave the cluster untouched.
			By("Snapshotting pre-existing NodeHealthCheck CRs")
			preservedNHCs := listAllNHCs(ctx)

			// Registered before the deletion: a failure part-way through the
			// deletion must still restore what was removed.
			DeferCleanup(func() {
				restorePreservedNHCs(preservedNHCs)
			})

			By("Deleting every NodeHealthCheck CR so no other NHC competes for the node lease")
			deleteAllNHCs(ctx, preservedNHCs)

			By("Creating the TestRemediation fixture the NHC CR will point at")
			// Cleanup is registered before setup (it is idempotent and only
			// touches objects this run created), so a failure part-way through
			// setup cannot leak the resources created so far.
			var createdFixture []leaseFixtureObject
			DeferCleanup(func() {
				cleanupLeaseTestRemediation(ctx, createdFixture)
			})
			setupLeaseTestRemediation(ctx, &createdFixture)

			By("Removing leftover TestRemediation CRs from a previous interrupted run")
			preCleanLeaseTestRemediationCRs(ctx)

			By("Pre-cleaning any stale NodeMaintenance CR targeting the selected node")
			// Control-plane teardown (finalizer, uncordon) can exceed the
			// worker-scale timeout the worker variant's callers pass.
			deleteNMsForNode(ctx, targetNodeName, nmoparams.ControlPlaneMaintenanceTimeout)
		})

		It("Verify NHC does not remediate a control-plane node leased by NMO and remediates it once maintenance ends",
			reportxml.ID("66801"),
			func() {
				ctx := context.Background()
				timeline := map[string]string{}

				// Registered before anything disruptive: a failure in any later step
				// must still delete the CRs and recover the node. kubeletStopped is
				// read through the closure, so cleanup sees the latest value. The
				// target is control-plane, so the cleanup runs on the control-plane
				// budgets with the unschedulable-taint check.
				DeferCleanup(func() {
					recoverLeaseTestNode(targetNodeName, nmCRName, nmoparams.NHCLeaseCRName, kubeletStopped, true)
				})

				By(fmt.Sprintf("Creating NodeMaintenance CR %s for node %s", nmCRName, targetNodeName))
				Expect(APIClient.Create(ctx, newNodeMaintenanceWithReason(
					nmCRName, targetNodeName, nmoparams.NHCLeaseInteropCPReason))).To(Succeed(),
					"Failed to create NodeMaintenance CR %s", nmCRName)

				By("Waiting for the node to fully enter maintenance")
				// A control-plane drain can outlast the worker-scale maintenance
				// timeout; the quorum spec gives the identical wait the
				// control-plane budget.
				assertMaintenanceSucceededWithTimeout(
					ctx, nmCRName, targetNodeName, nmoparams.ControlPlaneMaintenanceTimeout)

				By("Verifying NMO holds the node lease")
				assertMaintenanceLease(ctx, targetNodeName, true)
				createLeaseNHC(ctx, nmoparams.NHCLeaseMasterSelectorKey)
				verifyLeaseHeldByNMODuringDisruption(
					ctx, targetNodeName, nmoparams.NHCLeaseCRName, timeline, &kubeletStopped)
				verifyLeaseHandoverToNHC(ctx, targetNodeName, nmCRName, nmoparams.NHCLeaseCRName,
					nmoparams.ControlPlaneMaintenanceTimeout, timeline)
				verifyLeaseReleaseAndRecovery(ctx, targetNodeName, nmoparams.NHCLeaseCRName, timeline)
				AddReportEntry("lease-interop-cp-timeline", timeline)
			})
	})

// requireLeaseEligibleControlPlane skips the spec on topologies where putting a
// control-plane node under maintenance cannot be done safely: single-replica
// (SNO/compact) clusters, fewer than MinControlPlaneNodesForQuorum control-plane
// nodes, or an etcd PDB that does not tolerate exactly one disruption. The
// NodeMaintenance admission webhook must also be present: this spec expects the
// first control-plane maintenance to be admitted, and the webhook is also the
// component preventing a second control-plane drain from breaking etcd quorum.
// Mirrors the guard set of the control-plane quorum spec.
func requireLeaseEligibleControlPlane(ctx context.Context) {
	GinkgoHelper()
	infraConfig, infraErr := infrastructure.Pull(APIClient)
	Expect(infraErr).ToNot(HaveOccurred(), "Failed to pull infrastructure configuration")

	if infraConfig.Object.Status.ControlPlaneTopology == configv1.SingleReplicaTopologyMode {
		Skip("The control-plane lease interop test requires a multi-node control plane (SNO detected)")
	}

	controlPlaneCount, err := helpers.CountControlPlaneNodes(ctx, APIClient)
	Expect(err).ToNot(HaveOccurred(), "Failed to count control-plane nodes")

	if controlPlaneCount < nmoparams.MinControlPlaneNodesForQuorum {
		Skip(fmt.Sprintf(
			"The control-plane lease interop test requires at least %d control-plane nodes, found %d",
			nmoparams.MinControlPlaneNodesForQuorum, controlPlaneCount))
	}

	// The webhook can only assess quorum when openshift-etcd holds exactly one
	// PDB; treat "cannot assess" (missing/multiple PDB, or read error) as a Skip
	// rather than a failure, matching the webhook's own guard.
	pdb, pdbErr := getEtcdQuorumPDB(ctx)
	if pdbErr != nil {
		Skip(fmt.Sprintf("Cannot assess etcd quorum, skipping: %v", pdbErr))
	}

	if pdb.Status.DisruptionsAllowed != nmoparams.ExpectedQuorumDisruptions {
		Skip(fmt.Sprintf(
			"The control-plane lease interop test requires an etcd PDB that tolerates exactly %d "+
				"disruption, found DisruptionsAllowed=%d",
			nmoparams.ExpectedQuorumDisruptions, pdb.Status.DisruptionsAllowed))
	}

	assertNodeMaintenanceWebhookPresent(ctx)
}

// leaseCPExcludedNodes lists the node names the control-plane lease target must
// avoid: the nodes hosting the NMO and NHC controller pods (the maintenance drain
// evicts everything from the target, and a rescheduled controller would invalidate
// the pod-based checks) and the nodes hosting the SSH bastion (recovery SSH
// depends on it). The Python reference picked any master without these filters.
func leaseCPExcludedNodes(ctx context.Context) []string {
	GinkgoHelper()
	_, nmoPodNodeName := nmoControllerPod()
	nhcPodNodeName := nhcControllerPodNode()
	bastionNodes, err := helpers.SSHBastionNodes(ctx, APIClient)
	Expect(err).ToNot(HaveOccurred(), "Failed to list SSH bastion nodes")

	return append([]string{nmoPodNodeName, nhcPodNodeName}, bastionNodes...)
}

// nhcControllerPodNode returns the node hosting a running NHC controller pod, via the
// suite's shared controller-pod lookup (the control-plane=controller-manager label is
// shared by every RHWA operator, so the pods are filtered by the NHC deployment).
func nhcControllerPodNode() string {
	GinkgoHelper()
	_, nodeName := controllerPodNode(nmoparams.NHCOperatorDeploymentName)

	return nodeName
}

// selectLeaseTargetMaster returns a random Ready, schedulable control-plane node
// carrying the master role label -- the label the NHC CR selects on, applied as a
// candidate filter up front so the random pick can never land on a node the NHC CR
// would not select -- excluding the controller and bastion nodes. The candidate
// count is retried like the worker variant's selector: a master transiently
// cordoned or NotReady, residue from an earlier spec's imperfect cleanup, recovers
// within the budget instead of silently disabling the spec. A persistent shortage
// of NHCLeaseMinMasters candidates is an environment limitation (a cluster whose
// masters all host a controller or the bastion, or whose masters carry only the
// control-plane role label), not a product failure: Skip instead of failing red,
// before any cluster state is mutated. Two candidates are required for the same
// reason as the worker variant's minimum: one is maintained and disrupted while at
// least one other stays healthy, so minHealthy 30% still lets NHC remediate once
// maintenance ends.
func selectLeaseTargetMaster(ctx context.Context) string {
	GinkgoHelper()
	excluded := leaseCPExcludedNodes(ctx)
	var candidates []corev1.Node

	waitErr := wait.PollUntilContextTimeout(ctx, nmoparams.DefaultPollInterval,
		nmoparams.UncordonTimeout, true, func(ctx context.Context) (bool, error) {
			nodeList := &corev1.NodeList{}
			if err := APIClient.List(ctx, nodeList); err != nil {
				return false, err
			}

			candidates = leaseEligibleMasters(nodeList.Items, excluded)

			return len(candidates) >= nmoparams.NHCLeaseMinMasters, nil
		})
	if waitErr == nil {
		// The API's list ordering is not stable, so sort before the random pick.
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })

		return candidates[rand.Intn(len(candidates))].Name
	}

	// The poll deadline can expire while a call is in flight, in which case the
	// call surfaces the deadline as its own error: Interrupted covers both
	// spellings, and either means the budget ran out, not that the API broke.
	if wait.Interrupted(waitErr) {
		Skip(fmt.Sprintf(
			"The control-plane lease interop test requires at least %d Ready, schedulable "+
				"control-plane nodes carrying the %s label, excluding %v (the NMO and NHC "+
				"controller and SSH bastion nodes), found %d",
			nmoparams.NHCLeaseMinMasters, nmoparams.NHCLeaseMasterSelectorKey, excluded, len(candidates)))
	}

	Fail(fmt.Sprintf("Failed to list cluster nodes while selecting a control-plane target: %v", waitErr))

	return ""
}

// leaseEligibleMasters filters nodes down to the lease target candidates: Ready,
// schedulable nodes carrying the master role label the NHC CR selects on, minus
// the excluded nodes.
func leaseEligibleMasters(nodes []corev1.Node, excluded []string) []corev1.Node {
	candidates := make([]corev1.Node, 0, len(nodes))
	for i := range nodes {
		node := &nodes[i]
		if _, ok := node.Labels[nmoparams.NHCLeaseMasterSelectorKey]; !ok {
			continue
		}
		if node.Spec.Unschedulable || !helpers.IsNodeReady(node) {
			continue
		}
		if slices.Contains(excluded, node.Name) {
			continue
		}
		candidates = append(candidates, *node)
	}

	return candidates
}
