package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/pod"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/snr-operator/internal/snrparams"
	"github.com/medik8s/system-tests/tests/snr-operator/internal/snrutils"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// blockRebootCommandsScript makes every command the agent can reboot its
	// node with unusable, by bind mounting /dev/null over it. The mounts live in
	// the mount namespace of the agent container: the host keeps its own
	// commands, and the mounts are gone as soon as the container is.
	//
	// nsenter is the one that matters. The agent image ships no systemctl or
	// reboot, so the agent borrows them, and the shell of its last fallback,
	// from the host through nsenter. The other two are covered in case a build
	// does ship them.
	blockRebootCommandsScript = `set -eu
IFS=:
for dir in $PATH; do
  for tool in nsenter systemctl reboot; do
    if [ -x "$dir/$tool" ]; then mount -n --bind /dev/null "$dir/$tool"; fi
  done
done`

	// verifyRebootCommandsBlockedScript fails while any of those commands can
	// still be executed.
	verifyRebootCommandsBlockedScript = `set -eu
IFS=:
for dir in $PATH; do
  for tool in nsenter systemctl reboot; do
    if [ -x "$dir/$tool" ]; then echo "$dir/$tool is still executable"; exit 1; fi
  done
done`

	// listWatchdogStatesScript prints "name=state" for every watchdog of the node.
	listWatchdogStatesScript = `for dir in /sys/class/watchdog/watchdog*; do
  [ -e "$dir" ] || continue
  echo "${dir##*/}=$(cat "$dir/state" 2>/dev/null || echo unknown)"
done`
)

var _ = Describe("SNR Software Reboot",
	Serial, Ordered, ContinueOnFailure,
	Label(labels.OperatorSNR, snrparams.Label,
		labels.DisruptionDestructive, labels.FrequencyNightly),
	func() {
		var (
			ctx            context.Context
			targetNode     *corev1.Node
			originalConfig map[string]interface{}
		)

		BeforeAll(func() {
			ctx = context.Background()

			By("Verifying the SNR controller-manager deployment is ready")

			snrDeployment, err := deployment.Pull(
				APIClient, snrparams.OperatorDeploymentName, medik8sparams.OperatorNs)
			Expect(err).ToNot(HaveOccurred(), "Failed to get SNR deployment")
			Expect(snrDeployment.IsReady(medik8sparams.DefaultTimeout)).To(BeTrue(),
				"SNR deployment is not Ready")

			By("Verifying the cluster has enough schedulable worker nodes")

			workers, err := helpers.ListSchedulableWorkerNodes(ctx, APIClient)
			Expect(err).ToNot(HaveOccurred(), "Failed to list schedulable worker nodes")

			if len(workers) < snrparams.MinWorkersForSoftwareReboot {
				Skip(fmt.Sprintf("the software reboot spec needs at least %d schedulable worker nodes, found %d",
					snrparams.MinWorkersForSoftwareReboot, len(workers)))
			}

			By("Verifying the SNR agent DaemonSet pods are Running")

			Eventually(
				verifyDSPodsRunning, snrparams.DSPodRestartTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
				"SNR DaemonSet pods must be Running before the software reboot spec starts")

			By("Selecting the worker node to reboot")

			targetNode, err = selectRemediationWorker(ctx, medik8sparams.OperatorNs)
			Expect(err).ToNot(HaveOccurred(), "Failed to select a worker node SNR may reboot")
			GinkgoWriter.Printf("Node under test: %s\n", targetNode.Name)

			By("Verifying the agent container can bind mount over its own commands")

			// Probed before the config is patched: finding this out later would
			// roll every agent in the cluster for a run that then skips.
			if output, execErr := runInAgent(targetNode.Name, "command -v mount"); execErr != nil {
				Skip(fmt.Sprintf("the SNR agent on node %s has no usable mount command, so its reboot commands "+
					"cannot be blocked: %v (output: %q)", targetNode.Name, execErr, output))
			}

			By("Deleting any stale SelfNodeRemediation for the node under test")

			cancelSNRCR(ctx, targetNode.Name)

			By("Reading the reboot settings from the SelfNodeRemediationConfig")

			originalConfig, err = readSNRCFields(ctx, "watchdogFilePath", "isSoftwareRebootEnabled")
			Expect(err).ToNot(HaveOccurred(), "Failed to read SNRC %q", snrparams.SNRConfigName)
		})

		It("Verify the agent reboots its node natively when no reboot command is usable",
			reportxml.ID("2494"),
			Label(labels.TierResiliency, labels.PlatformAny,
				labels.ComponentRemediation, labels.StabilityCandidate), func() {
				DeferCleanup(func() {
					By("DeferCleanup: restoring the original reboot settings")

					applySNRCFields(ctx, originalConfig)
				})

				By("Configuring SNR to use software reboot without a watchdog")

				applySNRCFields(ctx, map[string]interface{}{
					"watchdogFilePath":        snrparams.NonWatchdogDevicePath,
					"isSoftwareRebootEnabled": true,
				})

				By("Asserting the agent reports a reboot capable node without a watchdog")

				Eventually(func() error {
					return verifySoftwareRebootOnly(ctx, targetNode.Name)
				}, medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
					"Node %q must be reboot capable through software reboot only", targetNode.Name)

				By("Verifying no other watchdog is running on the node under test")

				// A watchdog reset changes the boot ID just like the reboot under
				// test, so the spec proves nothing while one is running.
				watchdogs, err := runInAgent(targetNode.Name, listWatchdogStatesScript)
				Expect(err).ToNot(HaveOccurred(), "Failed to list the watchdogs of node %q", targetNode.Name)

				if running := snrutils.WatchdogsNotInactive(watchdogs); len(running) > 0 {
					Skip(fmt.Sprintf("node %s has a watchdog that may reset it: %v", targetNode.Name, running))
				}

				By("Recording the boot ID of the node under test")

				bootID, err := helpers.GetNodeBootIDFromAPI(ctx, APIClient, targetNode.Name)
				Expect(err).ToNot(HaveOccurred(), "Must read the boot ID of node %q", targetNode.Name)
				agentPodName := agentPodNameOnNode(targetNode.Name)

				DeferCleanup(func() {
					By("DeferCleanup: recovering the node under test and its agent")

					recoverSoftwareRebootNode(ctx, targetNode.Name, agentPodName, bootID)
				})

				By("Blocking every reboot command in the agent container")

				output, err := runInAgent(targetNode.Name, blockRebootCommandsScript)
				Expect(err).ToNot(HaveOccurred(),
					"The reboot commands of the agent on node %q must be blocked (output: %q)", targetNode.Name, output)

				By("Asserting no reboot command is usable in the agent container")

				// Without this the agent reboots through the host's systemctl, and
				// the spec passes on a build that has no native reboot at all.
				output, err = runInAgent(targetNode.Name, verifyRebootCommandsBlockedScript)
				Expect(err).ToNot(HaveOccurred(),
					"The agent on node %q must have no usable reboot command (output: %q)", targetNode.Name, output)

				By("Creating a SelfNodeRemediation for the node under test")

				remediation := buildSNRCR("SelfNodeRemediation", targetNode.Name,
					map[string]interface{}{"remediationStrategy": snrparams.SNRTemplateExpectedStrategy})
				Expect(APIClient.Create(ctx, remediation)).To(Succeed(),
					"SelfNodeRemediation %q must be created", targetNode.Name)

				By("Asserting the node under test rebooted")

				Expect(helpers.WaitForNodeReboot(ctx, APIClient, targetNode.Name, bootID,
					snrparams.DefaultPollInterval, snrparams.NodeReadyTimeout, GinkgoWriter.Printf)).To(Succeed(),
					"Node %q must reboot: with no usable reboot command and no watchdog, the agent has to write "+
						"to /proc/sysrq-trigger itself (self-node-remediation PR #385)", targetNode.Name)

				By("Asserting the remediation succeeded")

				Eventually(func() error {
					live := remediation.DeepCopy()
					if getErr := APIClient.Get(ctx, client.ObjectKeyFromObject(live), live); getErr != nil {
						return getErr
					}

					return verifyConditionsByType(live, expectedCondition{
						conditionType: conditionSucceeded, status: "True", reason: "RemediationFinishedSuccessfully",
					})
				}, snrparams.SNRDeletionTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
					"SelfNodeRemediation %q must succeed after the reboot", targetNode.Name)

				By("Asserting the same node is Ready again without remediation taints")

				cleanupSNRCR(targetNode.Name)
				Expect(helpers.WaitForNodeReady(ctx, APIClient, targetNode.Name,
					snrparams.DefaultPollInterval, snrparams.NodeReadyTimeout, GinkgoWriter.Printf)).To(Succeed(),
					"Node %q must return Ready after the reboot", targetNode.Name)
				rebootedNode := &corev1.Node{}
				Expect(APIClient.Get(ctx, client.ObjectKey{Name: targetNode.Name}, rebootedNode)).To(Succeed(),
					"Node %q must be readable after the reboot", targetNode.Name)
				Expect(rebootedNode.UID).To(Equal(targetNode.UID),
					"Node %q must be rebooted, not replaced", targetNode.Name)
				assertSNRRemediationTaintsRemoved(rebootedNode)
			})
	})

// runInAgent runs a shell script in the SNR agent container on the given node and returns its output.
func runInAgent(nodeName, script string) (string, error) {
	agentPod, err := pod.Pull(APIClient, agentPodNameOnNode(nodeName), medik8sparams.OperatorNs)
	if err != nil {
		return "", fmt.Errorf("failed to pull the agent pod on node %s: %w", nodeName, err)
	}

	output, err := agentPod.ExecCommandWithTimeout(
		[]string{"sh", "-c", script}, medik8sparams.DefaultTimeout, snrparams.ManagerContainerName)

	return strings.TrimSpace(output.String()), err
}

// verifySoftwareRebootOnly checks the annotations in which the agent records how it can reboot its
// node: it can, and it has no watchdog to do it with.
func verifySoftwareRebootOnly(ctx context.Context, nodeName string) error {
	node := &corev1.Node{}
	if err := APIClient.Get(ctx, client.ObjectKey{Name: nodeName}, node); err != nil {
		return fmt.Errorf("failed to read node %s: %w", nodeName, err)
	}

	for annotation, expected := range map[string]string{
		snrparams.RebootCapableAnnotation:   "true",
		snrparams.WatchdogTimeoutAnnotation: "0",
	} {
		if actual := node.Annotations[annotation]; actual != expected {
			return fmt.Errorf("node %s has %s=%q, expected %q", nodeName, annotation, actual, expected)
		}
	}

	return nil
}

// readSNRCFields returns the given spec fields of the default SNRC. A field that is not set maps to
// nil, which removes it again when the result is passed to applySNRCFields.
func readSNRCFields(ctx context.Context, fields ...string) (map[string]interface{}, error) {
	snrc := snrcForPatch()
	if err := APIClient.Get(ctx, client.ObjectKeyFromObject(snrc), snrc); err != nil {
		return nil, fmt.Errorf("failed to get default SNRC %q: %w", snrparams.SNRConfigName, err)
	}

	values := make(map[string]interface{}, len(fields))

	for _, field := range fields {
		value, _, err := unstructured.NestedFieldCopy(snrc.Object, "spec", field)
		if err != nil {
			return nil, fmt.Errorf("failed to read spec.%s: %w", field, err)
		}

		values[field] = value
	}

	return values, nil
}

// applySNRCFields sets the given spec fields of the default SNRC and waits until every agent runs
// with them. It does not wait for new agent pods when the fields already have these values, because
// nothing rolls then.
func applySNRCFields(ctx context.Context, desired map[string]interface{}) {
	fields := make([]string, 0, len(desired))
	for field := range desired {
		fields = append(fields, field)
	}

	patch, err := json.Marshal(map[string]interface{}{"spec": desired})
	Expect(err).ToNot(HaveOccurred(), "Failed to marshal the SNRC patch")

	var (
		changed      bool
		prePatchUIDs map[types.UID]bool
	)

	Eventually(func() error {
		current, readErr := readSNRCFields(ctx, fields...)
		if readErr != nil {
			return readErr
		}

		if reflect.DeepEqual(current, desired) {
			return nil
		}

		if !changed {
			prePatchUIDs = collectDSPodUIDs()
			changed = true
		}

		return APIClient.Patch(ctx, snrcForPatch(), client.RawPatch(types.MergePatchType, patch))
	}, medik8sparams.DefaultTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
		"SNRC %q must accept the merge patch %s", snrparams.SNRConfigName, patch)

	Eventually(func() error {
		return verifyDSPodsReplaced(prePatchUIDs)
	}, snrparams.DSPodRestartTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
		"SNR DaemonSet pods must run with the SNRC fields %s", patch)
}

// cancelSNRCR deletes the SelfNodeRemediation of the given node. It first marks the remediation as
// timed out, which lets SNR finalize one that never got to reboot its node.
func cancelSNRCR(ctx context.Context, nodeName string) {
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`,
		nhcTimedOutAnnotationKey, nhcTimedOutAnnotationValue)
	remediation := buildSNRCR("SelfNodeRemediation", nodeName, nil)

	if err := client.IgnoreNotFound(APIClient.Patch(
		ctx, remediation, client.RawPatch(types.MergePatchType, patch))); err != nil {
		GinkgoWriter.Printf("WARNING: failed to cancel SelfNodeRemediation %s: %v\n", nodeName, err)
	}

	cleanupSNRCR(nodeName)
}

// recoverSoftwareRebootNode ends the remediation, gives the node an agent with working reboot
// commands again, and waits for both. The remediation goes first: a new agent would act on it.
func recoverSoftwareRebootNode(ctx context.Context, nodeName, agentPodName, bootID string) {
	cancelSNRCR(ctx, nodeName)

	// A reboot already took the container, and the mounts in it, with it.
	currentBootID, err := helpers.GetNodeBootIDFromAPI(ctx, APIClient, nodeName)
	if err != nil || currentBootID == bootID {
		if agentPod, live := agentPodIsLive(agentPodName); live {
			if _, delErr := agentPod.DeleteAndWait(medik8sparams.DefaultTimeout); delErr != nil {
				GinkgoWriter.Printf("WARNING: failed to delete agent pod %s, whose reboot commands are blocked: %v\n",
					agentPodName, delErr)
			}
		}
	}

	Expect(helpers.WaitForNodeReady(ctx, APIClient, nodeName,
		snrparams.DefaultPollInterval, snrparams.NodeReadyTimeout, GinkgoWriter.Printf)).To(Succeed(),
		"Node %q must be Ready after the software reboot spec", nodeName)
	Eventually(
		verifyDSPodsRunning, snrparams.DSPodRestartTimeout, snrparams.DefaultPollInterval).Should(Succeed(),
		"SNR DaemonSet pods must be Running after the software reboot spec")
}
