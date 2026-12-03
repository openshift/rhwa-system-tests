package tests

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/watch"
)

const (
	bpnCleanupObservedReason = "WorkloadCleanupObserved"
	bpnWaitCompletedReason   = "OutOfServiceWaitCompleted"
	bpnPeerCordonTaint       = "sbr.medik8s.io/peer-cordon"
)

func bpnAcceptance(request *unstructured.Unstructured) (string, time.Time, error) {
	conditions, _, err := unstructured.NestedSlice(request.Object, "status", "conditions")
	if err != nil {
		return "", time.Time{}, err
	}
	for _, item := range conditions {
		condition, ok := item.(map[string]interface{})
		if !ok || condition["type"] != "Accepted" || condition["status"] != "True" {
			continue
		}
		reason, _ := condition["reason"].(string)
		value, _ := condition["lastTransitionTime"].(string)
		acceptedAt, err := time.Parse(time.RFC3339Nano, value)
		if err != nil || acceptedAt.IsZero() || (reason != "TargetConfirmedCordon" && reason != "PeerConfirmedCordon") {
			return "", time.Time{}, fmt.Errorf(
				"CR Accepted=True must retain its actor reason and nonzero lastTransitionTime",
			)
		}

		return reason, acceptedAt, nil
	}

	return "", time.Time{}, fmt.Errorf("CR %s has no Accepted=True condition", request.GetUID())
}

func bpnHasTerminalReport(request *unstructured.Unstructured) bool {
	for _, name := range []string{"FencingSucceeded", "Succeeded", "Ready", "Processing", "FencingInProgress"} {
		for _, status := range []string{"True", "False"} {
			reason, found := bpnConditionReason(request, name, status)
			if found && (reason == bpnCleanupObservedReason || reason == bpnWaitCompletedReason) {
				return true
			}
		}
	}

	return bpnConditionTrue(request, "FencingSucceeded") || bpnConditionTrue(request, "Succeeded")
}

func bpnCheckOOSPolicySuccess(request *unstructured.Unstructured) (string, error) {
	if _, _, err := bpnCleanupTimes(request); err != nil {
		return "", err
	}
	terminalReason, _ := bpnConditionReason(request, "FencingSucceeded", "True")
	if terminalReason != bpnCleanupObservedReason && terminalReason != bpnWaitCompletedReason {
		return "", fmt.Errorf("CR %s has an invalid fencing success reason %q", request.GetUID(), terminalReason)
	}

	for _, expected := range []struct{ name, status string }{
		{"Succeeded", "True"},
		{"Ready", "True"},
		{"Processing", "False"},
		{"FencingInProgress", "False"},
	} {
		reason, found := bpnConditionReason(request, expected.name, expected.status)
		if !found || reason != terminalReason {
			return "", fmt.Errorf(
				"CR %s must report %s=%s with reason %s", request.GetUID(), expected.name, expected.status,
				terminalReason,
			)
		}
	}

	return terminalReason, nil
}

func bpnOOSPolicyEvidence(
	samples []helpers.RecorderObservation[*unstructured.Unstructured], request *unstructured.Unstructured,
	node *corev1.Node, from, publishedBy time.Time,
) (bpnCleanupEvidence, error) {
	for _, sample := range samples {
		if sample.UID != request.GetUID() || sample.At.Before(from) || sample.At.After(publishedBy) ||
			sample.EventType == watch.Deleted || sample.Object.GetDeletionTimestamp() != nil {
			continue
		}
		if err := bpnRequestIdentity(sample.Object, request, node); err != nil {
			return bpnCleanupEvidence{}, err
		}
		start, deadline, err := bpnCleanupTimes(sample.Object)
		if err != nil {
			continue
		}
		if _, _, err := bpnAcceptance(sample.Object); err != nil {
			return bpnCleanupEvidence{}, bpnPermanentError{err}
		}

		return bpnCleanupEvidence{startedAt: start, deadline: deadline, publishedAt: sample.At, result: sample.Object}, nil
	}

	return bpnCleanupEvidence{}, fmt.Errorf("no timely OOS confirmation for CR UID %s", request.GetUID())
}

func bpnCheckOOSDelay(request *unstructured.Unstructured, delay time.Duration) error {
	_, acceptedAt, err := bpnAcceptance(request)
	if err != nil {
		return err
	}
	confirmedAt, _, err := bpnCleanupTimes(request)
	if err != nil {
		return err
	}
	if confirmedAt.Before(acceptedAt.Add(delay)) {
		return fmt.Errorf("CR status.oosConfirmedAt precedes acceptance plus peerOOSDelay")
	}

	return nil
}

func bpnCheckAcceptanceNode(request *unstructured.Unstructured, node *corev1.Node) error {
	reason, _, err := bpnAcceptance(request)
	if err != nil {
		return err
	}
	if reason == "TargetConfirmedCordon" && node.Spec.Unschedulable {
		return nil
	}
	if reason == "PeerConfirmedCordon" {
		for _, taint := range node.Spec.Taints {
			if taint.Key == bpnPeerCordonTaint && taint.Value == string(request.GetUID()) &&
				taint.Effect == corev1.TaintEffectNoSchedule {
				return nil
			}
		}
	}

	return fmt.Errorf("node %s lacks the restriction named by CR acceptance reason %s", node.Name, reason)
}

func (test *bpnFixture) waitForOOSPolicySuccess(
	request *unstructured.Unstructured, from time.Time,
) bpnCleanupEvidence {
	evidence := test.waitForOOSConfirmation(request, from)
	test.waitForTerminalCleanup(request, evidence)

	return evidence
}

func (test *bpnFixture) waitForOOSConfirmation(request *unstructured.Unstructured, from time.Time) bpnCleanupEvidence {
	GinkgoHelper()
	acceptedAt := test.waitForAcceptance(request, from, false)
	due := acceptedAt.Add(test.peerOOSDelay)

	return test.waitForOOSPolicySuccessBy(request, from, due.Add(sbrparams.BPNPublish))
}

func (test *bpnFixture) waitForOOSPolicySuccessBy(
	request *unstructured.Unstructured, from, publishedBy time.Time,
) bpnCleanupEvidence {
	GinkgoHelper()
	var evidence bpnCleanupEvidence
	test.waitForAPICheck(bpnReplayWait(publishedBy),
		"The original CR must confirm OOS after its acceptance delay",
		func(_ context.Context) error {
			var err error
			evidence, err = bpnOOSPolicyEvidence(test.crRecorder.Snapshot().Observations,
				request, test.nodes[0].initial, from, publishedBy,
			)
			if err != nil {
				return err
			}
			nodeUID, _, _ := unstructured.NestedString(evidence.result.Object, "status", "nodeUID")
			configUID, _, _ := unstructured.NestedString(evidence.result.Object, "status", "configUID")
			if nodeUID != string(test.nodes[0].initial.UID) || configUID != string(test.config.GetUID()) {
				return bpnPermanentError{fmt.Errorf("OOS confirmation must name the original Node and configuration UIDs")}
			}
			if err := bpnCheckOOSDelay(evidence.result, test.peerOOSDelay); err != nil {
				return bpnPermanentError{err}
			}

			return nil
		},
	)
	taintFrom := from
	if test.adminAdded {
		taintFrom = test.baseline
	}
	test.waitForRecordedOutOfServiceTaint(taintFrom, publishedBy)
	for _, sample := range test.nodes[0].recorder.Snapshot().Observations {
		if sample.UID == test.nodes[0].initial.UID && !sample.At.Before(taintFrom) && !sample.At.After(publishedBy) &&
			bpnOutOfService(sample.Object) == "nodeshutdown:NoExecute" {
			evidence.taintAt = sample.At
			evidence.taintObservedAt = sample.At
			for _, taint := range sample.Object.Spec.Taints {
				if taint.Key == corev1.TaintNodeOutOfService && taint.Value == "nodeshutdown" &&
					taint.Effect == corev1.TaintEffectNoExecute &&
					taint.TimeAdded != nil {
					evidence.taintAt = taint.TimeAdded.Time
					evidence.taintProtocol = true
				}
			}

			break
		}
	}
	Expect(evidence.taintAt.IsZero()).To(BeFalse(), "The Node recorder must retain the exact OOS taint")
	observedThrough := evidence.publishedAt
	if evidence.taintObservedAt.After(observedThrough) {
		observedThrough = evidence.taintObservedAt
	}
	test.waitForCompleteAPIHistory(from, observedThrough, false)
	_, acceptedAt, err := bpnAcceptance(evidence.result)
	Expect(err).NotTo(HaveOccurred())
	Expect(bpnOOSTimingHistory(test.nodes[0].recorder.Snapshot().Observations, test.nodes[0].initial,
		from, observedThrough, acceptedAt.Add(test.peerOOSDelay), test.adminAdded, request)).To(Succeed())
	Expect(bpnCleanupHistory(test.crRecorder.Snapshot().Observations,
		request, test.nodes[0].initial, evidence),
	).To(Succeed())

	return evidence
}

func (test *bpnFixture) waitForTerminalCleanup(request *unstructured.Unstructured, evidence bpnCleanupEvidence) string {
	GinkgoHelper()
	publishedBy := evidence.deadline.Add(sbrparams.BPNPublish)
	var terminalAt time.Time
	var terminalReason string
	test.waitForAPICheck(bpnReplayWait(publishedBy),
		"The active CR must report success on observed cleanup or at the OOS deadline",
		func(_ context.Context) error {
			samples := test.crRecorder.Snapshot().Observations
			if err := bpnCleanupHistory(samples, request, test.nodes[0].initial, evidence); err != nil {
				return bpnPermanentError{err}
			}
			for _, sample := range samples {
				if sample.UID != request.GetUID() || sample.At.Before(evidence.publishedAt) ||
					sample.At.After(publishedBy) {
					continue
				}
				if sample.EventType == watch.Deleted || sample.Object.GetDeletionTimestamp() != nil {
					return bpnPermanentError{fmt.Errorf("CR deletion prevents terminal success evidence")}
				}
				if reason, found := bpnConditionReason(sample.Object, "FencingSucceeded", "True"); found {
					terminalReason = reason
					terminalAt = sample.At

					return nil
				}
			}

			return fmt.Errorf("CR %s has no timely terminal success update", request.GetUID())
		},
	)
	test.waitForCompleteAPIHistory(evidence.publishedAt, terminalAt, false)
	Expect(
		bpnTaintAtTerminal(test.nodes[0].recorder.Snapshot().Observations, test.nodes[0].initial, terminalAt, evidence),
	).To(Succeed())
	_, acceptedAt, err := bpnAcceptance(evidence.result)
	Expect(err).NotTo(HaveOccurred())
	Expect(bpnOOSTimingHistory(test.nodes[0].recorder.Snapshot().Observations, test.nodes[0].initial,
		evidence.publishedAt, terminalAt, acceptedAt.Add(test.peerOOSDelay), test.adminAdded, request)).To(Succeed())
	// Replay later CR updates to catch a peer replacing the first terminal result.
	DeferCleanup(func() error {
		return bpnCleanupHistory(test.crRecorder.Snapshot().Observations, request, test.nodes[0].initial, evidence)
	})

	return terminalReason
}

func (test *bpnFixture) waitForPeerDeadlinePreserved(
	request *unstructured.Unstructured,
	from, restoreStartedAt, apiConfirmedAt time.Time,
) bpnCleanupEvidence {
	GinkgoHelper()
	var first *unstructured.Unstructured
	for _, sample := range test.crRecorder.Snapshot().Observations {
		if sample.UID == request.GetUID() && bpnConditionTrue(sample.Object, "Accepted") {
			first = sample.Object

			break
		}
	}
	Expect(first).NotTo(BeNil(), "The recorder must retain the first acceptance")
	reason, acceptedAt, err := bpnAcceptance(first)
	Expect(err).NotTo(HaveOccurred())
	Expect(reason).To(Equal("PeerConfirmedCordon"))
	publishedBy, err := bpnPeerDeadlineWindow(acceptedAt, restoreStartedAt, apiConfirmedAt, test.peerOOSDelay)
	Expect(err).NotTo(HaveOccurred())
	evidence := test.waitForOOSPolicySuccessBy(request, from, publishedBy)
	Expect(evidence.startedAt.Before(restoreStartedAt.Add(test.peerOOSDelay))).To(BeTrue())
	test.waitForTerminalCleanup(request, evidence)

	return evidence
}

func bpnRetainedPodEvent(event *corev1.Event, request *unstructured.Unstructured) bool {
	return event.InvolvedObject.UID == request.GetUID() && event.InvolvedObject.Kind == "StorageBasedRemediation" &&
		(event.Reason == "WorkloadsRemain" || event.Reason == "WorkloadObservationIncomplete") &&
		(strings.Contains(event.Message, "Pod") || strings.Contains(event.Message, "pod"))
}

func (test *bpnFixture) waitForRetainedPodEvent(request *unstructured.Unstructured, evidence bpnCleanupEvidence) {
	GinkgoHelper()
	test.waitForAPICheck(
		sbrparams.BPNPublish,
		"The peer must report the retained Pod for the original CR UID",
		func(ctx context.Context) error {
			events, err := APIClient.CoreV1Interface.Events(request.GetNamespace()).
				List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.uid=" + string(request.GetUID())})
			if err != nil {
				return err
			}
			for _, event := range events.Items {
				if bpnRetainedPodEvent(&event, request) {
					return nil
				}
			}

			return fmt.Errorf(
				"CR %s has no WorkloadsRemain Event for Pods after OOS at %s",
				request.GetUID(),
				evidence.startedAt,
			)
		},
	)
}

func bpnAcceptanceEvidence(
	samples []helpers.RecorderObservation[*unstructured.Unstructured],
	nodes []helpers.RecorderObservation[*corev1.Node],
	request *unstructured.Unstructured,
	node *corev1.Node,
	configUID string,
	from time.Time,
	peerOnly bool,
) (time.Time, error) {
	for _, sample := range samples {
		if sample.UID != request.GetUID() || sample.At.Before(from) || sample.EventType == watch.Deleted {
			continue
		}
		reason, acceptedAt, err := bpnAcceptance(sample.Object)
		if err != nil {
			continue
		}
		if err := bpnRequestIdentity(sample.Object, request, node); err != nil {
			return time.Time{}, err
		}
		savedNodeUID, _, _ := unstructured.NestedString(sample.Object.Object, "status", "nodeUID")
		savedConfigUID, _, _ := unstructured.NestedString(sample.Object.Object, "status", "configUID")
		if savedNodeUID != string(node.UID) || savedConfigUID != configUID {
			return time.Time{}, bpnPermanentError{
				fmt.Errorf("accepted CR must name the original Node and configuration UIDs"),
			}
		}
		if peerOnly && reason != "PeerConfirmedCordon" {
			return time.Time{}, bpnPermanentError{fmt.Errorf("first acceptance reason is %s", reason)}
		}
		if reason == "PeerConfirmedCordon" &&
			acceptedAt.Before(request.GetCreationTimestamp().Add(sbrparams.BPNPeerCordonDelay)) {
			return time.Time{}, bpnPermanentError{fmt.Errorf("peer acceptance precedes creation plus peerCordonDelay")}
		}
		if bpnAcceptanceNodeHistory(nodes, sample.Object, node, from) == nil {
			return acceptedAt, nil
		}

		return time.Time{}, fmt.Errorf("the first acceptance lacks its exact Node restriction")
	}

	return time.Time{}, fmt.Errorf("no qualifying acceptance observed for CR %s", request.GetUID())
}

func (test *bpnFixture) waitForAcceptance(request *unstructured.Unstructured, from time.Time, peerOnly bool) time.Time {
	GinkgoHelper()
	var acceptedAt time.Time
	test.waitForAPICheck(
		sbrparams.BPNRequestCreate,
		"The original CR must retain acceptance and its Node restriction",
		func(_ context.Context) error {
			var err error
			acceptedAt, err = bpnAcceptanceEvidence(
				test.crRecorder.Snapshot().Observations,
				test.nodes[0].recorder.Snapshot().Observations,
				request,
				test.nodes[0].initial,
				string(test.config.GetUID()),
				from,
				peerOnly,
			)

			return err
		},
	)

	return acceptedAt
}

func (test *bpnFixture) waitForPeerAcceptance(
	request *unstructured.Unstructured, from time.Time,
) time.Time {
	return test.waitForAcceptance(request, from, true)
}

func (test *bpnFixture) checkEarlyDeletionHistory(request *unstructured.Unstructured,
	evidence bpnCleanupEvidence,
) error {
	return bpnEarlyDeletionHistory(test.crRecorder.Snapshot().Observations, request, test.nodes[0].initial, evidence)
}

func bpnEarlyDeletionHistory(
	samples []helpers.RecorderObservation[*unstructured.Unstructured],
	request *unstructured.Unstructured,
	node *corev1.Node,
	evidence bpnCleanupEvidence,
) error {
	if err := bpnCleanupHistory(samples, request, node, evidence); err != nil {
		return err
	}
	for _, sample := range samples {
		if sample.UID == request.GetUID() && sample.EventType != watch.Deleted && bpnHasTerminalReport(sample.Object) {
			return fmt.Errorf("15A must delete the CR before terminal success")
		}
	}

	return nil
}

func bpnOOSTimingHistory(
	samples []helpers.RecorderObservation[*corev1.Node], target *corev1.Node, from, through, due time.Time,
	preserveAdmin bool, request *unstructured.Unstructured,
) error {
	for _, sample := range samples {
		if sample.UID != target.UID || sample.At.Before(from) || sample.At.After(through) {
			continue
		}
		if bpnOutOfService(sample.Object) != "nodeshutdown:NoExecute" {
			continue
		}
		if preserveAdmin {
			owner, err := bpnParseRemediationOwnerAnnotation(sample.Object)
			if err != nil {
				return err
			}
			if owner.OOSOwnerUID == request.GetUID() {
				return fmt.Errorf("CR acquired ownership of the administrator OOS taint")
			}

			continue
		}
		for _, taint := range sample.Object.Spec.Taints {
			if taint.Key != "node.kubernetes.io/out-of-service" || taint.Value != "nodeshutdown" ||
				taint.Effect != corev1.TaintEffectNoExecute {
				continue
			}
			if taint.TimeAdded != nil && taint.TimeAdded.Time.Before(due) {
				return fmt.Errorf("node OOS TimeAdded precedes acceptance plus peerOOSDelay")
			}
			if taint.TimeAdded == nil && sample.At.Before(due) {
				return fmt.Errorf(
					"INCONCLUSIVE: OOS preceded the API deadline without a taint timestamp or clock offset bound",
				)
			}
		}
	}

	return nil
}

func bpnPeerDeadlineWindow(
	acceptedAt, restoreStartedAt, apiConfirmedAt time.Time,
	delay time.Duration,
) (time.Time, error) {
	due := acceptedAt.Add(delay)
	if !apiConfirmedAt.Before(due) {
		return time.Time{}, fmt.Errorf(
			"INCONCLUSIVE: target API access did not return before the original OOS deadline",
		)
	}
	publishedBy := due.Add(sbrparams.BPNPublish)
	if !publishedBy.Before(restoreStartedAt.Add(delay)) {
		return time.Time{}, fmt.Errorf("INCONCLUSIVE: original and restarted OOS windows overlap")
	}

	return publishedBy, nil
}

func bpnTaintAtTerminal(
	samples []helpers.RecorderObservation[*corev1.Node],
	node *corev1.Node,
	terminalAt time.Time, evidence bpnCleanupEvidence,
) error {
	// The CR watch can deliver early success before the Node watch delivers the first exact taint.
	if evidence.taintObservedAt.After(terminalAt) {
		if evidence.taintProtocol && !evidence.taintAt.After(terminalAt) {
			return nil
		}

		return fmt.Errorf("INCONCLUSIVE: the Node and CR watches cannot establish the OOS taint at terminal success")
	}
	var latest *corev1.Node
	var latestAt time.Time
	for _, sample := range samples {
		if sample.UID == node.UID && !sample.At.After(terminalAt) && (latest == nil || !sample.At.Before(latestAt)) {
			latest = sample.Object
			latestAt = sample.At
		}
	}
	if latest == nil || bpnOutOfService(latest) != "nodeshutdown:NoExecute" {
		return fmt.Errorf("the original Node must retain exact OOS at terminal success")
	}

	return nil
}

func bpnAcceptanceNodeHistory(samples []helpers.RecorderObservation[*corev1.Node],
	request *unstructured.Unstructured, node *corev1.Node, from time.Time,
) error {
	var baseline *corev1.Node
	var baselineAt time.Time
	for _, sample := range samples {
		if sample.UID != node.UID {
			continue
		}
		if !sample.At.After(from) && (baseline == nil || !sample.At.Before(baselineAt)) {
			baseline = sample.Object
			baselineAt = sample.At
		}
	}
	if baseline != nil && bpnCheckAcceptanceNode(request, baseline) == nil {
		return nil
	}
	for _, sample := range samples {
		if sample.UID == node.UID && sample.At.After(from) && bpnCheckAcceptanceNode(request, sample.Object) == nil {
			return nil
		}
	}

	return fmt.Errorf("the first acceptance lacks its exact Node restriction")
}
