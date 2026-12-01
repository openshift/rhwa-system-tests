package tests

import (
	"context"
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	configv1 "github.com/openshift/api/config/v1"

	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/infrastructure"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/pod"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/snr-operator/internal/snrparams"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var _ = Describe(
	"SNR Post Deployment tests",
	Ordered,
	ContinueOnFailure,
	Label(labels.OperatorSNR), func() {
		BeforeAll(func() {
			By("Get SNR deployment object and verify readiness")

			snrDeployment, err := deployment.Pull(
				APIClient, snrparams.OperatorDeploymentName, medik8sparams.OperatorNs)
			Expect(err).ToNot(HaveOccurred(), "Failed to get SNR deployment")
			Expect(snrDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(), "SNR deployment is not Ready")
		})

		It("Verify SNR resources are installed and running",
			reportxml.ID("54205"),
			Label(labels.TierSmoke, labels.DisruptionNonDestructive,
				labels.PlatformAny, labels.FrequencyPresubmit,
				labels.ComponentDaemonSet), func() {
				By("Verifying SelfNodeRemediationConfig exists")

				snrcObj := &unstructured.Unstructured{}
				snrcObj.SetGroupVersionKind(schema.GroupVersionKind{
					Group:   snrparams.CRDGroup,
					Version: snrparams.CRDVersion,
					Kind:    "SelfNodeRemediationConfig",
				})
				err := APIClient.Get(context.TODO(),
					client.ObjectKey{
						Name:      snrparams.SNRConfigName,
						Namespace: medik8sparams.OperatorNs,
					},
					snrcObj)
				Expect(err).ToNot(HaveOccurred(),
					"SelfNodeRemediationConfig %q not found", snrparams.SNRConfigName)

				By("Verifying SNR DaemonSet pods are running")

				dsListOptions := metav1.ListOptions{
					LabelSelector: snrparams.DaemonSetPodLabelSelector,
				}

				Eventually(func() error {
					dsPods, listErr := pod.List(APIClient, medik8sparams.OperatorNs, dsListOptions)
					if listErr != nil {
						return fmt.Errorf("failed to list SNR DaemonSet pods: %w", listErr)
					}

					if len(dsPods) == 0 {
						return fmt.Errorf("no SNR DaemonSet pods found")
					}

					running := helpers.FilterRunningPods(dsPods)
					if len(running) != len(dsPods) {
						readySet := make(map[string]struct{}, len(running))
						for _, ready := range running {
							readySet[ready.Object.Name] = struct{}{}
						}

						var notReady []string

						for _, candidate := range dsPods {
							if _, ok := readySet[candidate.Object.Name]; !ok {
								notReady = append(notReady, candidate.Object.Name)
							}
						}

						return fmt.Errorf("expected %d running and ready pods, got %d; not ready: %s",
							len(dsPods), len(running), strings.Join(notReady, ", "))
					}

					return nil
				}, medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
					"SNR DaemonSet pods are not all running and ready")

				By("Verifying SNR DaemonSet pods do not set hostPort (KSV024)")

				Expect(verifyDSPodsNoHostPort()).To(Succeed(),
					"SNR DaemonSet pods should not expose hostPort per pod security standard")

				By("Verifying SNR controller-manager pods are running")

				ctrlListOptions := metav1.ListOptions{
					LabelSelector: snrparams.OperatorControllerPodLabelSelector,
				}
				_, err = pod.WaitForAllPodsInNamespaceRunning(
					APIClient,
					medik8sparams.OperatorNs,
					medik8sparams.DefaultTimeout,
					ctrlListOptions,
				)
				Expect(err).ToNot(HaveOccurred(), "SNR controller pods are not running")
			})

		It("RHWA-1984: Verify SNR DaemonSet containers set readOnlyRootFilesystem (KSV014)",
			reportxml.ID("1984"),
			Label(labels.TierSmoke, labels.DisruptionNonDestructive,
				labels.PlatformAny, labels.FrequencyPresubmit,
				labels.ComponentDaemonSet), func() {
				By("Waiting for SNR DaemonSet pods to be running")

				Eventually(verifyDSPodsRunning,
					medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
					"SNR DaemonSet pods are not all running and ready")

				By("Verifying SNR DaemonSet containers set readOnlyRootFilesystem (KSV014)")

				Expect(verifyDSPodsReadOnlyRootFilesystem()).To(Succeed(),
					"SNR DaemonSet containers must set securityContext.readOnlyRootFilesystem=true "+
						"per DAST finding KSV014 (AVD-KSV-0014)")
			})

		It("Verify only Automatic remediation template exists",
			reportxml.ID("71010"),
			Label(labels.TierSmoke, labels.DisruptionNonDestructive,
				labels.PlatformAny, labels.FrequencyPresubmit,
				labels.ComponentController), func() {
				By("Verifying Automatic SelfNodeRemediationTemplate exists")

				automaticTemplate := &unstructured.Unstructured{}
				automaticTemplate.SetGroupVersionKind(schema.GroupVersionKind{
					Group:   snrparams.CRDGroup,
					Version: snrparams.CRDVersion,
					Kind:    "SelfNodeRemediationTemplate",
				})
				err := APIClient.Get(context.TODO(),
					client.ObjectKey{
						Name:      snrparams.SNRTemplateName,
						Namespace: medik8sparams.OperatorNs,
					},
					automaticTemplate)
				Expect(err).ToNot(HaveOccurred(),
					"Automatic SelfNodeRemediationTemplate %q not found", snrparams.SNRTemplateName)

				By("Verifying remediation strategy is Automatic")

				strategy, found, err := unstructured.NestedString(
					automaticTemplate.Object,
					"spec", "template", "spec", "remediationStrategy")
				Expect(err).ToNot(HaveOccurred(), "Failed to get remediationStrategy field")
				Expect(found).To(BeTrue(), "remediationStrategy field not found in template spec")
				Expect(strategy).To(Equal(snrparams.SNRTemplateExpectedStrategy),
					"Expected remediationStrategy %q, got %q",
					snrparams.SNRTemplateExpectedStrategy, strategy)

				By("Verifying unsupported templates do not exist")

				for _, unsupported := range snrparams.UnsupportedTemplateNames {
					tmpl := &unstructured.Unstructured{}
					tmpl.SetGroupVersionKind(schema.GroupVersionKind{
						Group:   snrparams.CRDGroup,
						Version: snrparams.CRDVersion,
						Kind:    "SelfNodeRemediationTemplate",
					})
					err := APIClient.Get(context.TODO(),
						client.ObjectKey{
							Name:      unsupported,
							Namespace: medik8sparams.OperatorNs,
						},
						tmpl)
					Expect(k8serrors.IsNotFound(err)).To(BeTrue(),
						"Unsupported template %q should not exist", unsupported)
				}
			})

		It("Verify SNR controller manager has correct number of replicas",
			reportxml.ID("70705"),
			Label(labels.TierSmoke, labels.DisruptionNonDestructive,
				labels.PlatformAny, labels.FrequencyPresubmit,
				labels.ComponentController), func() {
				By("Checking cluster topology for replica validation")

				infraConfig, err := infrastructure.Pull(APIClient)
				Expect(err).ToNot(HaveOccurred(), "Failed to pull infrastructure configuration")

				if infraConfig.Object.Status.ControlPlaneTopology == configv1.SingleReplicaTopologyMode {
					Skip("Skipping replica validation on SNO (Single Node OpenShift) cluster")
				}

				By("Verifying controller replicas on multi-node cluster")

				Eventually(func() error {
					liveDeploy, pullErr := deployment.Pull(
						APIClient, snrparams.OperatorDeploymentName, medik8sparams.OperatorNs)
					if pullErr != nil {
						return fmt.Errorf("failed to pull deployment: %w", pullErr)
					}

					if liveDeploy.Object.Spec.Replicas == nil {
						return fmt.Errorf("deployment replicas is nil")
					}

					if *liveDeploy.Object.Spec.Replicas != snrparams.ExpectedReplicas {
						return fmt.Errorf("expected %d replica(s), found %d",
							snrparams.ExpectedReplicas, *liveDeploy.Object.Spec.Replicas)
					}

					if liveDeploy.Object.Status.ReadyReplicas != snrparams.ExpectedReplicas {
						return fmt.Errorf("expected %d ready replica(s), found %d",
							snrparams.ExpectedReplicas, liveDeploy.Object.Status.ReadyReplicas)
					}

					return nil
				}, medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
					"SNR controller replicas not matching expected count")
			})
	})
