package tests

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type bpnWriterProgress struct {
	device           bpnProbeDevice
	claim            *corev1.PersistentVolumeClaim
	writes           uint64
	advanced         bool
	lastAdvance      time.Time
	lastSample       time.Time
	baselineRequired bool
}

func (test *bpnFixture) writerChecksRequired() bool {
	switch strings.TrimPrefix(test.caseID, "RHWA-2092-") {
	case "02", "05", "08", "09", "11", "20":
		return true
	}

	return false
}

func (test *bpnFixture) recoveryWriterChecksRequired() bool {
	return test.writerChecksRequired() || test.caseID == "RHWA-2092-17E"
}

func (test *bpnFixture) resolveWriter(
	ctx context.Context, index int,
) (bpnProbeDevice, *corev1.PersistentVolumeClaim, error) {
	ctx, cancel := context.WithTimeout(ctx, sbrparams.BPNAPICall)
	defer cancel()
	pods, err := APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).List(ctx, metav1.ListOptions{})
	if err != nil {
		return bpnProbeDevice{}, nil, err
	}

	return test.resolveWriterFromPods(ctx, index, pods.Items)
}

func (test *bpnFixture) resolveWriterFromPods(
	ctx context.Context, index int, pods []corev1.Pod,
) (bpnProbeDevice, *corev1.PersistentVolumeClaim, error) {
	ctx, cancel := context.WithTimeout(ctx, sbrparams.BPNAPICall)
	defer cancel()
	node := test.nodes[index]
	device, name, err := bpnFindWriterProbe(pods, test.name, node.initial.Name)
	if err != nil {
		return bpnProbeDevice{}, nil, err
	}
	if err := bpnSingleWriter(pods, device.pod, name); err != nil {
		return bpnProbeDevice{}, nil, err
	}
	if device.pod.Labels[bpnConfigUIDLabel] != string(test.config.GetUID()) {
		return bpnProbeDevice{}, nil, fmt.Errorf("writer Pod %s has a different configuration UID", device.pod.Name)
	}
	owner := metav1.GetControllerOf(device.pod)
	if owner == nil || owner.Kind != "DaemonSet" {
		return bpnProbeDevice{}, nil, fmt.Errorf("writer Pod %s requires a DaemonSet owner", device.pod.Name)
	}
	daemon, err := APIClient.AppsV1Interface.DaemonSets(device.pod.Namespace).Get(ctx, owner.Name, metav1.GetOptions{})
	if err != nil {
		return bpnProbeDevice{}, nil, err
	}
	if daemon.UID != owner.UID || daemon.Labels[bpnConfigUIDLabel] != string(test.config.GetUID()) {
		return bpnProbeDevice{}, nil, fmt.Errorf(
			"writer DaemonSet %s has a different owner or configuration UID", daemon.Name)
	}
	claim, err := APIClient.CoreV1Interface.PersistentVolumeClaims(device.pod.Namespace).
		Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return bpnProbeDevice{}, nil, err
	}
	if err := bpnValidateWriterClaim(claim, device.pod); err != nil {
		return bpnProbeDevice{}, nil, err
	}
	volume, err := APIClient.CoreV1Interface.PersistentVolumes().Get(ctx, claim.Spec.VolumeName, metav1.GetOptions{})
	if err != nil {
		return bpnProbeDevice{}, nil, err
	}
	if volume.Spec.ClaimRef == nil || volume.Spec.ClaimRef.UID != claim.UID ||
		volume.Spec.ClaimRef.Name != claim.Name || volume.Spec.ClaimRef.Namespace != claim.Namespace {
		return bpnProbeDevice{}, nil, fmt.Errorf("PV %s does not bind claim %s UID %s", volume.Name, claim.Name, claim.UID)
	}
	device.host = node.host

	return device, claim, nil
}

func bpnSingleWriter(pods []corev1.Pod, writer *corev1.Pod, claimName string) error {
	for _, pod := range pods {
		if pod.Namespace != writer.Namespace || pod.UID == writer.UID ||
			pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, volume := range pod.Spec.Volumes {
			if claim := volume.PersistentVolumeClaim; claim != nil && claim.ClaimName == claimName && !claim.ReadOnly {
				return fmt.Errorf("pod %s has another writable reference to writer claim %s", pod.Name, claimName)
			}
		}
	}

	return nil
}

func bpnValidateWriterClaim(claim *corev1.PersistentVolumeClaim, pod *corev1.Pod) error {
	if !metav1.IsControlledBy(claim, pod) || claim.UID == "" || claim.Status.Phase != corev1.ClaimBound ||
		claim.Spec.VolumeName == "" || !slices.Contains(claim.Spec.AccessModes, corev1.ReadWriteMany) ||
		claim.Spec.VolumeMode == nil || *claim.Spec.VolumeMode != corev1.PersistentVolumeBlock {
		return fmt.Errorf(
			"claim %s requires the writer Pod owner, Bound phase, RWX access, Block mode and a PV", claim.Name)
	}

	return nil
}

func (test *bpnFixture) refreshWriterProgress(ctx context.Context, indices ...int) error {
	if !test.recoveryWriterChecksRequired() {
		return nil
	}
	if test.writers == nil {
		test.writers = map[int]*bpnWriterProgress{}
	}
	if len(indices) == 0 {
		indices = test.writerIndices()
	}
	for _, index := range indices {
		device, claim, err := test.resolveWriter(ctx, index)
		if err != nil {
			return err
		}
		previous := test.writers[index]
		if previous != nil && previous.claim.UID == claim.UID && bpnSameProbeBinding(&previous.device, &device) {
			continue
		}
		if err := device.resolve(ctx); err != nil {
			return err
		}
		writes, err := device.completedWrites(ctx)
		if err != nil {
			return err
		}
		test.writers[index] = &bpnWriterProgress{
			device: device, claim: claim, writes: writes, lastAdvance: time.Now(), lastSample: time.Now(),
		}
		AddReportEntry("bpn-writer-binding", map[string]interface{}{
			"node": device.pod.Spec.NodeName, "podUID": device.pod.UID,
			"claim": claim.Name, "claimUID": claim.UID, "pv": claim.Spec.VolumeName,
			"disk": device.disk, "diskseq": device.diskSeq, "image": device.image,
		}, ReportEntryVisibilityNever)
	}

	return test.checkWriterProgressWithin(ctx, indices...)
}

func (test *bpnFixture) writerIndices() []int {
	if test.caseID == "RHWA-2092-17E" {
		return []int{0}
	}

	return test.workerIndices()
}

func (test *bpnFixture) checkWriterProgress() error {
	if len(test.writers) == 0 && !test.writerChecksRequired() {
		return nil
	}

	return test.checkWriterProgressWithin(test.ctx)
}

func (test *bpnFixture) checkWriterProgressWithin(ctx context.Context, indices ...int) error {
	if len(indices) == 0 {
		indices = test.writerIndices()
	}
	failures := make([]error, len(indices))
	var pending sync.WaitGroup
	for position, index := range indices {
		pending.Go(func() { failures[position] = test.checkWriterDevice(ctx, index) })
	}
	pending.Wait()

	return errors.Join(failures...)
}

func (test *bpnFixture) checkWriterDevice(ctx context.Context, index int) error {
	writer := test.writers[index]
	if writer == nil {
		return fmt.Errorf("node %s has no writer baseline", test.nodes[index].initial.Name)
	}
	current := writer.device
	if err := current.resolve(ctx); err != nil {
		return err
	}
	if current.disk != writer.device.disk || current.diskSeq != writer.device.diskSeq ||
		current.image != writer.device.image {
		return fmt.Errorf("writer Pod %s has a different block mapping", writer.device.pod.Name)
	}
	if err := writer.device.directRead(ctx); err != nil {
		return err
	}
	writes, err := writer.device.completedWrites(ctx)
	if err != nil {
		return err
	}
	if err := writer.record(writes, time.Now()); err != nil {
		return fmt.Errorf("writer Pod %s UID %s claim %s UID %s device %s diskseq %s: %w",
			writer.device.pod.Name, writer.device.pod.UID, writer.claim.Name, writer.claim.UID,
			writer.device.disk, writer.device.diskSeq, err)
	}
	AddReportEntry("bpn-writer-progress", map[string]interface{}{
		"at": time.Now(), "podUID": writer.device.pod.UID, "claimUID": writer.claim.UID,
		"disk": writer.device.disk, "diskseq": writer.device.diskSeq, "completedWrites": writes,
	}, ReportEntryVisibilityNever)

	return nil
}

func (writer *bpnWriterProgress) record(writes uint64, now time.Time) error {
	if writer.baselineRequired {
		writer.writes, writer.lastAdvance, writer.lastSample = writes, now, now
		writer.baselineRequired = false

		return fmt.Errorf("the writer requires an increase after its new baseline")
	}
	// A gap reports once and the sample baseline moves to the current read, so
	// later observations measure from this point. A late count above the saved
	// baseline becomes the recovery baseline but never fresh progress. A lower
	// late count keeps the saved baseline, so the decrease check still applies.
	gap := now.Sub(writer.lastSample)
	writer.lastSample = now
	if gap > sbrparams.BPNIOTimeout+sbrparams.BPNEvaluationInterval {
		if writes > writer.writes {
			writer.writes = writes
		}

		return fmt.Errorf("the writer observation has a gap longer than the I/O observation bound")
	}
	if writes < writer.writes {
		return fmt.Errorf("the writer completed write count decreased")
	}
	if writes > writer.writes {
		writer.writes, writer.lastAdvance, writer.advanced = writes, now, true
	}
	if !writer.advanced || now.Sub(writer.lastAdvance) > sbrparams.BPNIOTimeout+sbrparams.BPNEvaluationInterval {
		return fmt.Errorf("the writer requires fresh completed writes")
	}

	return nil
}

func (test *bpnFixture) resetWriterProgress() {
	for _, writer := range test.writers {
		writer.advanced, writer.baselineRequired = false, true
	}
}

func (test *bpnFixture) waitForWriterProgress() {
	Eventually(func() error {
		if err := test.checkNodeIdentities(); err != nil {
			return bpnRetryResult(err)
		}

		return bpnRetryResult(test.refreshWriterProgress(test.ctx))
	}, sbrparams.BPNAgentReady, sbrparams.BPNPoll).Should(Succeed(),
		"Each writer must bind its own Block claim and complete fresh I/O")
}

func (test *bpnFixture) beginWriterObservation() {
	if !test.writerChecksRequired() {
		return
	}
	test.resetWriterProgress()
	Eventually(test.checkWriterProgress, sbrparams.BPNFaultReady, sbrparams.BPNPoll).Should(Succeed(),
		"Each writer must complete fresh I/O before the observation interval starts")
}
