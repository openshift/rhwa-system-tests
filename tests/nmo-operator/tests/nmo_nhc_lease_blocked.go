package tests

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"sort"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	nmov1beta1 "github.com/medik8s/node-maintenance-operator/api/v1beta1"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/nmo-operator/internal/nmoparams"
)

// The NMO+NHC node lease interop test (OCP-65652) ports the Python
// test_nhc_node_lease_on_worker: while NHC remediates a worker (kubelet stopped), NHC
// holds the node's lease in medik8s-leases, and a NodeMaintenance CR created for that
// node must not complete -- it stays Running with status.lastError naming the NHC as
// the lease holder. When kubelet is restarted, remediation ends, NHC releases the
// lease, and the very NodeMaintenance that was blocked completes and NMO takes over
// the lease; deleting it leaves no lease in the namespace. The completion after the
// release is the positive control: it proves NMO was functional all along and only
// the NHC-held lease held it back, so the blocked window is not vacuous. The spec
// requires both operators and skips when either is missing or when no SSH key is
// available (kubelet restart is only possible over SSH: oc debug cannot schedule on a
// node whose kubelet is down). The NHC-side helpers this spec needs are
// package-private to the NHC suite, so local mirrors live in this file.
var _ = Describe("NMO Maintenance Blocked by NHC Node Lease",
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
	),
	func() {
		var (
			targetNodeName string
			nmCRName       string
		)

		BeforeAll(func() {
			ctx := context.Background()
			targetNodeName = leaseInteropBeforeAll(ctx, leaseInteropVariant{
				selectTarget:   selectLeaseTargetWorker,
				preCleanBudget: nmoparams.MaintenanceTimeout,
			})
			nmCRName = nmoparams.NMNamePrefix + targetNodeName
		})

		It("Verify NMO does not maintain a worker node leased by NHC and maintains it once remediation ends",
			reportxml.ID("65652"),
			func() {
				ctx := context.Background()
				timeline := map[string]string{}

				// Registered before anything disruptive: a failure in any later step
				// must still delete the CRs and recover the node. The timeline is
				// reported from the cleanup so a failed spec still carries the
				// partial timeline -- the best forensic record of a lease hand-over.
				DeferCleanup(func() {
					AddReportEntry("lease-blocked-timeline", timeline)
					recoverLeaseTestNode(targetNodeName, nmCRName, nmoparams.NHCLeaseCRName)
				})

				verifyNHCRemediatesAndHoldsLease(
					ctx, targetNodeName, nmoparams.NHCLeaseWorkerSelectorKey, timeline)
				verifyMaintenanceBlockedByNHCLease(
					ctx, targetNodeName, nmCRName, nmoparams.NHCLeaseBlockedReason, timeline)
				verifyMaintenanceSucceedsAfterLeaseRelease(
					ctx, targetNodeName, nmCRName,
					nmoparams.MaintenanceTimeout, nmoparams.UncordonTimeout, timeline)
			})
	})

// verifyNHCRemediatesAndHoldsLease creates the NHC CR selecting the given node-role
// label, stops kubelet on the target node, and verifies NHC enters Remediating and
// takes the node lease. The NodeMaintenance is only created once both are observed, so
// the blocked window that follows starts from a state where NHC demonstrably holds the
// lease.
func verifyNHCRemediatesAndHoldsLease(
	ctx context.Context, nodeName, selectorKey string, timeline map[string]string,
) {
	GinkgoHelper()
	createLeaseNHC(ctx, selectorKey)

	By(fmt.Sprintf("Stopping kubelet on node %s via SSH", nodeName))
	Expect(helpers.StopKubeletSSH(ctx, APIClient, nodeName, nmoparams.SSHTimeout)).To(Succeed(),
		"Failed to stop kubelet on node %s", nodeName)

	By("Waiting for the node Ready condition to leave True")
	Eventually(func() (corev1.ConditionStatus, error) {
		node, err := getTargetNode(ctx, nodeName)
		if err != nil {
			return "", err
		}

		return nodeReadyConditionStatus(node)
	}, nmoparams.NodeNotReadyTimeout, nmoparams.DefaultPollInterval).Should(Not(Equal(corev1.ConditionTrue)),
		"Node %s Ready condition should leave True after kubelet is stopped", nodeName)
	timeline["notReadyObserved"] = time.Now().UTC().Format(time.RFC3339)

	By("Verifying NHC started remediating the node")
	waitForNHCPhaseValue(ctx, nmoparams.NHCLeaseCRName,
		nmoparams.NHCPhaseRemediating, nmoparams.NHCLeaseRemediationWindow)
	timeline["remediatingObserved"] = time.Now().UTC().Format(time.RFC3339)

	By("Verifying NHC holds the node lease")
	waitForNHCLeaseHolder(ctx, nodeName, nmoparams.NHCLeaseCRName)
	timeline["leaseTakenByNHC"] = time.Now().UTC().Format(time.RFC3339)
}

// verifyMaintenanceBlockedByNHCLease creates the NodeMaintenance CR -- recording the
// scenario's own reason -- while NHC holds the lease, and verifies the block for the
// whole 180s window (Python reference: timeout=180): the CR stays in the Running
// phase, its status.lastError names the NHC as the lease holder, and the lease stays
// with NHC. Running -- not Failed -- is the expected phase: NMO accepted the CR and
// keeps retrying the lease, which is what makes the later completion a meaningful
// positive control.
func verifyMaintenanceBlockedByNHCLease(
	ctx context.Context, nodeName, nmCRName, reason string, timeline map[string]string,
) {
	GinkgoHelper()
	expectedLastError := nmoparams.NHCLeaseBlockedErrorPrefix +
		nmoparams.NHCLeaseHolderPrefix + nmoparams.NHCLeaseCRName

	By(fmt.Sprintf("Creating NodeMaintenance CR %s for node %s", nmCRName, nodeName))
	Expect(APIClient.Create(ctx, newNodeMaintenanceWithReason(nmCRName, nodeName, reason))).To(Succeed(),
		"Failed to create NodeMaintenance CR %s", nmCRName)
	timeline["nmCreated"] = time.Now().UTC().Format(time.RFC3339)

	By("Waiting for the NodeMaintenance to reach Running phase (NMO accepted the CR and is retrying the lease)")
	waitForMaintenanceRunning(ctx, nmCRName)
	timeline["maintenanceRunning"] = time.Now().UTC().Format(time.RFC3339)

	By("Verifying status.lastError reports the lease is held by the NHC")
	Eventually(func() (string, error) {
		return getNMLastError(ctx, nmCRName)
	}, nmoparams.NHCLeaseLastErrorTimeout, nmoparams.DefaultPollInterval).Should(
		ContainSubstring(expectedLastError),
		"NodeMaintenance %s should report the NHC as the lease holder in status.lastError", nmCRName)
	timeline["lastErrorObserved"] = time.Now().UTC().Format(time.RFC3339)

	By(fmt.Sprintf("Verifying the maintenance stays blocked for %s while NHC holds the lease",
		nmoparams.NHCLeaseBlockedWindow))
	Consistently(func() (bool, error) {
		held, err := blockedWindowHolds(ctx, nodeName, nmCRName, expectedLastError)
		if err != nil {
			// A transient API error must not count as a lease violation: retry the
			// poll. A persistent error still fails once the window ends.
			return false, TryAgainAfter(nmoparams.DefaultPollInterval).Wrap(err)
		}

		return held, nil
	}, nmoparams.NHCLeaseBlockedWindow, nmoparams.DefaultPollInterval).Should(BeTrue(),
		"NodeMaintenance %s must stay Running with lastError naming the NHC and the lease "+
			"must stay with NHC while NHC remediates node %s",
		nmCRName, nodeName)
	timeline["negativeWindowEnd"] = time.Now().UTC().Format(time.RFC3339)
}

// blockedWindowHolds checks the three invariants of the NHC-held lease window: the
// NodeMaintenance stays in the Running phase, its status.lastError still names the NHC
// as the blocker, and the node lease is still held by the NHC. Invariant violations
// are reported as (false, nil) with a log line naming the broken invariant; API
// failures are returned as errors so the caller can retry them without masking a
// violation.
func blockedWindowHolds(ctx context.Context, nodeName, nmCRName, expectedLastError string) (bool, error) {
	current := &nmov1beta1.NodeMaintenance{}
	if err := APIClient.Get(ctx, client.ObjectKey{Name: nmCRName}, current); err != nil {
		if k8serrors.IsNotFound(err) {
			GinkgoWriter.Printf("Lease window violated: NodeMaintenance %s disappeared\n", nmCRName)

			return false, nil
		}

		return false, fmt.Errorf("getting NodeMaintenance %s: %w", nmCRName, err)
	}

	if current.Status.Phase != nmov1beta1.MaintenanceRunning {
		GinkgoWriter.Printf("Lease window violated: NodeMaintenance %s phase is %q, want %q\n",
			nmCRName, current.Status.Phase, nmov1beta1.MaintenanceRunning)

		return false, nil
	}

	if !strings.Contains(current.Status.LastError, expectedLastError) {
		GinkgoWriter.Printf("Lease window violated: NodeMaintenance %s lastError is %q, want substring %q\n",
			nmCRName, current.Status.LastError, expectedLastError)

		return false, nil
	}

	lease := &coordinationv1.Lease{}
	if err := APIClient.Get(ctx, client.ObjectKey{
		Namespace: nmoparams.LeaseNamespace,
		Name:      nodeLeaseName(nodeName),
	}, lease); err != nil {
		if k8serrors.IsNotFound(err) {
			GinkgoWriter.Printf("Lease window violated: lease %s is gone\n", nodeLeaseName(nodeName))

			return false, nil
		}

		return false, fmt.Errorf("getting lease %s/%s: %w",
			nmoparams.LeaseNamespace, nodeLeaseName(nodeName), err)
	}

	expectedHolder := nmoparams.NHCLeaseHolderPrefix + nmoparams.NHCLeaseCRName
	holder := "<unset>"
	if lease.Spec.HolderIdentity != nil {
		holder = *lease.Spec.HolderIdentity
	}

	if holder != expectedHolder {
		GinkgoWriter.Printf("Lease window violated: lease %s holder is %q, want %q\n",
			nodeLeaseName(nodeName), holder, expectedHolder)

		return false, nil
	}

	return true, nil
}

// verifyMaintenanceSucceedsAfterLeaseRelease ends the remediation the way the Python
// reference does -- by restarting kubelet, since the TestRemediation Wait strategy
// never finishes on its own -- and verifies the hand-over: NHC returns to Enabled, the
// same NodeMaintenance that was blocked now completes, NMO takes the lease, and
// deleting the NodeMaintenance leaves the node recovered and no lease in
// medik8s-leases at all. maintenanceBudget paces the maintenance-completion waits
// (control-plane drains exceed the worker scale); teardownBudget paces the
// NodeMaintenance deletion and the final uncordon wait.
func verifyMaintenanceSucceedsAfterLeaseRelease(
	ctx context.Context, nodeName, nmCRName string,
	maintenanceBudget, teardownBudget time.Duration, timeline map[string]string,
) {
	GinkgoHelper()
	By(fmt.Sprintf("Starting kubelet on node %s via SSH", nodeName))
	Expect(helpers.StartKubeletSSH(ctx, APIClient, nodeName, nmoparams.SSHTimeout)).To(Succeed(),
		"Failed to start kubelet on node %s", nodeName)

	By("Waiting for the node to become Ready again")
	expectNodeReady(ctx, nodeName)
	timeline["nodeReadyAgain"] = time.Now().UTC().Format(time.RFC3339)

	By("Verifying NHC finished remediating and is Enabled again")
	waitForNHCPhaseValue(ctx, nmoparams.NHCLeaseCRName, nmoparams.NHCPhaseEnabled, nmoparams.NHCEnabledTimeout)

	By("Verifying the previously blocked maintenance now succeeds")
	assertMaintenanceSucceeded(ctx, nmCRName, nodeName, maintenanceBudget)
	timeline["maintenanceSucceeded"] = time.Now().UTC().Format(time.RFC3339)

	By("Verifying NMO holds the node lease")
	assertMaintenanceLease(ctx, nodeName, true)

	By(fmt.Sprintf("Deleting NodeMaintenance CR %s and waiting for removal", nmCRName))
	deleteAndWaitForNMCR(ctx, nmCRName, teardownBudget)
	timeline["nmDeleted"] = time.Now().UTC().Format(time.RFC3339)

	By("Verifying the node is uncordoned, untainted and Ready after maintenance ended")
	assertNodeCordonAndTaint(nodeName, false, teardownBudget)
	expectNodeReady(ctx, nodeName)

	By(fmt.Sprintf("Verifying no lease remains in namespace %s", nmoparams.LeaseNamespace))
	verifyNoLeasesRemain(ctx)
}

// leaseInteropVariant carries what differs between the worker and control-plane lease
// interop specs: how the target node is selected, the budget for pre-cleaning stale
// NodeMaintenance CRs targeting it, and the variant-specific topology guards that must
// pass -- by Skip or by failure -- before anything is mutated on the cluster.
type leaseInteropVariant struct {
	selectTarget   func(ctx context.Context) string
	preCleanBudget time.Duration
	variantGuards  func(ctx context.Context)
}

// leaseInteropBeforeAll runs the setup shared by the NMO+NHC node lease interop
// variants: operator readiness checks, the variant's topology guards, and the
// target-node selection -- all skip-capable and all ahead of any cluster mutation.
// Only then are competing NodeHealthCheck CRs deleted, the TestRemediation fixture
// created and stale CRs pre-cleaned: a cluster whose guards pass but that has no
// eligible target node Skips without having deleted anything. Returns the selected
// target node name.
func leaseInteropBeforeAll(ctx context.Context, variant leaseInteropVariant) string {
	GinkgoHelper()
	By("Checking SSH access is available for kubelet stop/start")
	if !isSSHAvailable() {
		Skip("SSH not available -- the NHC lease interop test needs SSH to stop and restart kubelet on the target node")
	}

	By("Registering NMO API scheme")
	err := APIClient.AttachScheme(nmov1beta1.AddToScheme)
	Expect(err).ToNot(HaveOccurred(), "Failed to register NMO scheme")

	By("Verifying NMO deployment is Ready")
	assertNMODeploymentReady()

	By("Verifying NHC is installed")
	if !isNHCCRDInstalled(ctx) {
		Skip(fmt.Sprintf("NodeHealthCheck CRD %s not found -- the NHC lease interop test requires NHC alongside NMO",
			nmoparams.NHCCRDName))
	}

	By("Verifying NHC deployment is Ready")
	nhcDeployment, err := deployment.Pull(
		APIClient, nmoparams.NHCOperatorDeploymentName, medik8sparams.OperatorNs)
	Expect(err).ToNot(HaveOccurred(), "Failed to get NHC deployment")
	Expect(nhcDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
		"NHC deployment is not Ready")

	if variant.variantGuards != nil {
		variant.variantGuards(ctx)
	}

	targetNodeName := variant.selectTarget(ctx)
	By(fmt.Sprintf("Selected target node %s", targetNodeName))

	By("Deleting every NodeHealthCheck CR so no other NHC competes for the node lease")
	deleteAllNHCs(ctx)

	By("Creating the TestRemediation fixture the NHC CR will point at")
	// Registered before the setup call: a failure part-way through the fixture
	// must still tear down whatever was created.
	DeferCleanup(func() { cleanupLeaseTestRemediation(ctx) })
	setupLeaseTestRemediation(ctx)

	By("Removing leftover TestRemediation CRs from a previous interrupted run")
	preCleanLeaseTestRemediationCRs(ctx)

	By("Pre-cleaning any stale NodeMaintenance CR targeting the selected node")
	deleteNMsForNode(ctx, targetNodeName, variant.preCleanBudget)

	return targetNodeName
}

// expectNodeReady blocks until the node reports Ready, with the suite's reboot budget.
func expectNodeReady(ctx context.Context, nodeName string) {
	GinkgoHelper()
	Expect(helpers.WaitForNodeReady(
		ctx, APIClient, nodeName,
		nmoparams.DefaultPollInterval, nmoparams.RebootTimeout,
		GinkgoWriter.Printf,
	)).To(Succeed(), "Node %s did not become Ready", nodeName)
}

// verifyNoLeasesRemain asserts that no Lease object remains in medik8s-leases. The
// Python reference performs this check once, immediately after the NodeMaintenance
// deletion, without polling: with both operators done, the namespace must be empty.
func verifyNoLeasesRemain(ctx context.Context) {
	GinkgoHelper()
	leaseList := &coordinationv1.LeaseList{}
	Expect(APIClient.List(ctx, leaseList, client.InNamespace(nmoparams.LeaseNamespace))).To(Succeed(),
		"Failed to list leases in namespace %s", nmoparams.LeaseNamespace)
	Expect(leaseList.Items).To(BeEmpty(),
		"No lease should remain in namespace %s after the NodeMaintenance was deleted; found: %s",
		nmoparams.LeaseNamespace, leaseNames(leaseList))
}

// leaseNames renders the names of the leases in a list, for failure messages.
func leaseNames(leaseList *coordinationv1.LeaseList) string {
	names := make([]string, 0, len(leaseList.Items))
	for i := range leaseList.Items {
		names = append(names, leaseList.Items[i].Name)
	}

	return strings.Join(names, ", ")
}

// getNMLastError reads the current status.lastError of the named NodeMaintenance CR,
// fetching it fresh on every call.
func getNMLastError(ctx context.Context, name string) (string, error) {
	current := &nmov1beta1.NodeMaintenance{}
	if err := APIClient.Get(ctx, client.ObjectKey{Name: name}, current); err != nil {
		return "", fmt.Errorf("getting NodeMaintenance %s: %w", name, err)
	}

	return current.Status.LastError, nil
}

// nhcGVK and leaseTRListGVK identify the unstructured objects this spec reads: the
// NMO suite has no typed NHC or TestRemediation APIs.
var (
	nhcGVK = schema.GroupVersionKind{
		Group: nmoparams.NHCGroup, Version: nmoparams.NHCVersion, Kind: nmoparams.NHCKind,
	}
	nhcListGVK = schema.GroupVersionKind{
		Group: nmoparams.NHCGroup, Version: nmoparams.NHCVersion, Kind: nmoparams.NHCKind + "List",
	}
	leaseTRListGVK = schema.GroupVersionKind{
		Group: nmoparams.TestRemediationGroup, Version: nmoparams.TestRemediationVersion, Kind: "TestRemediationList",
	}
)

// isNHCCRDInstalled reports whether NHC is installed by checking for its CRD. It
// fails closed on unexpected errors: an API failure must not be mistaken for "NHC
// absent" and silently skip the spec.
func isNHCCRDInstalled(ctx context.Context) bool {
	GinkgoHelper()
	crd := &apiextensionsv1.CustomResourceDefinition{}
	err := APIClient.Get(ctx, client.ObjectKey{Name: nmoparams.NHCCRDName}, crd)
	if err == nil {
		return true
	}

	if k8serrors.IsNotFound(err) {
		return false
	}

	Fail(fmt.Sprintf("checking NHC CRD %s: %v", nmoparams.NHCCRDName, err))

	return false
}

// deleteAllNHCs deletes every NodeHealthCheck CR in the cluster and waits until each
// is gone, mirroring the Python setup_env_for_nhc_tests: any live NHC selecting
// workers would compete for the node lease once NMO or NHC takes it. Deletion is a
// precondition of the spec, not cleanup: a CR that survives the best-effort delete
// fails the setup instead of silently competing for the lease mid-test.
func deleteAllNHCs(ctx context.Context) {
	GinkgoHelper()
	nhcList := &unstructured.UnstructuredList{}
	nhcList.SetGroupVersionKind(nhcListGVK)
	Expect(APIClient.List(ctx, nhcList)).To(Succeed(), "Failed to list NodeHealthCheck CRs")
	if len(nhcList.Items) == 0 {
		GinkgoWriter.Printf("No NodeHealthCheck CRs present\n")

		return
	}

	for i := range nhcList.Items {
		name := nhcList.Items[i].GetName()
		By(fmt.Sprintf("Deleting NodeHealthCheck CR %s", name))
		deleteObjectBestEffort(ctx, &nhcList.Items[i], "NodeHealthCheck "+name)
	}

	remaining := &unstructured.UnstructuredList{}
	remaining.SetGroupVersionKind(nhcListGVK)
	Expect(APIClient.List(ctx, remaining)).To(Succeed(), "Failed to re-list NodeHealthCheck CRs")
	Expect(remaining.Items).To(BeEmpty(),
		"Every NodeHealthCheck CR must be deleted before the lease interop test starts; "+
			"a survivor would compete for the node lease: %s", unstructuredNames(remaining))
}

// unstructuredNames renders the names of the objects in an unstructured list, for
// failure messages.
func unstructuredNames(list *unstructured.UnstructuredList) string {
	names := make([]string, 0, len(list.Items))
	for i := range list.Items {
		names = append(names, list.Items[i].GetName())
	}

	return strings.Join(names, ", ")
}

// selectLeaseTargetWorker returns the name of a random Ready, schedulable,
// non-control-plane worker node, excluding the node hosting the NMO controller pod
// and the nodes hosting the SSH bastion. The maintenance drain evicts everything from
// the target -- including the NMO controller, which would then reschedule under a new
// name, and on AWS the ssh-bastion pod that recovery SSH depends on. The Python
// reference picked any worker-label node without these filters.
func selectLeaseTargetWorker(ctx context.Context) string {
	GinkgoHelper()
	By("Selecting a worker node that hosts neither the NMO controller pod nor the SSH bastion")
	_, nmoPodNodeName := nmoControllerPod()
	bastionNodes, err := helpers.SSHBastionNodes(ctx, APIClient)
	Expect(err).ToNot(HaveOccurred(), "Failed to list SSH bastion nodes")
	excluded := append([]string{nmoPodNodeName}, bastionNodes...)
	eligible, err := listSchedulableWorkers(ctx)
	Expect(err).ToNot(HaveOccurred(), "Failed to list schedulable worker nodes")
	candidates := make([]corev1.Node, 0, len(eligible))
	for _, node := range eligible {
		if !slices.Contains(excluded, node.Name) {
			candidates = append(candidates, node)
		}
	}

	if len(candidates) < nmoparams.NHCLeaseMinWorkers {
		Skip(fmt.Sprintf(
			"The NHC lease interop test requires at least %d schedulable non-control-plane "+
				"worker nodes excluding %v (the NMO controller and SSH bastion nodes), found %d",
			nmoparams.NHCLeaseMinWorkers, excluded, len(candidates)))
	}

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })

	return candidates[rand.Intn(len(candidates))].Name
}

// createLeaseNHC creates the test's NodeHealthCheck CR selecting the given node-role
// label and waits until it is Enabled, proving NHC observes the selected nodes as
// healthy before the disruption starts.
func createLeaseNHC(ctx context.Context, selectorKey string) {
	GinkgoHelper()
	By(fmt.Sprintf("Creating NodeHealthCheck CR %s selecting %s and pointing at the TestRemediation template",
		nmoparams.NHCLeaseCRName, selectorKey))
	Expect(APIClient.Create(ctx, buildLeaseNHC(nmoparams.NHCLeaseCRName, selectorKey))).To(Succeed(),
		"Failed to create NodeHealthCheck CR %s", nmoparams.NHCLeaseCRName)

	By("Waiting for NHC to become Enabled before the disruption")
	waitForNHCPhaseValue(ctx, nmoparams.NHCLeaseCRName, nmoparams.NHCPhaseEnabled, nmoparams.NHCEnabledTimeout)
}

// buildLeaseNHC builds the NodeHealthCheck CR for the lease interop tests: a selector
// on the given node-role label, minHealthy 30%, 30s unhealthy conditions and the
// TestRemediation dummy template. It mirrors the Python reference's
// nhc-node-lease-test CR (node-health-checks.yaml with the remediationTemplate
// overridden to the test fixture and the selector key swapped per variant) and the
// NHC suite's buildNHCWithTestRemediation.
func buildLeaseNHC(name, selectorKey string) *unstructured.Unstructured {
	nhc := &unstructured.Unstructured{}
	nhc.SetGroupVersionKind(nhcGVK)
	nhc.SetName(name)
	nhc.Object["spec"] = map[string]interface{}{
		"minHealthy": nmoparams.NHCMinHealthy,
		"remediationTemplate": map[string]interface{}{
			"apiVersion": nmoparams.TestRemediationGroup + "/" + nmoparams.TestRemediationVersion,
			"kind":       "TestRemediationTemplate",
			"name":       nmoparams.TestRemediationTemplateName,
		},
		"selector": map[string]interface{}{
			"matchExpressions": []interface{}{
				map[string]interface{}{
					"key": selectorKey, "operator": "Exists",
				},
			},
		},
		"unhealthyConditions": []interface{}{
			map[string]interface{}{
				"type": "Ready", "status": "False", "duration": nmoparams.NHCUnhealthyDuration,
			},
			map[string]interface{}{
				"type": "Ready", "status": "Unknown", "duration": nmoparams.NHCUnhealthyDuration,
			},
		},
	}

	return nhc
}

// nodeLeaseName returns the name of a node's lease in medik8s-leases.
func nodeLeaseName(nodeName string) string {
	return "node-" + nodeName
}

// errNoNHCPhase marks a NodeHealthCheck CR that exists without a status.phase yet --
// the controller has not reconciled since creation. waitForNHCPhaseValue retries it
// instead of failing the wait on the first poll.
var errNoNHCPhase = errors.New("NodeHealthCheck has no status.phase")

// getNHCPhaseValue reads the current status.phase of the named NodeHealthCheck CR,
// fetching it fresh on every call.
func getNHCPhaseValue(ctx context.Context, name string) (string, error) {
	nhc := &unstructured.Unstructured{}
	nhc.SetGroupVersionKind(nhcGVK)
	if err := APIClient.Get(ctx, client.ObjectKey{Name: name}, nhc); err != nil {
		return "", fmt.Errorf("getting NodeHealthCheck %s: %w", name, err)
	}

	phase, found, err := unstructured.NestedString(nhc.Object, "status", "phase")
	if err != nil {
		return "", fmt.Errorf("reading status.phase of NodeHealthCheck %s: %w", name, err)
	}

	if !found {
		return "", fmt.Errorf("%w: %s", errNoNHCPhase, name)
	}

	return phase, nil
}

// waitForNHCPhaseValue blocks until the named NodeHealthCheck reaches the expected
// phase. A CR that exists without status.phase yet -- the controller has not
// reconciled since creation -- keeps being retried instead of failing the wait on its
// first poll, matching the NHC suite's waitForNHCPhase.
func waitForNHCPhaseValue(ctx context.Context, name, expectedPhase string, timeout time.Duration) {
	GinkgoHelper()
	Eventually(func() (string, error) {
		phase, err := getNHCPhaseValue(ctx, name)
		if errors.Is(err, errNoNHCPhase) {
			return "", nil
		}

		return phase, err
	}, timeout, nmoparams.DefaultPollInterval).Should(Equal(expectedPhase),
		"NodeHealthCheck %s did not reach phase %s", name, expectedPhase)
}

// waitForNHCLeaseHolder waits until the node's lease is held by the NHC CR. The
// holder identity is matched exactly: the format NodeHealthCheck-<CR name> was
// confirmed by the worker variant's live run, so a partial match could only hide a
// malformed identity. A lease that does not exist yet is retried: NHC creates it as
// remediation starts, which can lag the Remediating phase.
func waitForNHCLeaseHolder(ctx context.Context, nodeName, nhcName string) {
	GinkgoHelper()
	expected := nmoparams.NHCLeaseHolderPrefix + nhcName
	Eventually(func() (string, error) {
		lease := &coordinationv1.Lease{}
		if err := APIClient.Get(ctx, client.ObjectKey{
			Namespace: nmoparams.LeaseNamespace,
			Name:      nodeLeaseName(nodeName),
		}, lease); err != nil {
			if k8serrors.IsNotFound(err) {
				return "", nil
			}

			return "", fmt.Errorf("getting lease %s/%s: %w",
				nmoparams.LeaseNamespace, nodeLeaseName(nodeName), err)
		}

		if lease.Spec.HolderIdentity == nil {
			return "", nil
		}

		GinkgoWriter.Printf("Lease %s holder identity: %q\n", nodeLeaseName(nodeName), *lease.Spec.HolderIdentity)

		return *lease.Spec.HolderIdentity, nil
	}, nmoparams.LeaseTimeout, nmoparams.DefaultPollInterval).Should(Equal(expected),
		"Node %s lease should be held by NHC %s while remediation is in progress", nodeName, nhcName)
}

// recoverLeaseTestNode restores the cluster after the lease interop scenario. The
// NodeMaintenance CR is deleted first: NMO's stopMaintenance uncordons and untaints
// through the API and needs no running kubelet, and deleting it first closes the window
// in which the NHC CR's deletion could release the lease and let the still-existing
// blocked maintenance start draining a node whose kubelet is stopped. The NHC CR
// follows, then kubelet is restarted over SSH only when the node is actually NotReady,
// and finally the node is waited back to Ready, uncordoned and untainted. Every step
// is best-effort: a failure logs a warning and the remaining steps still run, so one
// failing step can never leave a worker NotReady for the rest of the suite.
func recoverLeaseTestNode(nodeName, nmName, nhcName string) {
	cleanupCtx := context.Background()

	By(fmt.Sprintf("Cleanup: deleting NodeMaintenance CR %s if it still exists", nmName))
	deleteNMBestEffort(cleanupCtx, nmName)

	By(fmt.Sprintf("Cleanup: deleting NodeHealthCheck CR %s if it still exists", nhcName))
	nhc := &unstructured.Unstructured{}
	nhc.SetGroupVersionKind(nhcGVK)
	nhc.SetName(nhcName)
	deleteObjectBestEffort(cleanupCtx, nhc, "NodeHealthCheck "+nhcName)

	By(fmt.Sprintf("Cleanup: starting kubelet on node %s if it is NotReady", nodeName))
	restartKubeletIfNotReadyBestEffort(cleanupCtx, nodeName, "lease-interop-kubelet-restart-failed")

	By(fmt.Sprintf("Cleanup: waiting for node %s to become Ready, uncordoned and untainted", nodeName))
	waitForNodeRecoveryBestEffort(cleanupCtx, nodeName)
}

// setupLeaseTestRemediation creates the TestRemediation dummy-remediator fixture the
// NHC CR points at: the two cluster-scoped CRDs, the TestRemediationTemplate CR, and
// the RBAC that lets the NHC controller manage TestRemediation CRs. It mirrors
// setupTestRemediationResources from the NHC suite (nhc_helpers.go), which is
// package-private there; the constant values mirror nhcparams.
func setupLeaseTestRemediation(ctx context.Context) {
	GinkgoHelper()
	By("Creating TestRemediationTemplate CRD")
	trtCRD := buildLeaseTestCRD(nmoparams.TestRemediationTemplateCRDName,
		"TestRemediationTemplate", "testremediationtemplates", "testremediationtemplate", "trt")
	createLeaseFixtureObject(ctx, trtCRD, "TestRemediationTemplate CRD")

	By("Creating TestRemediation CRD")
	trCRD := buildLeaseTestCRD(nmoparams.TestRemediationCRDName,
		"TestRemediation", "testremediations", "testremediation", "tr")
	createLeaseFixtureObject(ctx, trCRD, "TestRemediation CRD")

	By("Waiting for both CRDs to become Established")
	waitForLeaseCRDEstablished(ctx, nmoparams.TestRemediationTemplateCRDName)
	waitForLeaseCRDEstablished(ctx, nmoparams.TestRemediationCRDName)

	By("Creating TestRemediationTemplate CR")
	trtCR := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": nmoparams.TestRemediationGroup + "/" + nmoparams.TestRemediationVersion,
			"kind":       "TestRemediationTemplate",
			"metadata": map[string]interface{}{
				"name": nmoparams.TestRemediationTemplateName,
			},
			"spec": map[string]interface{}{
				"template": map[string]interface{}{
					"spec": map[string]interface{}{
						"strategy": map[string]interface{}{
							"retryLimit": nmoparams.TestRemediationRetryLimit,
							"timeout":    nmoparams.TestRemediationStrategyTimeout,
							"type":       nmoparams.TestRemediationStrategyType,
						},
					},
				},
			},
		},
	}
	createLeaseFixtureObject(ctx, trtCR, "TestRemediationTemplate CR")

	By("Creating RBAC for the NHC controller to manage TestRemediation CRs")
	clusterRole := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: nmoparams.TestRemediationClusterRoleName},
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{nmoparams.TestRemediationGroup},
			Resources: []string{"testremediations", "testremediations/status", "testremediationtemplates"},
			Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		}},
	}
	createLeaseFixtureObject(ctx, clusterRole, "ClusterRole")
	clusterRoleBinding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: nmoparams.TestRemediationClusterRoleBindingName},
		Subjects: []rbacv1.Subject{{
			Kind:      "ServiceAccount",
			Name:      nmoparams.NHCControllerServiceAccount,
			Namespace: medik8sparams.OperatorNs,
		}},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "ClusterRole",
			Name:     nmoparams.TestRemediationClusterRoleName,
		},
	}
	createLeaseFixtureObject(ctx, clusterRoleBinding, "ClusterRoleBinding")
}

// createLeaseFixtureObject creates a TestRemediation fixture object, waiting out a
// namesake stuck in deletion first: an interrupted previous run can leave an object
// with a DeletionTimestamp, and tolerating AlreadyExists alone would keep using an
// object that is on its way out and never becomes usable.
func createLeaseFixtureObject(ctx context.Context, obj client.Object, description string) {
	GinkgoHelper()
	probe, ok := obj.DeepCopyObject().(client.Object)
	if !ok {
		Fail(fmt.Sprintf("cannot probe %s: not a client.Object", description))
	}

	Eventually(func() (bool, error) {
		err := APIClient.Get(ctx, client.ObjectKeyFromObject(obj), probe)
		if k8serrors.IsNotFound(err) {
			return true, nil
		}

		if err != nil {
			return false, fmt.Errorf("getting %s: %w", description, err)
		}

		if !probe.GetDeletionTimestamp().IsZero() {
			GinkgoWriter.Printf("%s %s is still deleting, waiting\n", description, probe.GetName())

			return false, nil
		}

		return true, nil
	}, nmoparams.TestRemediationFixtureDeletionTimeout, nmoparams.DefaultPollInterval).Should(BeTrue(),
		"%s %s stuck in deletion from a previous run", description, obj.GetName())

	if err := APIClient.Create(ctx, obj); err != nil && !k8serrors.IsAlreadyExists(err) {
		Fail(fmt.Sprintf("Failed to create %s: %v", description, err))
	}
}

// buildLeaseTestCRD creates a cluster-scoped CRD with spec/status preserve-unknown
// schema, the shape the NHC suite uses for the TestRemediation dummy CRDs.
func buildLeaseTestCRD(
	name, kind, plural, singular, shortName string,
) *apiextensionsv1.CustomResourceDefinition {
	return &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: nmoparams.TestRemediationGroup,
			Scope: apiextensionsv1.ClusterScoped,
			Names: apiextensionsv1.CustomResourceDefinitionNames{
				Kind:       kind,
				Plural:     plural,
				Singular:   singular,
				ShortNames: []string{shortName},
			},
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
				Name:    nmoparams.TestRemediationVersion,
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

// waitForLeaseCRDEstablished blocks until the CRD reports its Established condition.
func waitForLeaseCRDEstablished(ctx context.Context, crdName string) {
	GinkgoHelper()
	Eventually(func() (bool, error) {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := APIClient.Get(ctx, client.ObjectKey{Name: crdName}, crd); err != nil {
			return false, fmt.Errorf("getting CRD %s: %w", crdName, err)
		}

		for i := range crd.Status.Conditions {
			if crd.Status.Conditions[i].Type == apiextensionsv1.Established {
				return crd.Status.Conditions[i].Status == apiextensionsv1.ConditionTrue, nil
			}
		}

		return false, nil
	}, nmoparams.TestRemediationCRDEstablishedTimeout, nmoparams.DefaultPollInterval).Should(BeTrue(),
		"CRD %s did not become Established", crdName)
}

// preCleanLeaseTestRemediationCRs deletes TestRemediation CRs left behind by a
// previous interrupted run. A stale CR for the target node could interfere with the
// fresh remediation this spec starts.
func preCleanLeaseTestRemediationCRs(ctx context.Context) {
	GinkgoHelper()
	trList := &unstructured.UnstructuredList{}
	trList.SetGroupVersionKind(leaseTRListGVK)
	Expect(APIClient.List(ctx, trList)).To(Succeed(), "Failed to list TestRemediation CRs")
	for i := range trList.Items {
		name := trList.Items[i].GetName()
		By(fmt.Sprintf("Deleting leftover TestRemediation CR %s", name))
		deleteObjectBestEffort(ctx, &trList.Items[i], "TestRemediation "+name)
	}
}

// cleanupLeaseTestRemediation removes the TestRemediation fixture: the template CR,
// the RBAC and both CRDs, whose deletion garbage-collects any TestRemediation CRs
// left behind. CRs and RBAC go first, while the CRDs still exist. Every step is
// cleanup-safe and mirrors cleanupTestRemediationResources from the NHC suite.
func cleanupLeaseTestRemediation(ctx context.Context) {
	trtCR := newLeaseUnstructured("TestRemediationTemplate", nmoparams.TestRemediationTemplateName)
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: nmoparams.TestRemediationClusterRoleBindingName},
	}
	clusterRole := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: nmoparams.TestRemediationClusterRoleName},
	}
	trCRD := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: nmoparams.TestRemediationCRDName},
	}
	trtCRD := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: nmoparams.TestRemediationTemplateCRDName},
	}
	deleteLeaseFixtureObject(ctx, trtCR, "TestRemediationTemplate CR")
	deleteLeaseFixtureObject(ctx, crb, "ClusterRoleBinding "+nmoparams.TestRemediationClusterRoleBindingName)
	deleteLeaseFixtureObject(ctx, clusterRole, "ClusterRole "+nmoparams.TestRemediationClusterRoleName)
	deleteLeaseFixtureObject(ctx, trCRD, "TestRemediation CRD")
	deleteLeaseFixtureObject(ctx, trtCRD, "TestRemediationTemplate CRD")
}

// newLeaseUnstructured builds a minimal cluster-scoped unstructured TestRemediation
// object carrying only the GVK and name, enough for deletion.
func newLeaseUnstructured(kind, name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   nmoparams.TestRemediationGroup,
		Version: nmoparams.TestRemediationVersion,
		Kind:    kind,
	})
	obj.SetName(name)

	return obj
}

// deleteLeaseFixtureObject deletes the object and waits until it is gone, retrying
// through transient errors. Cleanup-safe: PollUntilContextTimeout with warning
// logging, never Fail. The budget covers CRD deletion, which waits on
// finalizer-driven CR garbage collection.
func deleteLeaseFixtureObject(ctx context.Context, obj client.Object, description string) {
	waitErr := wait.PollUntilContextTimeout(
		ctx, nmoparams.DefaultPollInterval, nmoparams.TestRemediationFixtureDeletionTimeout, true,
		func(ctx context.Context) (bool, error) {
			if err := APIClient.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
				if k8serrors.IsNotFound(err) {
					return true, nil
				}

				GinkgoWriter.Printf("WARNING: getting %s during deletion failed, retrying: %v\n",
					description, err)

				return false, nil
			}

			if delErr := APIClient.Delete(ctx, obj); delErr != nil && !k8serrors.IsNotFound(delErr) {
				GinkgoWriter.Printf("WARNING: deleting %s failed, retrying: %v\n", description, delErr)

				return false, nil
			}

			return false, nil
		})
	if waitErr != nil {
		GinkgoWriter.Printf("WARNING: %s not fully deleted within %s: %v\n",
			description, nmoparams.TestRemediationFixtureDeletionTimeout, waitErr)
	}
}
