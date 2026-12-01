package tests

import (
	"context"
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/nhc-operator/internal/nhcparams"
)

// The NHC specs use SNR as their remediator: most create a NodeHealthCheck that references a
// SelfNodeRemediationTemplate, and several assert on the SelfNodeRemediation CRs the controller
// creates from it. Under WAO every operand CRD is installed with the operator regardless of
// enablement, so a CRD check cannot tell an enabled SNR manager from a disabled one; with SNR
// disabled those specs fail with RemediationTemplateNotFound and their NHCs never reach Enabled.
// This precondition enables both operands before the first spec, so the suite no longer depends
// on the CI step having enabled them out of band.
var _ = BeforeSuite(func() {
	ensureOperandsForNHCSuite()
})

// ensureOperandsForNHCSuite enables the NHC and SNR operands of the WorkloadAvailabilityConfig
// singleton and waits for both to report Available. On a pre-WAO cluster, where the singleton
// does not exist, it changes nothing: the per-operator checks each spec already performs remain
// the gate. Enabling an operand is an installation step, not state a spec created, so nothing is
// disabled afterwards.
func ensureOperandsForNHCSuite() {
	GinkgoHelper()
	ctx := context.Background()

	By("Reading the WorkloadAvailabilityConfig singleton")

	config, err := helpers.GetWAOConfig(ctx, APIClient)
	if err != nil {
		if k8serrors.IsNotFound(err) {
			GinkgoWriter.Printf(
				"WorkloadAvailabilityConfig %q not found: pre-WAO cluster, assuming the operators were "+
					"installed individually\n", medik8sparams.WAOConfigName)

			return
		}

		Fail(fmt.Sprintf("Failed to read the WorkloadAvailabilityConfig: %v", err))
	}

	var missing []string
	for _, operand := range operandsForNHCSuite() {
		enabled, enabledErr := helpers.WAOComponentEnabled(config, operand)
		Expect(enabledErr).ToNot(HaveOccurred(), "Failed to read the intent of operand %s", operand)
		phase, phaseErr := helpers.WAOComponentPhase(config, operand)
		Expect(phaseErr).ToNot(HaveOccurred(), "Failed to read the phase of operand %s", operand)

		if enabled && phase == medik8sparams.WAOPhaseAvailable {
			continue
		}

		missing = append(missing, operand)
	}

	if len(missing) == 0 {
		By("NHC and SNR operands are already enabled and Available")

		return
	}

	By(fmt.Sprintf("Enabling WAO operands %s", strings.Join(missing, ", ")))

	Expect(helpers.EnableWAOComponents(ctx, APIClient, missing...)).To(Succeed(),
		"Failed to enable the WAO operands the NHC suite depends on")

	for _, operand := range missing {
		By(fmt.Sprintf("Waiting for operand %s to report phase Available", operand))

		Eventually(func() (string, error) {
			return operandPhase(operand)
		}, medik8sparams.DefaultTimeout, nhcparams.DefaultPollInterval).
			Should(Equal(medik8sparams.WAOPhaseAvailable),
				"Operand %s did not reach phase Available", operand)
	}
}

// operandsForNHCSuite lists the WAO operands the NHC suite depends on: its own manager and the
// SNR manager whose templates its remediation specs reference.
func operandsForNHCSuite() []string {
	return []string{medik8sparams.WAOComponentNHC, medik8sparams.WAOComponentSNR}
}

// operandPhase reads the observed phase of one operand from the WAO configuration.
func operandPhase(operand string) (string, error) {
	config, err := helpers.GetWAOConfig(context.Background(), APIClient)
	if err != nil {
		return "", err
	}

	return helpers.WAOComponentPhase(config, operand)
}
