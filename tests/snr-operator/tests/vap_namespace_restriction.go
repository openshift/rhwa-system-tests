package tests

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"

	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/snr-operator/internal/snrparams"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// buildSNRNamespaceRestrictionVAP builds the ValidatingAdmissionPolicy that
// restricts SelfNodeRemediation creation to a namespace starting with
// "openshift-workload-availability". Matches the example published at
// https://github.com/medik8s/self-node-remediation/pull/407.
func buildSNRNamespaceRestrictionVAP() *admissionregistrationv1.ValidatingAdmissionPolicy {
	return &admissionregistrationv1.ValidatingAdmissionPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name: snrparams.SNRNamespaceRestrictionVAPName,
		},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicySpec{
			FailurePolicy: ptr.To(admissionregistrationv1.Fail),
			MatchConstraints: &admissionregistrationv1.MatchResources{
				MatchPolicy: ptr.To(admissionregistrationv1.Equivalent),
				ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{
					{
						RuleWithOperations: admissionregistrationv1.RuleWithOperations{
							Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create},
							Rule: admissionregistrationv1.Rule{
								APIGroups:   []string{snrparams.CRDGroup},
								APIVersions: []string{"*"},
								Resources:   []string{"selfnoderemediations"},
							},
						},
					},
				},
			},
			Validations: []admissionregistrationv1.Validation{
				{
					Expression: snrparams.SNRNamespaceRestrictionExpression,
					MessageExpression: "'SelfNodeRemediation can only be created in a namespace starting " +
						"with \"openshift-workload-availability\", not in \"' + request.namespace + '\"'",
					Reason: ptr.To(metav1.StatusReasonForbidden),
				},
			},
		},
	}
}

// buildSNRNamespaceRestrictionVAPBinding builds the ValidatingAdmissionPolicyBinding
// for buildSNRNamespaceRestrictionVAP, enforcing it in Deny mode.
func buildSNRNamespaceRestrictionVAPBinding() *admissionregistrationv1.ValidatingAdmissionPolicyBinding {
	return &admissionregistrationv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name: snrparams.SNRNamespaceRestrictionVAPBindingName,
		},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName:        snrparams.SNRNamespaceRestrictionVAPName,
			ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny},
		},
	}
}

// buildSNRInNamespace builds an unstructured SelfNodeRemediation CR in the
// given namespace, for namespace-restriction policy tests.
func buildSNRInNamespace(name, namespace string) *unstructured.Unstructured {
	snr := &unstructured.Unstructured{}
	snr.SetGroupVersionKind(snrGVK)
	snr.SetName(name)
	snr.SetNamespace(namespace)

	return snr
}

// deleteClusterScopedAndWait deletes a cluster-scoped object by name and
// waits for it to be fully gone, tolerating IsNotFound at every step.
func deleteClusterScopedAndWait(ctx context.Context, obj client.Object, name string) {
	Eventually(func() error {
		getErr := APIClient.Get(ctx, types.NamespacedName{Name: name}, obj)
		if k8serrors.IsNotFound(getErr) {
			return nil
		}

		if getErr != nil {
			return getErr
		}

		deleteErr := APIClient.Delete(ctx, obj)
		if k8serrors.IsNotFound(deleteErr) {
			return nil
		}

		return deleteErr
	}, medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
		"cleanup of %T %q must succeed", obj, name)
}

var _ = Describe(
	"SNR Namespace-Restriction ValidatingAdmissionPolicy",
	Ordered,
	ContinueOnFailure,
	Label(labels.OperatorSNR), func() {
		BeforeAll(func() {
			By("Verify SNR controller deployment is ready before running VAP-dependent tests")

			snrDeployment, err := deployment.Pull(
				APIClient, snrparams.OperatorDeploymentName, medik8sparams.OperatorNs)
			Expect(err).ToNot(HaveOccurred(), "Failed to get SNR deployment")
			Expect(snrDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
				"SNR deployment is not Ready")

			By("Removing any stale namespace-restriction VAP/VAPB from a previous run")

			deleteClusterScopedAndWait(context.TODO(), &admissionregistrationv1.ValidatingAdmissionPolicyBinding{},
				snrparams.SNRNamespaceRestrictionVAPBindingName)
			deleteClusterScopedAndWait(context.TODO(), &admissionregistrationv1.ValidatingAdmissionPolicy{},
				snrparams.SNRNamespaceRestrictionVAPName)

			By("Creating the SelfNodeRemediation namespace-restriction ValidatingAdmissionPolicy and binding")

			Expect(APIClient.Create(context.TODO(), buildSNRNamespaceRestrictionVAP())).To(Succeed(),
				"Failed to create ValidatingAdmissionPolicy %q", snrparams.SNRNamespaceRestrictionVAPName)
			Expect(APIClient.Create(context.TODO(), buildSNRNamespaceRestrictionVAPBinding())).To(Succeed(),
				"Failed to create ValidatingAdmissionPolicyBinding %q", snrparams.SNRNamespaceRestrictionVAPBindingName)
		})

		AfterAll(func() {
			By("Removing the namespace-restriction VAP/VAPB created in BeforeAll")

			deleteClusterScopedAndWait(context.TODO(), &admissionregistrationv1.ValidatingAdmissionPolicyBinding{},
				snrparams.SNRNamespaceRestrictionVAPBindingName)
			deleteClusterScopedAndWait(context.TODO(), &admissionregistrationv1.ValidatingAdmissionPolicy{},
				snrparams.SNRNamespaceRestrictionVAPName)
		})

		It("Verify SelfNodeRemediation creation outside openshift-workload-availability is rejected",
			reportxml.ID("2348"),
			Label(labels.TierAcceptance, labels.DisruptionNonDestructive,
				labels.PlatformAny, labels.FrequencyPresubmit,
				labels.ComponentWebhook, labels.StabilityCandidate), func() {
				By("Attempting to dry-run create a SelfNodeRemediation CR outside openshift-workload-availability")

				deniedSNR := buildSNRInNamespace(snrparams.SNRTestNodeName, snrparams.SNRNamespaceRestrictionDeniedNamespace)
				err := APIClient.Create(context.TODO(), deniedSNR, client.DryRunAll)
				Expect(err).To(HaveOccurred(),
					"Creating a SelfNodeRemediation in namespace %q should be rejected",
					snrparams.SNRNamespaceRestrictionDeniedNamespace)
				Expect(err.Error()).To(ContainSubstring(
					fmt.Sprintf(snrparams.SNRNamespaceRestrictionDenyMessageFmt,
						snrparams.SNRNamespaceRestrictionDeniedNamespace)),
					"Error should mention the namespace-restriction policy's deny message")

				By("Verifying a SelfNodeRemediation CR can still be dry-run created inside openshift-workload-availability")

				allowedSNR := buildSNRInNamespace(snrparams.SNRTestNodeName, medik8sparams.OperatorNs)
				Expect(APIClient.Create(context.TODO(), allowedSNR, client.DryRunAll)).To(Succeed(),
					"Creating a SelfNodeRemediation in namespace %q should still be allowed",
					medik8sparams.OperatorNs)
			})
	})
