package tests

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"

	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"

	"github.com/medik8s/system-tests/tests/internal/labels"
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
// skips on topologies that cannot spare a control-plane node -- the guard set of the
// control-plane quorum spec, shared with the NMO-held lease interop variant --
// because putting a master under maintenance must not threaten etcd quorum.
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
			kubeletStopped bool
		)

		BeforeAll(func() {
			ctx := context.Background()
			targetNodeName = leaseInteropBeforeAll(ctx, leaseInteropVariant{
				selectTarget:   selectLeaseTargetMaster,
				preCleanBudget: nmoparams.ControlPlaneMaintenanceTimeout,
				variantGuards:  requireLeaseEligibleControlPlane,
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
				// The target is control-plane, so the cleanup runs on the
				// control-plane budgets with the unschedulable-taint check.
				DeferCleanup(func() {
					AddReportEntry("lease-blocked-cp-timeline", timeline)
					recoverLeaseTestNode(targetNodeName, nmCRName, kubeletStopped, true)
				})

				// The kubelet stop is the first disruptive action of the scenario below;
				// the flag must be set before it so a failure between the stop attempt
				// and the node leaving Ready still triggers the recovery restart.
				kubeletStopped = true
				verifyNHCRemediatesAndHoldsLease(
					ctx, targetNodeName, nmoparams.NHCLeaseMasterSelectorKey, timeline)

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
