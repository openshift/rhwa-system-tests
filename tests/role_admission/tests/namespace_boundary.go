package tests

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/role_admission/internal/roleadmissionparams"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var _ = Describe("Workload Availability Security - Trusted Namespace Boundary",
	Serial,
	Ordered,
	ContinueOnFailure,
	Label(
		labels.OperatorFAR,
		labels.OperatorSNR,
		labels.OperatorSBR,
		labels.OperatorMDR,
		labels.OperatorInterop,
	),
	func() {
		ctx := context.Background()

		BeforeAll(func() {
			for _, operator := range boundaryOperators() {
				By(fmt.Sprintf("Verifying the %s controller-manager deployment is ready", operator.name))

				operatorDeployment, err := deployment.Pull(
					APIClient, operator.deploymentName, medik8sparams.OperatorNs)
				Expect(err).ToNot(HaveOccurred(),
					"Failed to get the %s deployment; the boundary specs require "+
						"FAR, SNR, SBR and MDR to be installed", operator.name)
				Expect(operatorDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
					"%s deployment is not Ready", operator.name)
			}

			if roleadmissionparams.SkipSBR {
				// ROLE_ADMISSION_SKIP_SBR=true: SBR is omitted entirely,
				// so skip the sbr-agent / StorageBasedRemediationConfig
				// setup as well.
				GinkgoWriter.Printf(
					"SBR: omitted from the boundary specs (%s=true)\n",
					roleadmissionparams.SkipSBREnvVar)

				return
			}

			// SBR's StorageBasedRemediation reconciler runs in the sbr-agent
			// DaemonSet, not in its controller-manager, and that DaemonSet
			// exists only while a StorageBasedRemediationConfig CR does. The
			// deployment check above proves the operator is up; this proves
			// the remediation controller it is supposed to test is too --
			// creating the default StorageBasedRemediationConfig (deleted in
			// cleanup) when the cluster has none.
			By("Ensuring the sbr-agent DaemonSet pods are Running " +
				"(the SBR remediation controller runs there, not in the controller-manager)")

			ensureSBRAgentRunning(ctx)
		})

		It("Verify the FAR, SNR, SBR and MDR controllers ignore remediation CRs "+
			"created outside the trusted namespaces for a node that does not exist",
			reportxml.ID("2453"),
			Label(
				labels.TierResiliency,
				labels.DisruptionNonDestructive,
				labels.PlatformAny,
				labels.FrequencyNightly,
				labels.ComponentController,
			),
			func() {
				By("Verifying the fake target node name does not belong to a real cluster node")

				node := &corev1.Node{}
				nodeErr := APIClient.Get(ctx, client.ObjectKey{Name: roleadmissionparams.TestNodeName}, node)
				Expect(k8serrors.IsNotFound(nodeErr)).To(BeTrue(),
					"Node %q must not exist in the cluster; otherwise the boundary test could remediate it",
					roleadmissionparams.TestNodeName)

				By("Creating a foreign namespace for the controller boundary test")

				namespace := createBoundaryNamespace(ctx)
				DeferCleanup(func() {
					Expect(deleteBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				// Cycle through each operator one at a time: create its
				// remediation CR in the foreign namespace and prove the
				// controller ignores it.
				for _, operator := range boundaryOperators() {
					exerciseOperatorBoundary(ctx, operator, roleadmissionparams.TestNodeName, namespace, nil)
				}
			})

		It("Verify the FAR, SNR, SBR and MDR controllers ignore foreign-namespace "+
			"remediation CRs named after a real node",
			reportxml.ID("2453"),
			Label(
				labels.TierResiliency,
				labels.DisruptionDestructive,
				labels.PlatformAny,
				labels.FrequencyNightly,
				labels.ComponentController,
			),
			func() {
				// A regressed build honors the foreign CRs and remediates the
				// real target they name, so this spec requires enough Ready
				// masters to survive the resulting reboot or Machine deletion.
				By("Verifying at least 3 Ready master nodes for etcd quorum safety")

				masterCount, err := countReadyMasterNodes(ctx, APIClient)
				Expect(err).ToNot(HaveOccurred())
				Expect(masterCount).To(BeNumerically(">=", roleadmissionparams.MinReadyMasterNodes),
					"This destructive spec can remediate its target on a regressed build; "+
						"it requires at least %d Ready masters for etcd quorum",
					roleadmissionparams.MinReadyMasterNodes)

				By("Selecting the real target node the foreign CRs will name")

				targetNode, err := selectMasterNode(ctx, APIClient)
				Expect(err).ToNot(HaveOccurred(), "Failed to select a target node")
				targetNodeName := targetNode.Name
				GinkgoWriter.Printf("Namespace boundary target node: %s\n", targetNodeName)

				By("Recording the target node boot ID and creation timestamp")

				oldBootID, err := helpers.GetNodeBootIDFromAPI(ctx, APIClient, targetNodeName)
				Expect(err).ToNot(HaveOccurred(),
					"Must read boot ID from target node %s", targetNodeName)
				GinkgoWriter.Printf("Pre-test target boot ID: %s\n", oldBootID)
				baseline := &nodeBaseline{
					name:              targetNodeName,
					bootID:            oldBootID,
					creationTimestamp: targetNode.CreationTimestamp,
				}

				By("Pre-cleaning any stale remediation CRs for the target node")

				for _, operator := range boundaryOperators() {
					deleteBoundaryCR(ctx, operator, targetNodeName, medik8sparams.OperatorNs)
				}

				By("Creating a foreign namespace for the controller boundary test")

				namespace := createBoundaryNamespace(ctx)
				DeferCleanup(func() {
					Expect(deleteBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				// DeferCleanup is LIFO, so the cleanups registered here run
				// after the per-operator cleanups registered inside the loop
				// below: the node-recovery safety net and the cluster
				// snapshot see the cluster only once every foreign CR is gone.
				DeferCleanup(func() {
					By("DeferCleanup: waiting for the target node to be Ready")

					if readyErr := helpers.WaitForNodeReady(
						ctx, APIClient, targetNodeName,
						roleadmissionparams.DefaultPollInterval, roleadmissionparams.NodeReadyTimeout,
						GinkgoWriter.Printf,
					); readyErr != nil {
						GinkgoWriter.Printf("WARNING: target %s did not become Ready within %s: %v\n",
							targetNodeName, roleadmissionparams.NodeReadyTimeout, readyErr)
						AddReportEntry("safety-net-recovery-failed",
							fmt.Sprintf("node %s did not recover: %v", targetNodeName, readyErr))
					}
				})
				DeferCleanup(func() {
					By("DeferCleanup: taking an snr-watch.sh cluster snapshot")
					printSNRWatchSnapshot(ctx)
				})

				// Cycle through each operator one at a time, watching the
				// real target node for the whole observation window of each.
				for _, operator := range boundaryOperators() {
					exerciseOperatorBoundary(ctx, operator, targetNodeName, namespace, baseline)
				}

				By("Confirming the real target node was never remediated")

				Expect(baseline.verifyNotRemediated(ctx)).To(Succeed(),
					"A foreign-namespace remediation CR must never remediate node %s", targetNodeName)
			})
	})

// exerciseOperatorBoundary creates one foreign-namespace remediation CR for
// the given operator, named after nodeName, and proves the controller-side
// trusted-namespace gate ignores it: the API server must accept the create
// (the operators deliberately deploy no trusted-namespace admission webhook;
// FAR's pre-existing spec-validation webhook is satisfied by the table's
// minimal spec), the controller must log the denial, and the CR must stay
// untouched -- no finalizer, no status conditions. When baseline is not nil,
// the real target node is verified untouched for the whole observation window
// too. Each CR's YAML and the controller's denial line are printed through
// GinkgoWriter, so a failed run's output (or
// -ginkgo.always-emit-ginkgo-writer) carries the evidence.
func exerciseOperatorBoundary(
	ctx context.Context, operator boundaryOperator, nodeName string,
	namespace *corev1.Namespace, baseline *nodeBaseline,
) {
	By(fmt.Sprintf("%s: creating %s %s/%s outside the trusted namespaces",
		operator.name, operator.kind, namespace.Name, nodeName))

	foreignCR := buildBoundaryCR(operator, nodeName, namespace.Name)
	createdTime := metav1.Now()
	Expect(APIClient.Create(ctx, foreignCR)).To(Succeed(),
		"Creating a %s outside the trusted namespaces must succeed: the remediation "+
			"operators deploy no trusted-namespace admission webhook (FAR's own "+
			"spec-validation webhook is satisfied by the table's minimal spec), so "+
			"the API server must accept the create",
		operator.kind)
	printBoundaryCRYaml(ctx, operator,
		fmt.Sprintf("%s: created foreign-namespace %s", operator.name, operator.kind),
		nodeName, namespace.Name)

	// DeferCleanup runs LIFO, so these are registered in reverse execution
	// order: the log dump and the CR dump run before the delete and capture
	// the evidence -- how the controller reacted, and the CR's final state.
	// That is what distinguishes an ignored CR (untouched, denial logged)
	// from one a regressed controller processed (finalizer, conditions).
	DeferCleanup(func() {
		By(fmt.Sprintf("DeferCleanup: deleting the foreign-namespace %s", operator.kind))
		deleteBoundaryCR(ctx, operator, nodeName, namespace.Name)
	})
	DeferCleanup(func() {
		By(fmt.Sprintf("DeferCleanup: dumping the live foreign-namespace %s", operator.kind))
		printBoundaryCRYaml(ctx, operator,
			fmt.Sprintf("%s: live foreign-namespace %s at teardown", operator.name, operator.kind),
			nodeName, namespace.Name)
	})
	DeferCleanup(func() {
		By(fmt.Sprintf("DeferCleanup: dumping the %s controller logs that mention the foreign CR", operator.name))
		printBoundaryControllerLogs(ctx, operator, &createdTime, nodeName)
	})

	// The trusted-namespace gate emits no Event and leaves no status on an
	// ignored CR: the denial log line is the only positive signal that the
	// controller saw the CR and refused it. The Consistently check below
	// proves the CR stays untouched; without the log wait a silent no-op
	// (wrong deploy, hung reconcile) would look the same as a correct ignore.
	By(fmt.Sprintf("%s: waiting for the controller to log the denial", operator.name))

	Eventually(func() error {
		return waitForBoundaryDenialLog(ctx, operator, &createdTime, nodeName, namespace.Name)
	}, roleadmissionparams.NamespaceBoundaryDenialLogTimeout, roleadmissionparams.DefaultPollInterval).Should(Succeed(),
		"The %s controller must log that it ignores the foreign-namespace %s", operator.name, operator.kind)

	By(fmt.Sprintf("%s: verifying the foreign %s is never processed", operator.name, operator.kind))

	Consistently(func() error {
		if err := verifyForeignCRIsIgnored(ctx, operator, nodeName, namespace.Name); err != nil {
			return err
		}

		if baseline != nil {
			return baseline.verifyNotRemediated(ctx)
		}

		return nil
	}, roleadmissionparams.NamespaceBoundaryObservationWindow, roleadmissionparams.DefaultPollInterval).Should(Succeed(),
		"The %s controller must never process a foreign-namespace %s", operator.name, operator.kind)
}
