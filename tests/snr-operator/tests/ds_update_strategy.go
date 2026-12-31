package tests

import (
	"context"
	"encoding/json"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"

	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/snr-operator/internal/snrparams"

	appsv1 "k8s.io/api/apps/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var _ = Describe(
	"SNR custom DS update strategy tests",
	Ordered,
	ContinueOnFailure,
	Label(labels.OperatorSNR), func() {
		BeforeAll(func() {
			By("Verify SNR deployment is ready")

			snrDeployment, err := deployment.Pull(
				APIClient, snrparams.OperatorDeploymentName, medik8sparams.OperatorNs)
			Expect(err).ToNot(HaveOccurred(), "Failed to get SNR deployment")
			Expect(snrDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
				"SNR deployment is not Ready")

			By("Skip when the SNRC CRD does not carry customDsUpdateStrategy yet")

			if !snrcCRDHasCustomDsUpdateStrategy() {
				Skip(fmt.Sprintf(
					"SelfNodeRemediationConfig CRD has no %q field; requires an SNR build carrying medik8s/self-node-remediation#388",
					snrparams.CustomDsUpdateStrategyField))
			}
		})

		Context("when customDsUpdateStrategy is set on the SNRC", func() {
			It("Verify customDsUpdateStrategy propagates to the agent DaemonSet and unset restores the default",
				reportxml.ID("2487"),
				Label(labels.TierAcceptance, labels.DisruptionNonDestructive,
					labels.PlatformAny, labels.FrequencyWeekly,
					labels.ComponentController, labels.StabilityCandidate), func() {
					By("Reading current SNRC to preserve the original customDsUpdateStrategy")

					snrc := &unstructured.Unstructured{}
					snrc.SetGroupVersionKind(snrcGVK)
					err := APIClient.Get(context.TODO(),
						client.ObjectKey{
							Name:      snrparams.SNRConfigName,
							Namespace: medik8sparams.OperatorNs,
						},
						snrc)
					Expect(err).ToNot(HaveOccurred(),
						"Failed to get default SNRC %q", snrparams.SNRConfigName)
					originalStrategy, originalFound, fieldErr := unstructured.NestedMap(
						snrc.Object, "spec", snrparams.CustomDsUpdateStrategyField)
					Expect(fieldErr).ToNot(HaveOccurred(),
						"Failed to read %s from SNRC", snrparams.CustomDsUpdateStrategyField)

					DeferCleanup(func() {
						By("DeferCleanup: restoring the original customDsUpdateStrategy")

						var restorePatch []byte

						if originalFound {
							strategyJSON, marshalErr := json.Marshal(originalStrategy)
							Expect(marshalErr).ToNot(HaveOccurred(),
								"Failed to marshal original strategy for restore patch")
							restorePatch = []byte(fmt.Sprintf(`{"spec":{%q:%s}}`,
								snrparams.CustomDsUpdateStrategyField, strategyJSON))
						} else {
							// Field was absent -- use null to remove it via merge patch
							restorePatch = []byte(fmt.Sprintf(`{"spec":{%q:null}}`,
								snrparams.CustomDsUpdateStrategyField))
						}

						Eventually(func() error {
							return APIClient.Patch(context.TODO(),
								snrcForPatch(),
								client.RawPatch(types.MergePatchType, restorePatch))
						}, medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
							"Failed to restore original customDsUpdateStrategy on SNRC")

						By("DeferCleanup: waiting for DS pods to be running after restore")

						Eventually(
							verifyDSPodsRunning, snrparams.DSPodRestartTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
							"SNR DaemonSet pods must be running after strategy restore")
					})

					By("Patching SNRC with a RollingUpdate strategy using a percentage maxUnavailable")

					rollingPatch := []byte(fmt.Sprintf(
						`{"spec":{%q:{"type":"RollingUpdate","rollingUpdate":{"maxUnavailable":%q,"maxSurge":0}}}}`,
						snrparams.CustomDsUpdateStrategyField, snrparams.CustomDsTestMaxUnavailable))
					err = APIClient.Patch(context.TODO(),
						snrcForPatch(),
						client.RawPatch(types.MergePatchType, rollingPatch))
					Expect(err).ToNot(HaveOccurred(),
						"Failed to patch SNRC with RollingUpdate customDsUpdateStrategy")

					By("Waiting for the agent DaemonSet to carry the RollingUpdate strategy")

					Eventually(func() error {
						return verifyAgentDSStrategy(
							appsv1.RollingUpdateDaemonSetStrategyType,
							intstr.FromString(snrparams.CustomDsTestMaxUnavailable))
					}, medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
						"Agent DS must carry RollingUpdate with maxUnavailable %s",
						snrparams.CustomDsTestMaxUnavailable)

					By("Patching SNRC with the OnDelete strategy")

					onDeletePatch := []byte(fmt.Sprintf(
						`{"spec":{%q:{"type":"OnDelete","rollingUpdate":null}}}`,
						snrparams.CustomDsUpdateStrategyField))
					err = APIClient.Patch(context.TODO(),
						snrcForPatch(),
						client.RawPatch(types.MergePatchType, onDeletePatch))
					Expect(err).ToNot(HaveOccurred(),
						"Failed to patch SNRC with OnDelete customDsUpdateStrategy")

					By("Waiting for the agent DaemonSet to carry the OnDelete strategy")

					Eventually(func() error {
						return verifyAgentDSStrategy(
							appsv1.OnDeleteDaemonSetStrategyType, intstr.IntOrString{})
					}, medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
						"Agent DS must carry the OnDelete strategy")

					By("Unsetting customDsUpdateStrategy on the SNRC")

					unsetPatch := []byte(fmt.Sprintf(`{"spec":{%q:null}}`,
						snrparams.CustomDsUpdateStrategyField))
					err = APIClient.Patch(context.TODO(),
						snrcForPatch(),
						client.RawPatch(types.MergePatchType, unsetPatch))
					Expect(err).ToNot(HaveOccurred(),
						"Failed to unset customDsUpdateStrategy on SNRC")

					By("Waiting for the agent DaemonSet to return to the default strategy")

					Eventually(func() error {
						return verifyAgentDSStrategy(
							appsv1.RollingUpdateDaemonSetStrategyType,
							intstr.FromInt(snrparams.CustomDsDefaultMaxUnavailable))
					}, medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
						"Agent DS must return to RollingUpdate with maxUnavailable %d after unset",
						snrparams.CustomDsDefaultMaxUnavailable)

					By("Verifying the agent DS pods stayed running throughout")

					Expect(verifyDSPodsRunning()).To(Succeed(),
						"SNR DaemonSet pods must be running after strategy changes")
				})
		})

		Context("when customDsUpdateStrategy carries invalid values", func() {
			It("Verify the admission webhook rejects invalid customDsUpdateStrategy values",
				reportxml.ID("2487"),
				Label(labels.TierAcceptance, labels.DisruptionNonDestructive,
					labels.PlatformAny, labels.FrequencyPresubmit,
					labels.ComponentWebhook, labels.StabilityCandidate), func() {
					invalidCases := []struct {
						name        string
						strategy    string
						expectedErr string
					}{
						{
							name:        "a type that is neither RollingUpdate nor OnDelete",
							strategy:    `{"type":"Recreate"}`,
							expectedErr: snrparams.CustomDsInvalidTypeErrMsg,
						},
						{
							name:        "a rollingUpdate block combined with OnDelete",
							strategy:    `{"type":"OnDelete","rollingUpdate":{"maxUnavailable":1}}`,
							expectedErr: snrparams.CustomDsOnDeleteRollingUpdateErrMsg,
						},
						{
							name:        "an integer maxSurge above zero",
							strategy:    `{"type":"RollingUpdate","rollingUpdate":{"maxSurge":1}}`,
							expectedErr: snrparams.CustomDsMaxSurgeErrMsg,
						},
						{
							name:        "a percentage maxSurge above zero",
							strategy:    `{"type":"RollingUpdate","rollingUpdate":{"maxSurge":"10%"}}`,
							expectedErr: snrparams.CustomDsMaxSurgeErrMsg,
						},
						{
							name:        "a zero maxUnavailable",
							strategy:    `{"type":"RollingUpdate","rollingUpdate":{"maxUnavailable":0}}`,
							expectedErr: snrparams.CustomDsMaxUnavailableNonPositiveErrMsg,
						},
						{
							name:        "a negative integer maxUnavailable",
							strategy:    `{"type":"RollingUpdate","rollingUpdate":{"maxUnavailable":-1}}`,
							expectedErr: snrparams.CustomDsMaxUnavailableNonPositiveErrMsg,
						},
						{
							name:        "a negative percentage maxUnavailable",
							strategy:    `{"type":"RollingUpdate","rollingUpdate":{"maxUnavailable":"-5%"}}`,
							expectedErr: snrparams.CustomDsMaxUnavailableNonPositiveErrMsg,
						},
						{
							name:        "a percentage maxUnavailable above 100",
							strategy:    `{"type":"RollingUpdate","rollingUpdate":{"maxUnavailable":"150%"}}`,
							expectedErr: snrparams.CustomDsMaxUnavailablePercentErrMsg,
						},
					}

					for _, invalidCase := range invalidCases {
						By(fmt.Sprintf("Rejecting %s", invalidCase.name))

						invalidPatch := []byte(fmt.Sprintf(`{"spec":{%q:%s}}`,
							snrparams.CustomDsUpdateStrategyField, invalidCase.strategy))
						err := APIClient.Patch(context.TODO(),
							snrcForPatch(),
							client.RawPatch(types.MergePatchType, invalidPatch))
						Expect(err).To(HaveOccurred(),
							"Patching SNRC with %s must be rejected", invalidCase.name)
						Expect(err.Error()).To(ContainSubstring(invalidCase.expectedErr),
							"Rejection for %s must name the violated constraint", invalidCase.name)
					}

					By("Verifying the stored SNRC was not modified by the rejected patches")

					snrc := &unstructured.Unstructured{}
					snrc.SetGroupVersionKind(snrcGVK)
					err := APIClient.Get(context.TODO(),
						client.ObjectKey{
							Name:      snrparams.SNRConfigName,
							Namespace: medik8sparams.OperatorNs,
						},
						snrc)
					Expect(err).ToNot(HaveOccurred(),
						"Failed to get default SNRC %q", snrparams.SNRConfigName)
					storedStrategy, storedFound, fieldErr := unstructured.NestedMap(
						snrc.Object, "spec", snrparams.CustomDsUpdateStrategyField)
					Expect(fieldErr).ToNot(HaveOccurred(),
						"Failed to read %s from SNRC", snrparams.CustomDsUpdateStrategyField)

					if storedFound {
						storedType, _, _ := unstructured.NestedString(
							storedStrategy, "type")
						Expect(storedType).To(BeElementOf("", "RollingUpdate", "OnDelete"),
							"Stored customDsUpdateStrategy must not carry a rejected type")
					}
				})
		})
	})

// snrcCRDHasCustomDsUpdateStrategy reports whether the storage version of the
// SelfNodeRemediationConfig CRD declares the customDsUpdateStrategy spec
// field. Absent means the installed SNR build predates
// medik8s/self-node-remediation#388 and the strategy specs must Skip.
func snrcCRDHasCustomDsUpdateStrategy() bool {
	snrCRD := &apiextensionsv1.CustomResourceDefinition{}
	err := APIClient.Get(context.TODO(),
		client.ObjectKey{Name: snrparams.SNRCRDName},
		snrCRD)
	Expect(err).ToNot(HaveOccurred(), "Failed to get CRD %q", snrparams.SNRCRDName)

	for _, ver := range snrCRD.Spec.Versions {
		if !ver.Storage {
			continue
		}

		specProps := ver.Schema.OpenAPIV3Schema.Properties["spec"].Properties
		_, exists := specProps[snrparams.CustomDsUpdateStrategyField]

		return exists
	}

	return false
}

// verifyAgentDSStrategy checks the agent DaemonSet's updateStrategy type and,
// for RollingUpdate, its maxUnavailable. Pass the zero intstr.IntOrString to
// skip the maxUnavailable check (OnDelete has no rollingUpdate block).
func verifyAgentDSStrategy(
	expectedType appsv1.DaemonSetUpdateStrategyType, expectedMaxUnavailable intstr.IntOrString,
) error {
	agentDS := &appsv1.DaemonSet{}
	err := APIClient.Get(context.TODO(),
		client.ObjectKey{
			Name:      snrparams.AgentDaemonSetName,
			Namespace: medik8sparams.OperatorNs,
		},
		agentDS)
	if err != nil {
		return fmt.Errorf("failed to get agent DaemonSet %q: %w",
			snrparams.AgentDaemonSetName, err)
	}

	if agentDS.Spec.UpdateStrategy.Type != expectedType {
		return fmt.Errorf("agent DS updateStrategy type: expected %q, got %q",
			expectedType, agentDS.Spec.UpdateStrategy.Type)
	}

	if expectedType != appsv1.RollingUpdateDaemonSetStrategyType {
		return nil
	}

	rollingUpdate := agentDS.Spec.UpdateStrategy.RollingUpdate
	if rollingUpdate == nil || rollingUpdate.MaxUnavailable == nil {
		return fmt.Errorf("agent DS rollingUpdate.maxUnavailable is unset, expected %s",
			expectedMaxUnavailable.String())
	}

	if rollingUpdate.MaxUnavailable.String() != expectedMaxUnavailable.String() {
		return fmt.Errorf("agent DS maxUnavailable: expected %s, got %s",
			expectedMaxUnavailable.String(), rollingUpdate.MaxUnavailable.String())
	}

	return nil
}
