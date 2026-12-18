package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"
	"sigs.k8s.io/yaml"

	"github.com/medik8s/system-tests/tests/far-operator/internal/farparams"
	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// farBoundaryGVK is the GroupVersionKind of FenceAgentsRemediation CRs.
var farBoundaryGVK = schema.GroupVersionKind{
	Group:   farparams.CRDGroup,
	Version: farparams.CRDVersion,
	Kind:    "FenceAgentsRemediation",
}

// farBoundaryTemplateGVK is the GroupVersionKind of
// FenceAgentsRemediationTemplate CRs.
var farBoundaryTemplateGVK = schema.GroupVersionKind{
	Group:   farparams.CRDGroup,
	Version: farparams.CRDVersion,
	Kind:    "FenceAgentsRemediationTemplate",
}

// farWebhookState captures the validating-webhook configuration and the
// original namespace selector that must be restored after the test excludes
// its generated namespace from admission.
type farWebhookState struct {
	configuration    *admissionregistrationv1.ValidatingWebhookConfiguration
	index            int
	originalSelector *metav1.LabelSelector
}

// farJSONPatchOperation is the minimal JSON Patch shape needed to modify one
// field of one webhook entry without replacing the whole webhook list.
type farJSONPatchOperation struct {
	Op    string      `json:"op"`
	Path  string      `json:"path"`
	Value interface{} `json:"value"`
}

// All four specs are nondestructive by construction, for two different
// reasons. The three remediation specs: FAR resolves the remediation target
// from a CR's name (or its node annotation) and executes fence agents
// in-process against the target node's management interface, and every
// remediation they create targets the fake node
// farparams.FARBoundaryFakeNodeName, which the specs first verify does not
// exist, so the honored flow deterministically ends at the
// RemediationFinishedNodeNotFound terminal state before any fence agent is
// executed - on a fixed and on a pre-fix build alike. The foreign-template
// spec: its FenceAgentsRemediationTemplate carries no parameters or secrets,
// so the fence-agent parameter map cannot be built for it - even a pre-fix
// reconciler records a validation failure instead of executing the template's
// agent against sampled nodes. The untouched-invariants assertion is the
// regression signal there, and the Gate is what must keep the status
// validation from running at all.
//
// FAR gates both CR kinds: a foreign-namespace FenceAgentsRemediation never
// reaches the in-process fence-agent executor, and a foreign-namespace
// FenceAgentsRemediationTemplate never triggers the fence-agent status
// validation. The boundary check also lives in both validating admission
// webhooks (failurePolicy=Fail, served through the OLM CSV); the mutating
// defaulters carry no trust, so scoping a validating entry away from one
// generated namespace is enough to exercise the controller-side Gate.
var _ = Describe("FAR Security - Namespace Boundary",
	Serial,
	Ordered,
	ContinueOnFailure,
	Label(labels.OperatorFAR, farparams.Label),
	func() {
		ctx := context.Background()

		BeforeAll(func() {
			By("Verifying the FAR controller-manager deployment is ready")

			farDeployment, err := deployment.Pull(
				APIClient, farparams.OperatorDeploymentName, medik8sparams.OperatorNs)
			Expect(err).ToNot(HaveOccurred(), "Failed to get FAR deployment")
			Expect(farDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
				"FAR deployment is not Ready")

			By("Verifying the deployed FAR build enforces the trusted-namespace boundary")

			verifyFARBoundaryBuild(ctx, farDeployment)

			By("Sweeping leaked namespace-boundary namespaces from previous runs")

			sweepFARBoundaryNamespaces(ctx)

			By("Sweeping stale webhook exclusions from previous runs")

			sweepFARBoundaryWebhookSelectors(ctx)
		})

		It("Verify the FAR webhook rejects a FenceAgentsRemediation outside the operator namespace",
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

				expectFARBoundaryNodeAbsent(ctx)

				By("Creating a foreign namespace for the admission test")

				namespace := createFARBoundaryNamespace(ctx, farparams.ForeignNamespacePrefix)
				DeferCleanup(func() {
					Expect(deleteFARBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Attempting to create a FenceAgentsRemediation in the foreign namespace")

				foreignCR := buildFARBoundaryCR(farparams.FARBoundaryFakeNodeName, namespace.Name)
				createErr := APIClient.Create(ctx, foreignCR)
				Expect(createErr).To(HaveOccurred(),
					"Creating a FenceAgentsRemediation outside %q must be rejected",
					medik8sparams.OperatorNs)
				// The assertions below pin the stable parts of the denial
				// only: the exact rendering of the trusted set changed within
				// medik8s/common PR #41's review lifetime, and operators
				// vendoring different revisions of that PR emit different
				// renderings. The webhook that denied, the boundary message,
				// the trusted prefix being named at all and the rejected
				// namespace are rendering-independent.
				Expect(createErr.Error()).To(ContainSubstring(
					fmt.Sprintf("admission webhook %q denied the request", farparams.ValidatingWebhookName)),
					"The denial must come from the FAR validating webhook")
				Expect(createErr.Error()).To(ContainSubstring(farparams.FARForeignNamespaceErrMsgCore))
				Expect(createErr.Error()).To(ContainSubstring(medik8sparams.OperatorNs),
					"The admission error must name a trusted namespace")
				Expect(createErr.Error()).To(ContainSubstring(
					fmt.Sprintf(farparams.FARForeignNamespaceErrMsgRejectedFormat, namespace.Name)),
					"The admission error must name the rejected namespace")

				By("Verifying the rejected FenceAgentsRemediation was not persisted")

				// A webhook denial is synchronous: the CR never reaches
				// storage. The window only needs to outlast a delayed cache
				// update, not a whole remediation cycle.
				Consistently(func() bool {
					liveCR := &unstructured.Unstructured{}
					liveCR.SetGroupVersionKind(farBoundaryGVK)

					return k8serrors.IsNotFound(APIClient.Get(ctx, client.ObjectKey{
						Name:      farparams.FARBoundaryFakeNodeName,
						Namespace: namespace.Name,
					}, liveCR))
				}, farparams.NamespaceBoundaryRejectionCheckWindow, farparams.DefaultPollInterval).Should(BeTrue(),
					"A rejected FenceAgentsRemediation must never be persisted")
			})

		It("Verify the FAR controller ignores a foreign-namespace FenceAgentsRemediation",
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

				expectFARBoundaryNodeAbsent(ctx)

				By("Creating a foreign namespace that bypasses the FAR admission")

				namespace := createFARBoundaryNamespace(ctx, farparams.ForeignNamespacePrefix)
				DeferCleanup(func() {
					Expect(deleteFARBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Patching the FAR validating webhook to exclude only the generated namespace")

				bypassErr := bypassFARWebhookForNamespace(
					ctx, farparams.ValidatingWebhookName, namespace.Name)
				Expect(bypassErr).ToNot(HaveOccurred(),
					"Failed to scope the FAR webhook away from namespace %q", namespace.Name)

				By("Creating a foreign-namespace FenceAgentsRemediation for the fake node")

				createdTime := metav1.Now()
				foreignCR := buildFARBoundaryCR(farparams.FARBoundaryFakeNodeName, namespace.Name)
				DeferCleanup(func() {
					By("DeferCleanup: deleting the foreign-namespace FenceAgentsRemediation")
					cleanupFARBoundaryCR(ctx, foreignCR)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the live foreign-namespace FenceAgentsRemediation")
					printFARCRYaml(ctx, farBoundaryGVK,
						"Live foreign-namespace FenceAgentsRemediation at teardown",
						farparams.FARBoundaryFakeNodeName, namespace.Name)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the FAR controller-manager log lines that mention the foreign CR")
					printFARManagerLogs(ctx, &createdTime, farparams.FARBoundaryFakeNodeName)
				})

				// Patching the selector is not synchronized with every
				// apiserver's admission cache, so the first creates can still
				// receive the old boundary denial on a fully fixed build.
				// Retry that specific denial; every other error is terminal.
				Eventually(func() error {
					createErr := APIClient.Create(ctx, foreignCR)
					if createErr == nil || k8serrors.IsAlreadyExists(createErr) {
						return nil
					}
					if strings.Contains(createErr.Error(), farparams.FARForeignNamespaceErrMsgCore) {
						return createErr
					}
					Expect(createErr).ToNot(HaveOccurred(),
						"Failed to create the foreign-namespace FenceAgentsRemediation")

					return nil
				}, medik8sparams.DefaultTimeout, farparams.DefaultPollInterval).Should(Succeed(),
					"The foreign-namespace FenceAgentsRemediation must be persisted while admission is bypassed")

				By("Waiting for the controller to report that the foreign CR is ignored")

				// Invariant violations are terminal: a finalizer or status
				// condition on the CR means a pre-fix controller processed
				// it, and retrying the wait could let a later poll pass
				// after the CR state changed back. Transient read failures
				// carry no information about the CR's state and are
				// returned for a retry instead.
				Eventually(func() error {
					liveCR, getErr := getFARBoundaryCR(ctx, farBoundaryGVK,
						farparams.FARBoundaryFakeNodeName, namespace.Name)
					if getErr != nil {
						return getErr
					}
					if err := assertFARBoundaryCRUntouched(liveCR); err != nil {
						Expect(err).ToNot(HaveOccurred(),
							"A pre-fix build processed the foreign-namespace FenceAgentsRemediation")
					}

					found, err := hasFARBoundaryEvent(ctx, foreignCR)
					if err != nil {
						return err
					}
					if found {
						return nil
					}

					return fmt.Errorf(
						"waiting for %s warning event on FenceAgentsRemediation %s/%s",
						farparams.IgnoredUntrustedNamespaceReason, namespace.Name, farparams.FARBoundaryFakeNodeName)
				}, farparams.NamespaceBoundaryEventTimeout, farparams.DefaultPollInterval).Should(Succeed(),
					"The FAR controller must positively acknowledge that it ignores a foreign-namespace CR")

				By("Verifying the foreign CR is never processed")

				Consistently(func() error {
					return verifyForeignFARIsIgnored(ctx, farBoundaryGVK,
						farparams.FARBoundaryFakeNodeName, namespace.Name)
				}, farparams.NamespaceBoundaryObservationWindow, farparams.DefaultPollInterval).Should(Succeed(),
					"A foreign-namespace FenceAgentsRemediation must never be processed")
			})

		It("Verify the FAR controller ignores a foreign-namespace FenceAgentsRemediationTemplate",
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
				By("Creating a foreign namespace that bypasses the FAR admission")

				namespace := createFARBoundaryNamespace(ctx, farparams.ForeignNamespacePrefix)
				DeferCleanup(func() {
					Expect(deleteFARBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Patching the FAR template validating webhook to exclude only the generated namespace")

				bypassErr := bypassFARWebhookForNamespace(
					ctx, farparams.TemplateValidatingWebhookName, namespace.Name)
				Expect(bypassErr).ToNot(HaveOccurred(),
					"Failed to scope the FAR template webhook away from namespace %q", namespace.Name)

				By("Creating a foreign-namespace FenceAgentsRemediationTemplate")

				// The template fixture asks for one sampled node
				// and maps a node parameter to a Secret the spec never
				// creates, so a reconciler that runs past the Gate records a
				// validation-failure condition but stops before executing
				// the agent — the untouched-invariants assertion catches the
				// condition, proving the Gate blocked the reconciler rather
				// than the reconciler simply having no work to do. The
				// template reconciler holds no finalizers; its gate
				// exists so a foreign template cannot trigger the
				// fence-agent status validation, which executes the
				// template's agent against sampled nodes. Admission is
				// bypassed, so the minimal spec carries just a syntactically
				// valid agent - the boundary Gate ignores the CR before any
				// spec processing.
				createdTime := metav1.Now()
				foreignTemplate := buildFARTemplateCR(farparams.FARBoundaryTemplateName, namespace.Name)
				DeferCleanup(func() {
					By("DeferCleanup: deleting the foreign-namespace FenceAgentsRemediationTemplate")
					cleanupFARBoundaryCR(ctx, foreignTemplate)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the live foreign-namespace FenceAgentsRemediationTemplate")
					printFARCRYaml(ctx, farBoundaryTemplateGVK,
						"Live foreign-namespace FenceAgentsRemediationTemplate at teardown",
						farparams.FARBoundaryTemplateName, namespace.Name)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the FAR controller-manager log lines that mention the foreign template")
					printFARManagerLogs(ctx, &createdTime, farparams.FARBoundaryTemplateName)
				})

				Eventually(func() error {
					createErr := APIClient.Create(ctx, foreignTemplate)
					if createErr == nil || k8serrors.IsAlreadyExists(createErr) {
						return nil
					}
					if strings.Contains(createErr.Error(), farparams.FARForeignNamespaceErrMsgCore) {
						return createErr
					}
					Expect(createErr).ToNot(HaveOccurred(),
						"Failed to create the foreign-namespace FenceAgentsRemediationTemplate")

					return nil
				}, medik8sparams.DefaultTimeout, farparams.DefaultPollInterval).Should(Succeed(),
					"The foreign-namespace FenceAgentsRemediationTemplate must be persisted while admission is bypassed")

				By("Waiting for the controller to report that the foreign template is ignored")

				Eventually(func() error {
					liveCR, getErr := getFARBoundaryCR(ctx, farBoundaryTemplateGVK,
						farparams.FARBoundaryTemplateName, namespace.Name)
					if getErr != nil {
						return getErr
					}
					if err := assertFARBoundaryCRUntouched(liveCR); err != nil {
						Expect(err).ToNot(HaveOccurred(),
							"A pre-fix build processed the foreign-namespace FenceAgentsRemediationTemplate")
					}

					found, err := hasFARBoundaryEvent(ctx, foreignTemplate)
					if err != nil {
						return err
					}
					if found {
						return nil
					}

					return fmt.Errorf(
						"waiting for %s warning event on FenceAgentsRemediationTemplate %s/%s",
						farparams.IgnoredUntrustedNamespaceReason, namespace.Name, farparams.FARBoundaryTemplateName)
				}, farparams.NamespaceBoundaryEventTimeout, farparams.DefaultPollInterval).Should(Succeed(),
					"The FAR controller must positively acknowledge that it ignores a foreign-namespace template")

				By("Verifying the foreign template is never processed")

				Consistently(func() error {
					return verifyForeignFARIsIgnored(ctx, farBoundaryTemplateGVK,
						farparams.FARBoundaryTemplateName, namespace.Name)
				}, farparams.NamespaceBoundaryObservationWindow, farparams.DefaultPollInterval).Should(Succeed(),
					"A foreign-namespace FenceAgentsRemediationTemplate must never be processed")
			})

		It("Verify the FAR controller honors a FenceAgentsRemediation in a trusted platform prefix namespace",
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

				expectFARBoundaryNodeAbsent(ctx)

				By("Creating a namespace that matches the trusted openshift-workload-availability prefix")

				namespace := createFARBoundaryNamespace(ctx, farparams.WAOPrefixedNamespacePrefix)
				DeferCleanup(func() {
					Expect(deleteFARBoundaryNamespace(ctx, namespace)).To(Succeed(),
						"cleanup of namespace %q must succeed", namespace.Name)
				})

				By("Creating a dummy credentials Secret beside the remediation")

				// Admission validates that the spec carries parameters or
				// secrets and builds the fence-agent parameter map from the
				// secret - but never executes the agent, and the fake node
				// ends the flow before any execution regardless. Dummy
				// values are therefore enough on any platform: fence_aws
				// exists as a binary in the operator image, which is all
				// the agent-name validation checks.
				credentialsSecret := buildFARBoundarySecret(namespace.Name)
				DeferCleanup(func() {
					By("DeferCleanup: deleting the dummy credentials Secret")
					cleanupFARBoundarySecret(ctx, credentialsSecret)
				})
				Expect(APIClient.Create(ctx, credentialsSecret)).To(Succeed(),
					"Failed to create the boundary credentials Secret")

				By("Creating a prefix-trusted FenceAgentsRemediation for the fake node")

				createdTime := metav1.Now()
				honoredCR := buildFARBoundaryCR(farparams.FARBoundaryFakeNodeName, namespace.Name)
				completeFARBoundarySpecForAdmission(honoredCR, farparams.FARBoundarySecretName)
				DeferCleanup(func() {
					By("DeferCleanup: deleting the prefix-trusted FenceAgentsRemediation")
					cleanupFARBoundaryCR(ctx, honoredCR)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the live prefix-trusted FenceAgentsRemediation")
					printFARCRYaml(ctx, farBoundaryGVK,
						"Live prefix-trusted FenceAgentsRemediation at teardown",
						farparams.FARBoundaryFakeNodeName, namespace.Name)
				})
				DeferCleanup(func() {
					By("DeferCleanup: dumping the FAR controller-manager log lines that mention the trusted CR")
					printFARManagerLogs(ctx, &createdTime, farparams.FARBoundaryFakeNodeName)
				})
				Expect(APIClient.Create(ctx, honoredCR)).To(Succeed(),
					"Failed to create the prefix-trusted FenceAgentsRemediation through admission")

				By("Waiting for the controller to process the CR through to the node lookup")

				// The Gate passed the CR to the reconciler. With the fake
				// node the remediation deterministically ends at the
				// node-not-found terminal state - the fence-agent executor
				// is never reached - so the condition proves the CR was
				// honored rather than ignored.
				Eventually(func() error {
					return verifyFARBoundaryHonored(ctx,
						farparams.FARBoundaryFakeNodeName, namespace.Name)
				}, medik8sparams.DefaultTimeout, farparams.DefaultPollInterval).Should(Succeed(),
					"A prefix-trusted FenceAgentsRemediation must be processed like the operator namespace")

				By("Verifying no boundary event is emitted for the trusted CR")

				Consistently(func() error {
					return verifyNoFARBoundaryEvent(ctx, honoredCR)
				}, farparams.NamespaceBoundaryNoEventWindow, farparams.DefaultPollInterval).Should(Succeed(),
					"A trusted-namespace FenceAgentsRemediation must not emit a boundary event")
			})
	})

// expectFARBoundaryNodeAbsent proves the fake node name does not belong to a
// real cluster node, which is what makes every boundary spec nondestructive:
// FAR executes fence agents in-process against the target node's management
// interface, and the fake node ends the flow at the node lookup before any
// of that can happen.
func expectFARBoundaryNodeAbsent(ctx context.Context) {
	node := &corev1.Node{}
	nodeErr := APIClient.Get(ctx, client.ObjectKey{Name: farparams.FARBoundaryFakeNodeName}, node)
	Expect(k8serrors.IsNotFound(nodeErr)).To(BeTrue(),
		"Node %q must not exist in the cluster; otherwise the boundary specs could fence it",
		farparams.FARBoundaryFakeNodeName)
}

// verifyFARBoundaryBuild fails fast when the cluster runs a FAR build that
// predates the trusted-namespace boundary
// (medik8s/fence-agents-remediation#263). A pre-boundary build passes the
// Ready check above and then fails every spec with confusing timeouts: it
// has no Gate to emit IgnoredUntrustedNamespace and no boundary webhook to
// deny foreign CRs. Two deployment-level markers separate the builds cheaply,
// without depending on image tags or log access: only boundary builds give
// the controller-manager the DEPLOYMENT_NAMESPACE env (the boundary resolves
// it as its only trust source and fails closed without it), and only their
// OLM bundle carries the boundary-validating webhook definitions.
func verifyFARBoundaryBuild(ctx context.Context, farDeployment *deployment.Builder) {
	Expect(farDeployment.Definition.Spec.Template.Spec.Containers).ToNot(BeEmpty(),
		"FAR deployment has no containers")
	envFound := false

	for _, envVar := range farDeployment.Definition.Spec.Template.Spec.Containers[0].Env {
		if envVar.Name == farparams.DeploymentNamespaceEnvVar {
			envFound = true

			break
		}
	}

	Expect(envFound).To(BeTrue(),
		"the deployed FAR build predates the trusted-namespace boundary: the controller-manager "+
			"has no %s env. Deploy medik8s/fence-agents-remediation#263 (expected head 52cec3cd), "+
			"not an upstream main snapshot",
		farparams.DeploymentNamespaceEnvVar)

	for _, webhookName := range []string{
		farparams.ValidatingWebhookName, farparams.TemplateValidatingWebhookName,
	} {
		_, _, err := findFARWebhookEntry(ctx, webhookName)
		if !errors.Is(err, errFARWebhookNotFound) {
			// A transient lookup failure is not a bundle verdict.
			Expect(err).ToNot(HaveOccurred(), "failed to look up the FAR admission webhook %q", webhookName)
		}
		Expect(err).ToNot(HaveOccurred(),
			"the deployed FAR bundle predates the trusted-namespace boundary: %v. "+
				"Deploy medik8s/fence-agents-remediation#263 (expected head 52cec3cd)",
			err)
	}
}

// buildFARBoundaryCR builds an unstructured FenceAgentsRemediation named
// after the fake node in the given namespace. FAR resolves the target node
// from the CR's name; the spec carries a syntactically valid fence agent
// only - admission is either bypassed (foreign specs) or, for the honored
// spec, completed with a shared secret and parameters through
// setFARBoundarySharedSecretName.
func buildFARBoundaryCR(nodeName, namespace string) *unstructured.Unstructured {
	remediation := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": farparams.CRDGroup + "/" + farparams.CRDVersion,
			"kind":       "FenceAgentsRemediation",
			"metadata": map[string]interface{}{
				"name":      nodeName,
				"namespace": namespace,
			},
			"spec": map[string]interface{}{
				"agent":               "fence_aws",
				"remediationStrategy": "ResourceDeletion",
			},
		},
	}
	remediation.SetGroupVersionKind(farBoundaryGVK)

	return remediation
}

// completeFARBoundarySpecForAdmission completes the honored CR's spec so it
// passes full admission validation. The parameter-presence check demands a
// node template or node parameters, so the shared parameters carry the
// --plug node template; the referenced secret satisfies the secret
// requirement. Admission's parameter-map validation reads the secret and
// renders the template but never executes the agent - the fake node ends
// the flow before any execution.
func completeFARBoundarySpecForAdmission(resource *unstructured.Unstructured, secretName string) {
	Expect(unstructured.SetNestedField(
		resource.Object, map[string]interface{}{
			"--action": "reboot",
			"--plug":   "{{ .NodeName }}",
		}, "spec", "sharedparameters")).To(Succeed())
	Expect(unstructured.SetNestedField(
		resource.Object, secretName, "spec", "sharedSecretName")).To(Succeed())
}

// buildFARTemplateCR builds an unstructured FenceAgentsRemediationTemplate
// for the (bypassed) foreign-template spec. The fixture is designed so that
// unintended reconciliation is observable: it asks for one sampled node
// (statusValidationSample) and maps a node parameter to a Secret the spec
// never creates, so a reconciler that runs past the Gate records a
// validation-failure condition but stops before executing the agent — the
// untouched-invariants assertion catches the condition, proving the Gate
// blocked the reconciler rather than the reconciler simply having no work to
// do.
func buildFARTemplateCR(name, namespace string) *unstructured.Unstructured {
	template := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": farparams.CRDGroup + "/" + farparams.CRDVersion,
			"kind":       "FenceAgentsRemediationTemplate",
			"metadata": map[string]interface{}{
				"name":      name,
				"namespace": namespace,
			},
			"spec": map[string]interface{}{
				"statusValidationSample": 1,
				"template": map[string]interface{}{
					"spec": map[string]interface{}{
						"agent":               "fence_aws",
						"remediationStrategy": "ResourceDeletion",
						"sharedparameters": map[string]interface{}{
							"--action": "reboot",
						},
						"nodeparameters": map[string]interface{}{
							"--plug": map[string]interface{}{
								farparams.FARBoundaryFakeNodeName: "{{ .NodeName }}",
							},
						},
						"sharedSecretName": farparams.FARBoundarySecretName,
					},
				},
			},
		},
	}
	template.SetGroupVersionKind(farBoundaryTemplateGVK)

	return template
}

// buildFARBoundarySecret builds the dummy credentials Secret the honored CR
// references. Admission's parameter-map validation only checks that the
// secret exists and that its keys are well-formed fence-agent parameters -
// the values are never used, because the fake node ends the flow before any
// execution.
func buildFARBoundarySecret(namespace string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      farparams.FARBoundarySecretName,
			Namespace: namespace,
		},
		StringData: map[string]string{
			"--access-key": "far-boundary-dummy-access-key",
			"--secret-key": "far-boundary-dummy-secret-key",
		},
	}
}

// cleanupFARBoundarySecret deletes the dummy credentials Secret. Safe to
// call when it was never created or is already gone.
func cleanupFARBoundarySecret(ctx context.Context, secret *corev1.Secret) {
	if secret == nil {
		return
	}

	if err := APIClient.Delete(ctx, secret); err != nil && !k8serrors.IsNotFound(err) {
		GinkgoWriter.Printf("WARNING: failed to delete Secret %s/%s: %v\n",
			secret.GetNamespace(), secret.GetName(), err)
	}
}

// farBoundaryNamespaceLabel marks the namespaces this suite creates, so the
// startup sweep can delete leaked ones without ever touching an unrelated
// namespace that happens to share a name prefix.
const farBoundaryNamespaceLabel = "test.medik8s.io/far-namespace-boundary"

// createFARBoundaryNamespace creates a generated namespace for one
// namespace-boundary spec. A generated name with the given prefix keeps runs
// from colliding; the openshift-workload-availability prefix variant stays
// inside the boundary's trusted platform prefix, so a GenerateName suffix
// cannot break the prefix match.
func createFARBoundaryNamespace(ctx context.Context, generateName string) *corev1.Namespace {
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: generateName,
			Labels: map[string]string{
				farBoundaryNamespaceLabel: "true",
			},
		},
	}
	Expect(APIClient.Create(ctx, namespace)).To(Succeed(),
		"Failed to create the namespace-boundary test namespace")
	GinkgoWriter.Printf("Namespace boundary test namespace: %s\n", namespace.Name)

	return namespace
}

// deleteFARBoundaryNamespace deletes the generated namespace and waits until
// it is gone. A missing namespace is already clean.
func deleteFARBoundaryNamespace(ctx context.Context, namespace *corev1.Namespace) error {
	if namespace == nil || namespace.Name == "" {
		return nil
	}

	if err := APIClient.Delete(ctx, namespace); err != nil && !k8serrors.IsNotFound(err) {
		return err
	}

	Eventually(func() bool {
		current := &corev1.Namespace{}

		return k8serrors.IsNotFound(APIClient.Get(ctx, client.ObjectKey{Name: namespace.Name}, current))
	}, medik8sparams.DefaultTimeout, farparams.DefaultPollInterval).Should(BeTrue(),
		"Namespace %q must be deleted during cleanup", namespace.Name)

	return nil
}

// sweepFARBoundaryNamespaces deletes namespaces leaked by a previous run
// that was hard-killed before its DeferCleanup could run. Only namespaces
// this suite created are swept: the generated names carry a suite label, so
// an unrelated namespace that happens to share the prefix - created by an
// operator or a human - is never deleted.
func sweepFARBoundaryNamespaces(ctx context.Context) {
	nsList := &corev1.NamespaceList{}
	err := APIClient.List(ctx, nsList,
		client.MatchingLabels{farBoundaryNamespaceLabel: "true"})
	Expect(err).ToNot(HaveOccurred(), "Failed to list namespaces for the boundary sweep")

	for nsIdx := range nsList.Items {
		leakedNamespace := &nsList.Items[nsIdx]
		if leakedNamespace.DeletionTimestamp != nil {
			continue
		}

		GinkgoWriter.Printf("Sweeping leaked namespace %s from a previous run\n", leakedNamespace.Name)
		Expect(deleteFARBoundaryNamespace(ctx, leakedNamespace)).To(Succeed(),
			"failed to sweep leaked namespace %q", leakedNamespace.Name)
	}
}

// sweepFARBoundaryWebhookSelectors removes the namespace-boundary exclusion
// terms that a previous hard-killed run left in the FAR validating webhook
// selectors. The terms are inert once their generated namespace is gone, but
// they would still exempt those exact names from admission validation, so
// the sweep strips them alongside the leaked namespaces. Only terms whose
// every value matches a boundary namespace prefix are removed - a legitimate
// exclusion of some other namespace is never touched.
func sweepFARBoundaryWebhookSelectors(ctx context.Context) {
	for _, webhookName := range []string{
		farparams.ValidatingWebhookName, farparams.TemplateValidatingWebhookName,
	} {
		configuration, index, err := findFARWebhookEntry(ctx, webhookName)
		if err != nil {
			// The build guard already failed the suite on a missing
			// boundary webhook; a missing entry cannot carry a stale
			// exclusion either. Anything else is a lookup failure and
			// must fail the sweep rather than silently skip it.
			Expect(err).To(MatchError(errFARWebhookNotFound),
				"failed to look up the FAR admission webhook %q during the selector sweep", webhookName)

			continue
		}

		selector := configuration.Webhooks[index].NamespaceSelector
		if selector == nil || len(selector.MatchExpressions) == 0 {
			continue
		}

		kept := make([]metav1.LabelSelectorRequirement, 0, len(selector.MatchExpressions))
		swept := make([]string, 0, len(selector.MatchExpressions))

		for _, term := range selector.MatchExpressions {
			if isFARBoundaryLeakTerm(term) {
				swept = append(swept, term.Values...)

				continue
			}
			kept = append(kept, term)
		}

		if len(swept) == 0 {
			continue
		}

		cleaned := &metav1.LabelSelector{
			MatchLabels:      selector.MatchLabels,
			MatchExpressions: kept,
		}
		Expect(patchFARWebhookNamespaceSelector(ctx, configuration, index, cleaned)).To(Succeed(),
			"failed to sweep stale exclusions from webhook %q", webhookName)
		GinkgoWriter.Printf("Swept stale boundary exclusions %v from webhook %s\n", swept, webhookName)
	}
}

// isFARBoundaryLeakTerm reports whether a selector term is a boundary-bypass
// exclusion leaked by a previous hard-killed run: a NotIn expression on the
// namespace name whose every value matches one of the boundary namespace
// prefixes. Mixed terms - ones that also name a foreign namespace - are left
// untouched.
func isFARBoundaryLeakTerm(term metav1.LabelSelectorRequirement) bool {
	if term.Key != corev1.LabelMetadataName || term.Operator != metav1.LabelSelectorOpNotIn {
		return false
	}
	if len(term.Values) == 0 {
		return false
	}

	for _, value := range term.Values {
		if !strings.HasPrefix(value, farparams.ForeignNamespacePrefix) &&
			!strings.HasPrefix(value, farparams.WAOPrefixedNamespacePrefix) {
			return false
		}
	}

	return true
}

// getFARBoundaryCR fetches the live boundary CR. Read errors are returned
// for the caller to retry: a transient API failure carries no information
// about the CR's state.
func getFARBoundaryCR(
	ctx context.Context, gvk schema.GroupVersionKind, crName, namespace string,
) (*unstructured.Unstructured, error) {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(gvk)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		return nil, fmt.Errorf("failed to get %s %s/%s: %w",
			gvk.Kind, namespace, crName, err)
	}

	return liveCR, nil
}

// assertFARBoundaryCRUntouched checks the invariants that distinguish an
// ignored foreign-namespace CR from one a pre-fix controller processes: an
// honored FenceAgentsRemediation gains the operator's finalizer and status
// conditions, and an honored FenceAgentsRemediationTemplate gains the status
// validation conditions, while an ignored CR of either kind is never
// touched. Violating invariants are terminal evidence - a pre-fix build
// processed the CR - never a retryable state.
func assertFARBoundaryCRUntouched(liveCR *unstructured.Unstructured) error {
	kind := liveCR.GetKind()
	crName, namespace := liveCR.GetName(), liveCR.GetNamespace()

	if finalizers := liveCR.GetFinalizers(); len(finalizers) > 0 {
		return fmt.Errorf("foreign %s %s/%s must not gain finalizers, got %v",
			kind, namespace, crName, finalizers)
	}

	conditions, _, err := unstructured.NestedSlice(liveCR.Object, "status", "conditions")
	if err != nil {
		return fmt.Errorf("failed to read status conditions from %s %s/%s: %w",
			kind, namespace, crName, err)
	}

	if len(conditions) > 0 {
		return fmt.Errorf("foreign %s %s/%s must not gain status conditions, got %d",
			kind, namespace, crName, len(conditions))
	}

	return nil
}

// verifyForeignFARIsIgnored composes the fetch and the untouched check for
// the Consistently observation windows: any error - transient read failure
// or invariant violation - fails the window, because a poll that cannot
// observe the CR proves nothing.
func verifyForeignFARIsIgnored(
	ctx context.Context, gvk schema.GroupVersionKind, crName, namespace string,
) error {
	liveCR, err := getFARBoundaryCR(ctx, gvk, crName, namespace)
	if err != nil {
		return err
	}

	return assertFARBoundaryCRUntouched(liveCR)
}

// verifyFARBoundaryHonored proves the CR passed the Gate and reached the
// node lookup: for the fake node the remediation deterministically ends at
// the RemediationFinishedNodeNotFound reason on every cluster - the
// fence-agent executor is never reached.
func verifyFARBoundaryHonored(ctx context.Context, crName, namespace string) error {
	liveCR, err := getFARBoundaryCR(ctx, farBoundaryGVK, crName, namespace)
	if err != nil {
		return err
	}

	conditions, found, err := unstructured.NestedSlice(liveCR.Object, "status", "conditions")
	if err != nil {
		return fmt.Errorf("failed to read status conditions from FenceAgentsRemediation %s/%s: %w",
			namespace, crName, err)
	}
	if !found || len(conditions) == 0 {
		return fmt.Errorf("FenceAgentsRemediation %s/%s has no status conditions yet", namespace, crName)
	}

	for _, condition := range conditions {
		cond, ok := condition.(map[string]interface{})
		if !ok {
			continue
		}
		reason, _, _ := unstructured.NestedString(cond, "reason")
		if reason == farparams.ConditionReasonNodeNotFound {
			return nil
		}
	}

	return fmt.Errorf("FenceAgentsRemediation %s/%s has no condition with reason %q yet",
		namespace, crName, farparams.ConditionReasonNodeNotFound)
}

// hasFARBoundaryEvent reports whether the CR carries the Gate's
// IgnoredUntrustedNamespace warning event.
func hasFARBoundaryEvent(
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
		if event.Reason == farparams.IgnoredUntrustedNamespaceReason &&
			event.Type == corev1.EventTypeWarning {
			return true, nil
		}
	}

	return false, nil
}

// verifyNoFARBoundaryEvent returns nil while the CR carries no
// IgnoredUntrustedNamespace warning event, and a descriptive error once it
// does - the Consistently wrapper turns that into a spec failure.
func verifyNoFARBoundaryEvent(
	ctx context.Context, resource *unstructured.Unstructured,
) error {
	found, err := hasFARBoundaryEvent(ctx, resource)
	if err != nil {
		return err
	}

	if found {
		return fmt.Errorf("%s %s/%s emitted a %s event",
			resource.GetKind(), resource.GetNamespace(), resource.GetName(),
			farparams.IgnoredUntrustedNamespaceReason)
	}

	return nil
}

// cleanupFARBoundaryCR force-removes the boundary CR: a pre-fix controller
// may hold it with the operator's finalizer, so the finalizer is stripped
// first (the Gate would release only FAR-owned finalizers on a fixed
// build), and the delete is retried inside the wait loop so a transient API
// failure cannot leave the CR behind. Safe to call when the CR was never
// created or is already gone.
func cleanupFARBoundaryCR(ctx context.Context, resource *unstructured.Unstructured) {
	if resource == nil {
		return
	}

	current := resource.DeepCopy()
	current.SetGroupVersionKind(resource.GroupVersionKind())

	Eventually(func() error {
		liveCR := &unstructured.Unstructured{}
		liveCR.SetGroupVersionKind(current.GroupVersionKind())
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

		// A pre-fix controller may hold the CR with its finalizer; strip
		// it, and delete. Deletes are idempotent, so this also retries one
		// that failed transiently.
		if len(liveCR.GetFinalizers()) > 0 {
			stripped := liveCR.DeepCopy()
			stripped.SetFinalizers(nil)
			if updateErr := APIClient.Update(ctx, stripped); updateErr != nil &&
				!k8serrors.IsNotFound(updateErr) && !k8serrors.IsConflict(updateErr) {
				return updateErr
			}
		}

		if deleteErr := APIClient.Delete(ctx, liveCR); deleteErr != nil && !k8serrors.IsNotFound(deleteErr) {
			return deleteErr
		}

		return fmt.Errorf("%s %s/%s is still present",
			current.GetKind(), current.GetNamespace(), current.GetName())
	}, medik8sparams.DefaultTimeout, farparams.DefaultPollInterval).Should(Succeed(),
		"%s %s/%s must be deleted during cleanup",
		current.GetKind(), current.GetNamespace(), current.GetName())
}

// printFARCRYaml dumps the live boundary CR as YAML through GinkgoWriter, so
// a failed run's output shows exactly what was created and what the
// controller did -- or did not do -- to it: a pre-fix build that processes a
// foreign CR leaves a finalizer and status conditions visible right in the
// failure log. GinkgoWriter emits on failure (or with
// -ginkgo.always-emit-ginkgo-writer), so a passing run stays quiet.
func printFARCRYaml(
	ctx context.Context, gvk schema.GroupVersionKind, message, crName, namespace string,
) {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(gvk)
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		GinkgoWriter.Printf("%s: failed to get %s %s/%s: %v\n",
			message, gvk.Kind, namespace, crName, err)

		return
	}

	yamlBytes, err := yaml.Marshal(liveCR.Object)
	if err != nil {
		GinkgoWriter.Printf("%s: failed to marshal %s %s/%s: %v\n",
			message, gvk.Kind, namespace, crName, err)

		return
	}

	GinkgoWriter.Printf("%s:\n%s\n", message, string(yamlBytes))
}

// printFARManagerLogs dumps the controller-manager pod-log lines that mention
// the boundary CR, fetched from every replica behind the deployment and
// bounded to the moment just before the CR started being created. FAR runs
// two replicas with leader election, so only the leader reconciles - every
// replica is checked and prefixed with its pod name. Like the CR YAML dump
// this goes to GinkgoWriter: emitted on failure (or with
// -ginkgo.always-emit-ginkgo-writer), quiet on pass. It is reporting
// evidence only - the spec's assertions use the event and the CR invariants,
// never these logs.
func printFARManagerLogs(ctx context.Context, createdTime *metav1.Time, crName string) {
	farDeployment, err := deployment.Pull(
		APIClient, farparams.OperatorDeploymentName, medik8sparams.OperatorNs)
	if err != nil {
		GinkgoWriter.Printf("controller logs: failed to pull the FAR deployment: %v\n", err)

		return
	}

	podList := &corev1.PodList{}
	if err := APIClient.List(ctx, podList,
		client.InNamespace(medik8sparams.OperatorNs),
		client.MatchingLabels(farDeployment.Definition.Spec.Selector.MatchLabels),
	); err != nil {
		GinkgoWriter.Printf("controller logs: failed to list FAR controller pods: %v\n", err)

		return
	}

	for podIdx := range podList.Items {
		pod := &podList.Items[podIdx]
		// The log read is bounded: an unbounded DoRaw can hang teardown
		// indefinitely if the log stream stalls, and this callback runs
		// before the CR deletion and webhook-selector restoration callbacks
		// - a hang here would leave the exclusion in place.
		logCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		logs, logErr := APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).GetLogs(
			pod.Name, &corev1.PodLogOptions{SinceTime: createdTime}).DoRaw(logCtx)
		cancel()
		if logErr != nil {
			GinkgoWriter.Printf("controller logs: failed to get logs from pod %s: %v\n",
				pod.Name, logErr)

			continue
		}

		matching := filterFARLogLinesMentioningCR(string(logs), crName)
		if matching == "" {
			GinkgoWriter.Printf(
				"controller logs: pod %s has no lines mentioning %q or untrusted-namespace handling\n",
				pod.Name, crName)

			continue
		}

		GinkgoWriter.Printf("FAR controller-manager %s, lines mentioning %q:\n%s\n",
			pod.Name, crName, matching)
	}
}

// filterFARLogLinesMentioningCR keeps the pod-log lines that mention the
// boundary CR by name or any untrusted-namespace handling, mirroring the
// SNR, SBR and MDR boundary suites' dump helper.
func filterFARLogLinesMentioningCR(logs, crName string) string {
	var matching []string

	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, crName) ||
			strings.Contains(strings.ToLower(line), "untrusted") {
			matching = append(matching, line)
		}
	}

	return strings.Join(matching, "\n")
}

// bypassFARWebhookForNamespace temporarily changes the namespace selector of
// the named FAR validating webhook so it no longer matches the generated
// test namespace, allowing the boundary CR to reach storage and exercise the
// controller-side Gate. The boundary check lives in the validators only -
// the mutating defaulters carry no trust - so scoping one validating entry
// is enough. The exclusion is surgical: a
// kubernetes.io/metadata.name NotIn expression is appended to the selector's
// existing terms, so every other namespace keeps its current admission
// behavior.
//
// The restoration cleanup is registered before the first mutation: when a
// PATCH is committed but its response is lost, the caller fails the spec
// while the exclusion is still guaranteed to be rolled back - and restoring
// the unmodified selector is an idempotent no-op when the PATCH never
// committed.
func bypassFARWebhookForNamespace(ctx context.Context, webhookName, namespaceName string) error {
	if namespaceName == "" {
		return fmt.Errorf("cannot bypass webhook %q for an empty namespace", webhookName)
	}

	configuration, index, err := findFARWebhookEntry(ctx, webhookName)
	if err != nil {
		return err
	}

	// Deep-copy the original selector: the bypass PATCH decodes the server
	// response into configuration, and with a non-nil selector that decode
	// overwrites the very LabelSelector a plain pointer assignment would
	// alias - the restore would then reapply the bypass selector and leak
	// the exclusion. DeepCopy on a nil selector returns nil, so
	// deployments with no original selector behave exactly as before.
	originalSelector := configuration.Webhooks[index].NamespaceSelector.DeepCopy()
	state := &farWebhookState{
		configuration:    configuration,
		index:            index,
		originalSelector: originalSelector,
	}

	DeferCleanup(func() {
		restoreFARWebhookNamespaceSelector(ctx, webhookName, state)
	})

	selector := originalSelector.DeepCopy()
	if selector == nil {
		selector = &metav1.LabelSelector{}
	}
	selector.MatchExpressions = append(selector.MatchExpressions, metav1.LabelSelectorRequirement{
		Key:      corev1.LabelMetadataName,
		Operator: metav1.LabelSelectorOpNotIn,
		Values:   []string{namespaceName},
	})

	if err := patchFARWebhookNamespaceSelector(ctx, configuration, index, selector); err != nil {
		return err
	}

	GinkgoWriter.Printf("FAR webhook %s temporarily bypassed for namespace %s\n",
		webhookName, namespaceName)

	return nil
}

// restoreFARWebhookNamespaceSelector removes the test-owned exclusion from
// the live webhook selector, retrying within a bounded cleanup window: a
// transient API failure must not leave the namespace exclusion behind,
// because the later generated-namespace deletion cannot remove it. A failure
// that persists through the window fails the spec through the Eventually
// assertion - a leaked exclusion must never pass silently.
//
// The restore re-reads the live selector and removes only the NotIn term the
// bypass added, instead of replacing the whole field with the captured
// snapshot: an administrator can legitimately change another selector term
// while the spec runs, and a whole-field write would silently discard that
// change. When the live selector no longer contains the test's exclusion
// (already restored, or never committed because the bypass PATCH response
// was lost), the restore is a no-op.
func restoreFARWebhookNamespaceSelector(
	ctx context.Context, webhookName string, state *farWebhookState,
) {
	if state == nil || state.configuration == nil {
		return
	}
	_ = webhookName // used in the failure message below

	Eventually(func() error {
		live, index, err := findFARWebhookEntry(ctx, webhookName)
		if err != nil {
			return err
		}

		selector := live.Webhooks[index].NamespaceSelector
		if selector == nil || len(selector.MatchExpressions) == 0 {
			return nil
		}

		kept := make([]metav1.LabelSelectorRequirement, 0, len(selector.MatchExpressions))
		removed := false
		for _, term := range selector.MatchExpressions {
			if isFARBoundaryExclusionTerm(term) {
				removed = true

				continue
			}
			kept = append(kept, term)
		}
		if !removed {
			return nil
		}

		cleaned := &metav1.LabelSelector{
			MatchLabels:      selector.MatchLabels,
			MatchExpressions: kept,
		}

		return patchFARWebhookNamespaceSelector(ctx, live, index, cleaned)
	}, medik8sparams.DefaultTimeout, farparams.DefaultPollInterval).Should(Succeed(),
		"FAR webhook %q namespace selector exclusion must be removed during cleanup", webhookName)
}

// isFARBoundaryExclusionTerm reports whether a selector term is one this
// suite's bypass added: a NotIn expression on the namespace name. The
// bypass only ever appends that exact shape, so any other term - including
// an administrator's legitimate exclusion - is left untouched.
func isFARBoundaryExclusionTerm(term metav1.LabelSelectorRequirement) bool {
	return term.Key == corev1.LabelMetadataName && term.Operator == metav1.LabelSelectorOpNotIn
}

// errFARWebhookNotFound is the sentinel for "the named webhook entry is
// absent from every ValidatingWebhookConfiguration". Callers distinguish it
// from lookup failures with errors.Is: a transient API failure must never be
// mistaken for a deployment mode (a missing boundary webhook means the
// deployed bundle predates the boundary).
var errFARWebhookNotFound = errors.New("FAR admission webhook not found")

// findFARWebhookEntry locates the named FAR admission webhook entry
// dynamically rather than assuming the enclosing ValidatingWebhookConfiguration
// name: on OLM installs OLM derives the configuration from the CSV webhook
// definition. Absence is reported through errFARWebhookNotFound so callers
// can tell it apart from a failed lookup.
func findFARWebhookEntry(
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
		errFARWebhookNotFound, webhookName)
}

// patchFARWebhookNamespaceSelector applies a JSON Patch to one field of one
// webhook entry, avoiding a whole-object update of shared admission state.
func patchFARWebhookNamespaceSelector(
	ctx context.Context,
	configuration *admissionregistrationv1.ValidatingWebhookConfiguration,
	index int,
	selector *metav1.LabelSelector,
) error {
	patch := []farJSONPatchOperation{{
		Op:    "add",
		Path:  "/webhooks/" + strconv.Itoa(index) + "/namespaceSelector",
		Value: selector,
	}}
	patchBytes, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("failed to marshal FAR webhook JSON patch: %w", err)
	}

	if err := APIClient.Patch(
		ctx, configuration, client.RawPatch(types.JSONPatchType, patchBytes),
	); err != nil {
		return fmt.Errorf("failed to patch FAR webhook %q: %w",
			configuration.Webhooks[index].Name, err)
	}

	return nil
}
