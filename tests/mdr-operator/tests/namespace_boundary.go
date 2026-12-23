package tests

import (
	"context"
	"errors"
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"
	"sigs.k8s.io/yaml"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/mdr-operator/internal/mdrparams"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// All three specs are nondestructive by construction: MDR treats a
// MachineDeletionRemediation CR's name as the node it targets, and every CR
// they create targets the fake node mdrparams.MDRBoundaryFakeNodeName, which
// the specs first verify does not exist. On a fixed build the controller-side
// Gate ignores the foreign CR before any side effect; on a pre-fix build the
// controller processes it and can only reach the node-not-found error - and
// honored CRs deterministically reach the same terminal state - so no build,
// fixed or pre-fix, can ever look up or delete a Machine.
//
// MDR is the simplest of the boundary operators: it has no admission webhook
// (the controller-side Gate is the enforcement of record and the only
// enforcement layer) and no agent (the manager is the only component that
// reads CRs). The foreign-namespace CR is therefore created directly - no
// webhook bypass is needed - exactly as a tenant with namespace edit can on
// any cluster.
var _ = Describe("MDR Security - Namespace Boundary",
	Serial,
	Ordered,
	ContinueOnFailure,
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

			verifyMDRBoundaryBuild(mdrDeployment)

			By("Sweeping leaked namespace-boundary namespaces from previous runs")

			sweepMDRBoundaryNamespaces(ctx)
		})

		DescribeTable("Verify the MDR controller ignores a foreign-namespace MachineDeletionRemediation",
			reportxml.ID("2453"),
			Label(
				labels.TierResiliency,
				labels.DisruptionNonDestructive,
				labels.PlatformAny,
				labels.FrequencyNightly,
				labels.ComponentController,
				labels.StabilityCandidate,
			),
			func(namespacePrefix string) {
				By("Verifying the fake target node name does not belong to a real cluster node")

				expectMDRBoundaryNodeAbsent(ctx)

				By("Creating a foreign namespace")

				namespace := createMDRBoundaryNamespace(ctx, namespacePrefix)
				DeferCleanup(func() {
					Expect(deleteMDRBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Creating a foreign-namespace MachineDeletionRemediation for the fake node")

				// MDR has no admission webhook: nothing denies the create,
				// exactly like a tenant namespace on any cluster. The
				// controller-side Gate is the only enforcement layer.
				createdTime := metav1.Now()
				foreignCR := buildMDRBoundaryCR(mdrparams.MDRBoundaryFakeNodeName, namespace.Name)
				DeferCleanup(func() {
					By("DeferCleanup: deleting the foreign-namespace MachineDeletionRemediation")
					cleanupMDRBoundaryCR(ctx, foreignCR)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the live foreign-namespace MachineDeletionRemediation")
					printMDRCRYaml(ctx,
						"Live foreign-namespace MachineDeletionRemediation at teardown",
						mdrparams.MDRBoundaryFakeNodeName, namespace.Name)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the MDR controller-manager log lines that mention the foreign CR")
					printMDRManagerLogs(ctx, &createdTime, mdrparams.MDRBoundaryFakeNodeName)
				})
				Expect(APIClient.Create(ctx, foreignCR)).To(Succeed(),
					"Failed to create the foreign-namespace MachineDeletionRemediation")

				By("Waiting for the controller to report that the foreign CR is ignored")

				// Invariant violations are terminal: status conditions on the
				// CR mean a pre-fix controller processed it, and retrying the
				// wait could let a later poll pass after the CR state
				// changed. Transient read failures carry no information
				// about the CR's state and are returned for a retry instead.
				Eventually(func() error {
					liveCR, getErr := getMDRBoundaryCR(
						ctx, mdrparams.MDRBoundaryFakeNodeName, namespace.Name)
					if getErr != nil {
						return getErr
					}
					if err := assertMDRBoundaryCRUntouched(liveCR); err != nil {
						if errors.Is(err, errMDRBoundaryViolated) {
							return StopTrying(
								"A pre-fix build processed the foreign-namespace MachineDeletionRemediation").Wrap(err)
						}

						return err
					}

					found, err := hasMDRBoundaryEvent(ctx, foreignCR)
					if err != nil {
						return err
					}
					if found {
						return nil
					}

					return fmt.Errorf(
						"waiting for %s warning event on MachineDeletionRemediation %s/%s",
						mdrparams.IgnoredUntrustedNamespaceReason, namespace.Name, mdrparams.MDRBoundaryFakeNodeName)
				}, mdrparams.NamespaceBoundaryEventTimeout, mdrparams.DefaultPollInterval).Should(Succeed(),
					"The MDR controller must positively acknowledge that it ignores a foreign-namespace CR")

				By("Verifying the foreign CR is never processed")

				Consistently(func() error {
					return verifyForeignMDRIsIgnored(
						ctx, mdrparams.MDRBoundaryFakeNodeName, namespace.Name)
				}, mdrparams.NamespaceBoundaryObservationWindow, mdrparams.DefaultPollInterval).Should(Succeed(),
					"A foreign-namespace MachineDeletionRemediation must never be processed")
			},
			Entry("in a tenant namespace", mdrparams.ForeignNamespacePrefix),
			Entry("in an untrusted openshift-* namespace", mdrparams.ForeignOpenShiftNamespacePrefix),
		)
		It("Verify the MDR controller honors a MachineDeletionRemediation in a trusted platform prefix namespace",
			reportxml.ID("2453"),
			Label(
				labels.TierResiliency,
				labels.DisruptionNonDestructive,
				labels.PlatformAny,
				labels.FrequencyNightly,
				labels.ComponentController,
				labels.StabilityCandidate,
			),
			func() {
				By("Verifying the fake target node name does not belong to a real cluster node")

				expectMDRBoundaryNodeAbsent(ctx)

				By("Creating a namespace that matches the trusted openshift-workload-availability prefix")

				namespace := createMDRBoundaryNamespace(ctx, mdrparams.WAOPrefixedNamespacePrefix)
				DeferCleanup(func() {
					Expect(deleteMDRBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Creating a prefix-trusted MachineDeletionRemediation for the fake node")

				createdTime := metav1.Now()
				honoredCR := buildMDRBoundaryCR(mdrparams.MDRBoundaryFakeNodeName, namespace.Name)
				DeferCleanup(func() {
					By("DeferCleanup: deleting the prefix-trusted MachineDeletionRemediation")
					cleanupMDRBoundaryCR(ctx, honoredCR)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the live prefix-trusted MachineDeletionRemediation")
					printMDRCRYaml(ctx,
						"Live prefix-trusted MachineDeletionRemediation at teardown",
						mdrparams.MDRBoundaryFakeNodeName, namespace.Name)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the MDR controller-manager log lines that mention the trusted CR")
					printMDRManagerLogs(ctx, &createdTime, mdrparams.MDRBoundaryFakeNodeName)
				})
				Expect(APIClient.Create(ctx, honoredCR)).To(Succeed(),
					"Failed to create the prefix-trusted MachineDeletionRemediation")

				By("Waiting for the controller to process the CR through to the node lookup")

				// The Gate passed the CR to the reconciler. With the fake
				// node the remediation deterministically ends at the
				// node-not-found terminal state on every cluster - the
				// Machine lookup is never reached - so the conditions prove
				// the CR was honored rather than ignored.
				Eventually(func() error {
					return verifyMDRBoundaryHonored(
						ctx, mdrparams.MDRBoundaryFakeNodeName, namespace.Name)
				}, medik8sparams.DefaultTimeout, mdrparams.DefaultPollInterval).Should(Succeed(),
					"A prefix-trusted MachineDeletionRemediation must be processed like the operator namespace")

				By("Verifying no boundary event is emitted for the trusted CR")

				Consistently(func() error {
					return verifyNoMDRBoundaryEvent(ctx, honoredCR)
				}, mdrparams.NamespaceBoundaryNoEventWindow, mdrparams.DefaultPollInterval).Should(Succeed(),
					"A trusted-namespace MachineDeletionRemediation must not emit a boundary event")
			})

		It("Verify the MDR controller honors a MachineDeletionRemediation in openshift-machine-api",
			reportxml.ID("2453"),
			Label(
				labels.TierResiliency,
				labels.DisruptionNonDestructive,
				labels.PlatformAny,
				labels.FrequencyNightly,
				labels.ComponentController,
				labels.StabilityCandidate,
			),
			func() {
				By("Verifying the fake target node name does not belong to a real cluster node")

				expectMDRBoundaryNodeAbsent(ctx)

				By("Ensuring the openshift-machine-api namespace exists")

				// MachineHealthCheck creates MDR CRs in openshift-machine-api,
				// so the boundary trusts it like a platform namespace. On
				// real clusters it already exists; creating it when missing
				// keeps the spec runnable on clusters without the machine
				// API operator. It is never deleted: it is a platform
				// namespace.
				ensureMDRBoundaryNamespace(ctx, mdrparams.MachineAPINamespace)

				By("Removing a stale fixture CR from a previous hard-killed run")

				// The machine-api spec uses a fixed namespace and CR name, so
				// a run that dies between Create and DeferCleanup leaves the
				// fixture behind - the sweep only covers generated
				// namespaces. Delete a leftover so this run starts clean; the
				// platform namespace itself is kept.
				recoverMDRBoundaryFixture(ctx,
					mdrparams.MDRBoundaryFakeNodeName, mdrparams.MachineAPINamespace)

				By("Creating a MachineDeletionRemediation for the fake node in openshift-machine-api")

				createdTime := metav1.Now()
				honoredCR := buildMDRBoundaryCR(
					mdrparams.MDRBoundaryFakeNodeName, mdrparams.MachineAPINamespace)
				DeferCleanup(func() {
					By("DeferCleanup: deleting the machine-api MachineDeletionRemediation")
					cleanupMDRBoundaryCR(ctx, honoredCR)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the live machine-api MachineDeletionRemediation")
					printMDRCRYaml(ctx,
						"Live machine-api MachineDeletionRemediation at teardown",
						mdrparams.MDRBoundaryFakeNodeName, mdrparams.MachineAPINamespace)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the MDR controller-manager log lines that mention the machine-api CR")
					printMDRManagerLogs(ctx, &createdTime, mdrparams.MDRBoundaryFakeNodeName)
				})
				Expect(APIClient.Create(ctx, honoredCR)).To(Succeed(),
					"Failed to create the machine-api MachineDeletionRemediation")

				By("Waiting for the controller to process the CR through to the node lookup")

				Eventually(func() error {
					return verifyMDRBoundaryHonored(
						ctx, mdrparams.MDRBoundaryFakeNodeName, mdrparams.MachineAPINamespace)
				}, medik8sparams.DefaultTimeout, mdrparams.DefaultPollInterval).Should(Succeed(),
					"An openshift-machine-api MachineDeletionRemediation must be processed like the operator namespace")

				By("Verifying no boundary event is emitted for the trusted CR")

				Consistently(func() error {
					return verifyNoMDRBoundaryEvent(ctx, honoredCR)
				}, mdrparams.NamespaceBoundaryNoEventWindow, mdrparams.DefaultPollInterval).Should(Succeed(),
					"An openshift-machine-api MachineDeletionRemediation must not emit a boundary event")
			})
	})

// expectMDRBoundaryNodeAbsent proves the fake node name does not belong to a
// real cluster node, which is what makes every boundary spec nondestructive:
// MDR resolves the remediation target from the CR's name, so an honored CR
// would otherwise drive a real Machine lookup and deletion.
func expectMDRBoundaryNodeAbsent(ctx context.Context) {
	node := &corev1.Node{}
	nodeErr := APIClient.Get(ctx, client.ObjectKey{Name: mdrparams.MDRBoundaryFakeNodeName}, node)
	Expect(k8serrors.IsNotFound(nodeErr)).To(BeTrue(),
		"Node %q must not exist in the cluster; otherwise the boundary specs could delete its Machine",
		mdrparams.MDRBoundaryFakeNodeName)
}

// verifyMDRBoundaryBuild fails fast when the cluster runs an MDR build that
// predates the trusted-namespace boundary
// (medik8s/machine-deletion-remediation#233). A pre-boundary build passes the
// Ready check above and then fails the specs with confusing timeouts: it has
// no Gate to emit IgnoredUntrustedNamespace and processes every CR in every
// namespace. The deployment-level marker separates the builds cheaply,
// without depending on image tags or log access: only boundary builds give
// the controller-manager the DEPLOYMENT_NAMESPACE env (the boundary resolves
// it as its only trust source and fails closed without it; a pre-boundary
// binary does not even look at it).
func verifyMDRBoundaryBuild(mdrDeployment *deployment.Builder) {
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
			"has no %s env. Deploy medik8s/machine-deletion-remediation#233 (expected head 7458dc70), "+
			"not an upstream main snapshot",
		mdrparams.DeploymentNamespaceEnvVar)
}

// buildMDRBoundaryCR builds an unstructured MachineDeletionRemediation named
// after the fake node in the given namespace. MDR resolves the target node
// from the CR's name; spec is intentionally empty, matching buildMDR and the
// operator's own boundary envtest.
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
	remediation.SetGroupVersionKind(mdrGVK)

	return remediation
}

// createMDRBoundaryNamespace creates a generated namespace for one
// namespace-boundary spec. A generated name with the given prefix keeps runs
// from colliding; the openshift-workload-availability prefix variant stays
// inside the boundary's trusted platform prefix, so a GenerateName suffix
// cannot break the prefix match.
func createMDRBoundaryNamespace(ctx context.Context, generateName string) *corev1.Namespace {
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: generateName,
			Labels:       map[string]string{mdrparams.BoundaryNamespaceLabel: "true"},
		},
	}
	Expect(APIClient.Create(ctx, namespace)).To(Succeed(),
		"Failed to create the namespace-boundary test namespace")
	GinkgoWriter.Printf("Namespace boundary test namespace: %s\n", namespace.Name)

	return namespace
}

// ensureMDRBoundaryNamespace creates the namespace when it is missing. Used
// for the openshift-machine-api platform namespace, which is never deleted.
func ensureMDRBoundaryNamespace(ctx context.Context, name string) {
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: name},
	}
	if err := APIClient.Create(ctx, namespace); err != nil && !k8serrors.IsAlreadyExists(err) {
		Expect(err).ToNot(HaveOccurred(), "failed to ensure namespace %q", name)
	}
}

// deleteMDRBoundaryNamespace deletes the generated namespace and waits until
// it is gone. A missing namespace is already clean.
func deleteMDRBoundaryNamespace(ctx context.Context, namespace *corev1.Namespace) error {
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

// sweepMDRBoundaryNamespaces deletes namespaces leaked by a previous run
// that was hard-killed before its DeferCleanup could run.
func sweepMDRBoundaryNamespaces(ctx context.Context) {
	nsList := &corev1.NamespaceList{}
	err := APIClient.List(ctx, nsList, client.MatchingLabels{mdrparams.BoundaryNamespaceLabel: "true"})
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

// getMDRBoundaryCR fetches the live boundary CR. Read errors are returned
// for the caller to retry: a transient API failure carries no information
// about the CR's state.
func getMDRBoundaryCR(
	ctx context.Context, crName, namespace string,
) (*unstructured.Unstructured, error) {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(mdrGVK)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		return nil, fmt.Errorf("failed to get MachineDeletionRemediation %s/%s: %w",
			namespace, crName, err)
	}

	return liveCR, nil
}

// errMDRBoundaryViolated marks an observed boundary violation, as opposed to
// a failure to read the CR's state.
var errMDRBoundaryViolated = errors.New("trusted-namespace boundary violated")

// assertMDRBoundaryCRUntouched checks the invariants that distinguish an
// ignored foreign-namespace CR from one a pre-fix controller processes: an
// honored CR gains status conditions (the Processing condition is set before
// anything else in the reconcile), while an ignored one is never touched. MDR
// holds no finalizers, so their absence is asserted for completeness.
// Violating invariants are terminal evidence - a pre-fix build processed the
// CR - never a retryable state.
func assertMDRBoundaryCRUntouched(liveCR *unstructured.Unstructured) error {
	crName, namespace := liveCR.GetName(), liveCR.GetNamespace()

	if finalizers := liveCR.GetFinalizers(); len(finalizers) > 0 {
		return fmt.Errorf("%w: foreign MachineDeletionRemediation %s/%s must not gain finalizers, got %v",
			errMDRBoundaryViolated, namespace, crName, finalizers)
	}

	conditions, found, err := unstructured.NestedSlice(liveCR.Object, "status", "conditions")
	if err != nil {
		return fmt.Errorf("failed to read status conditions from MachineDeletionRemediation %s/%s: %w",
			namespace, crName, err)
	}

	if found && len(conditions) > 0 {
		return fmt.Errorf("%w: foreign MachineDeletionRemediation %s/%s must not gain status conditions, got %d",
			errMDRBoundaryViolated, namespace, crName, len(conditions))
	}

	return nil
}

// verifyForeignMDRIsIgnored composes the fetch and the untouched check for
// the Consistently observation: any error - transient read failure or
// invariant violation - fails the window, because a poll that cannot observe
// the CR proves nothing.
func verifyForeignMDRIsIgnored(ctx context.Context, crName, namespace string) error {
	liveCR, err := getMDRBoundaryCR(ctx, crName, namespace)
	if err != nil {
		return err
	}

	return assertMDRBoundaryCRUntouched(liveCR)
}

// verifyMDRBoundaryHonored proves the CR passed the Gate and reached the
// node lookup: for the fake node the remediation deterministically ends at
// the node-not-found terminal state (Processing=False and Succeeded=False,
// both with the RemediationCannotStartNodeNotFound reason) on every cluster -
// the Machine lookup is never reached.
func verifyMDRBoundaryHonored(ctx context.Context, crName, namespace string) error {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(mdrGVK)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		return err
	}

	return verifyMDRConditionsByType(liveCR,
		expectedCondition{
			conditionType: mdrparams.ProcessingConditionType,
			status:        mdrparams.ConditionStatusFalse,
			reason:        mdrparams.ConditionReasonNodeNotFound,
		},
		expectedCondition{
			conditionType: mdrparams.SucceededConditionType,
			status:        mdrparams.ConditionStatusFalse,
			reason:        mdrparams.ConditionReasonNodeNotFound,
		},
	)
}

// hasMDRBoundaryEvent reports whether the CR carries the Gate's
// IgnoredUntrustedNamespace warning event.
func hasMDRBoundaryEvent(
	ctx context.Context, resource *unstructured.Unstructured,
) (bool, error) {
	events, listErr := helpers.ListEventsForObject(ctx, EventsClient,
		helpers.InvolvedObjectRef{
			Kind:      resource.GetKind(),
			Name:      resource.GetName(),
			Namespace: resource.GetNamespace(),
			UID:       string(resource.GetUID()),
		})
	if listErr != nil {
		return false, listErr
	}

	for eventIdx := range events {
		event := &events[eventIdx]
		if event.Reason == mdrparams.IgnoredUntrustedNamespaceReason &&
			event.Type == corev1.EventTypeWarning {
			return true, nil
		}
	}

	return false, nil
}

// verifyNoMDRBoundaryEvent returns nil while the CR carries no
// IgnoredUntrustedNamespace warning event, and a descriptive error once it
// does - the Consistently wrapper turns that into a spec failure.
func verifyNoMDRBoundaryEvent(
	ctx context.Context, resource *unstructured.Unstructured,
) error {
	found, err := hasMDRBoundaryEvent(ctx, resource)
	if err != nil {
		return err
	}

	if found {
		return fmt.Errorf("%s %s/%s emitted a %s event",
			resource.GetKind(), resource.GetNamespace(), resource.GetName(),
			mdrparams.IgnoredUntrustedNamespaceReason)
	}

	return nil
}

// recoverMDRBoundaryFixture deletes a leftover boundary CR from a previous
// run that was hard-killed before its DeferCleanup could run. Needed for the
// fixed-namespace machine-api spec: its generated-namespace siblings cannot
// collide across runs, but openshift-machine-api can carry the stale CR, and
// the next run's create would fail with AlreadyExists. The namespace itself
// is never deleted.
func recoverMDRBoundaryFixture(ctx context.Context, crName, namespace string) {
	stale := &unstructured.Unstructured{}
	stale.SetGroupVersionKind(mdrGVK)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, stale); err != nil {
		if k8serrors.IsNotFound(err) {
			return
		}
		Expect(err).ToNot(HaveOccurred(),
			"failed to check for a stale fixture CR %s/%s", namespace, crName)

		return
	}

	GinkgoWriter.Printf("Removing stale fixture CR %s/%s from a previous run\n", namespace, crName)
	cleanupMDRBoundaryCR(ctx, stale)
}

// cleanupMDRBoundaryCR deletes the boundary CR and waits until it is gone.
// MDR holds no finalizers on its CRs, so a plain delete completes without
// finalizer stripping. The delete is retried inside the wait loop, so a
// transient API failure during cleanup cannot leave the CR behind - which
// matters for the machine-api spec, whose platform namespace is never
// deleted as a backstop. Safe to call when the CR was never created or is
// already gone.
func cleanupMDRBoundaryCR(ctx context.Context, resource *unstructured.Unstructured) {
	if resource == nil {
		return
	}

	current := resource.DeepCopy()
	current.SetGroupVersionKind(mdrGVK)

	Eventually(func() error {
		liveCR := &unstructured.Unstructured{}
		liveCR.SetGroupVersionKind(mdrGVK)
		err := APIClient.Get(ctx, client.ObjectKey{
			Name:      current.GetName(),
			Namespace: current.GetNamespace(),
		}, liveCR)
		if k8serrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}

		// Still present: delete again. Deletes are idempotent, so this both
		// performs the first delete and retries one that failed transiently.
		if deleteErr := APIClient.Delete(ctx, liveCR); deleteErr != nil && !k8serrors.IsNotFound(deleteErr) {
			return deleteErr
		}

		return fmt.Errorf("MachineDeletionRemediation %s/%s is still present",
			current.GetNamespace(), current.GetName())
	}, mdrparams.RemediationCRDeletionTimeout, mdrparams.DefaultPollInterval).Should(Succeed(),
		"MachineDeletionRemediation %s/%s must be deleted during cleanup",
		current.GetNamespace(), current.GetName())
}

// printMDRCRYaml dumps the live boundary CR as YAML through GinkgoWriter, so
// a failed run's output shows exactly what was created and what the
// controller did -- or did not do -- to it: a pre-fix build that processes a
// foreign CR leaves status conditions visible right in the failure log.
// GinkgoWriter emits on failure (or with -ginkgo.always-emit-ginkgo-writer),
// so a passing run stays quiet.
func printMDRCRYaml(ctx context.Context, message, crName, namespace string) {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(mdrGVK)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		GinkgoWriter.Printf("%s: failed to get MachineDeletionRemediation %s/%s: %v\n",
			message, namespace, crName, err)

		return
	}

	yamlBytes, err := yaml.Marshal(liveCR.Object)
	if err != nil {
		GinkgoWriter.Printf("%s: failed to marshal MachineDeletionRemediation %s/%s: %v\n",
			message, namespace, crName, err)

		return
	}

	GinkgoWriter.Printf("%s:\n%s\n", message, string(yamlBytes))
}

// printMDRManagerLogs dumps the controller-manager pod-log lines that mention
// the boundary CR, fetched from every replica behind the deployment and
// bounded to the moment just before the CR started being created. MDR runs a
// single leader-elected replica, but leadership can move mid-spec, so every
// replica is checked and prefixed with its pod name. Like the CR YAML dump
// this goes to GinkgoWriter: emitted on failure (or with
// -ginkgo.always-emit-ginkgo-writer), quiet on pass. It is reporting
// evidence only - the spec's assertions use the event and the CR invariants,
// never these logs.
func printMDRManagerLogs(ctx context.Context, createdTime *metav1.Time, crName string) {
	mdrDeployment, err := deployment.Pull(
		APIClient, mdrparams.OperatorDeploymentName, medik8sparams.OperatorNs)
	if err != nil {
		GinkgoWriter.Printf("controller logs: failed to pull the MDR deployment: %v\n", err)

		return
	}

	podList := &corev1.PodList{}
	if err := APIClient.List(ctx, podList,
		client.InNamespace(medik8sparams.OperatorNs),
		client.MatchingLabels(mdrDeployment.Definition.Spec.Selector.MatchLabels),
	); err != nil {
		GinkgoWriter.Printf("controller logs: failed to list MDR controller pods: %v\n", err)

		return
	}

	for podIdx := range podList.Items {
		pod := &podList.Items[podIdx]
		logs, logErr := APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).GetLogs(
			pod.Name, &corev1.PodLogOptions{SinceTime: createdTime}).DoRaw(ctx)
		if logErr != nil {
			GinkgoWriter.Printf("controller logs: failed to get logs from pod %s: %v\n",
				pod.Name, logErr)

			continue
		}

		matching := filterMDRLogLinesMentioningCR(string(logs), crName)
		if matching == "" {
			GinkgoWriter.Printf(
				"controller logs: pod %s has no lines mentioning %q or untrusted-namespace handling\n",
				pod.Name, crName)

			continue
		}

		GinkgoWriter.Printf("MDR controller-manager %s, lines mentioning %q:\n%s\n",
			pod.Name, crName, matching)
	}
}

// filterMDRLogLinesMentioningCR keeps the pod-log lines that mention the
// boundary CR by name or any untrusted-namespace handling, mirroring the SNR
// and SBR boundary suites' dump helper.
func filterMDRLogLinesMentioningCR(logs, crName string) string {
	var matching []string

	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, crName) ||
			strings.Contains(strings.ToLower(line), "untrusted") {
			matching = append(matching, line)
		}
	}

	return strings.Join(matching, "\n")
}
