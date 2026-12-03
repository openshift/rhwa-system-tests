package tests

import (
	"testing"
	"time"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
)

func TestBPNAcceptanceRequiresActorAndTimestamp(t *testing.T) {
	request, _, observedAt := bpnNewSBRWithIncompleteCleanup()
	for _, reason := range []string{"TargetConfirmedCordon", "PeerConfirmedCordon", "OtherReason", ""} {
		t.Run(reason, func(t *testing.T) {
			current := request.DeepCopy()
			_ = unstructured.SetNestedSlice(
				current.Object,
				[]interface{}{
					map[string]interface{}{
						"type":               "Accepted",
						"status":             "True",
						"reason":             reason,
						"lastTransitionTime": observedAt.Format(time.RFC3339Nano),
					},
				},
				"status",
				"conditions",
			)
			gotReason, gotAt, err := bpnAcceptance(current)
			valid := reason == "TargetConfirmedCordon" || reason == "PeerConfirmedCordon"
			if (err == nil) != valid || (valid && (gotReason != reason || !gotAt.Equal(observedAt))) {
				t.Fatalf("acceptance = %s %s %v", gotReason, gotAt, err)
			}
		})
	}
}

func TestBPNAcceptanceRequiresExactPeerTaint(t *testing.T) {
	request, node, observedAt := bpnNewSBRWithIncompleteCleanup()
	_ = unstructured.SetNestedSlice(
		request.Object,
		[]interface{}{
			map[string]interface{}{
				"type":               "Accepted",
				"status":             "True",
				"reason":             "PeerConfirmedCordon",
				"lastTransitionTime": observedAt.Format(time.RFC3339Nano),
			},
		},
		"status",
		"conditions",
	)
	for _, uid := range []string{string(request.GetUID()), "other-request", ""} {
		node.Spec.Taints = []corev1.Taint{{Key: bpnPeerCordonTaint, Value: uid, Effect: corev1.TaintEffectNoSchedule}}
		if (bpnCheckAcceptanceNode(request, node) == nil) != (uid == string(request.GetUID())) {
			t.Fatalf("unexpected peer taint result for UID %q", uid)
		}
	}
}

func TestBPNConfirmationRetainsFirstAcceptance(t *testing.T) {
	request, node, observedAt := bpnNewSBRWithIncompleteCleanup()
	_ = unstructured.SetNestedSlice(
		request.Object,
		[]interface{}{
			map[string]interface{}{
				"type":               "Accepted",
				"status":             "True",
				"reason":             "PeerConfirmedCordon",
				"lastTransitionTime": observedAt.Add(-time.Minute).Format(time.RFC3339Nano),
			},
		},
		"status",
		"conditions",
	)
	changed := request.DeepCopy()
	_ = unstructured.SetNestedSlice(
		changed.Object,
		[]interface{}{
			map[string]interface{}{
				"type":               "Accepted",
				"status":             "True",
				"reason":             "TargetConfirmedCordon",
				"lastTransitionTime": observedAt.Add(-time.Minute).Format(time.RFC3339Nano),
			},
		},
		"status",
		"conditions",
	)
	samples := []helpers.RecorderObservation[*unstructured.Unstructured]{
		bpnSBRModifiedObservation(request, observedAt),
		bpnSBRModifiedObservation(changed, observedAt.Add(time.Second)),
		bpnSBRModifiedObservation(request, observedAt.Add(2*time.Second)),
	}
	if bpnCleanupHistory(
		samples,
		request,
		node,
		bpnCleanupEvidence{startedAt: observedAt, deadline: observedAt.Add(5 * time.Minute)},
	) == nil {
		t.Fatal("a temporary acceptance change must fail")
	}
}

func TestBPNOOSRejectsEarlyTaintOrAdministratorOwnership(t *testing.T) {
	request, node, due := bpnNewSBRWithIncompleteCleanup()
	for _, test := range []struct {
		name                string
		offset              time.Duration
		admin, owner, valid bool
	}{
		{name: "early", offset: -time.Second},
		{name: "deadline", valid: true},
		{name: "late", offset: time.Second, valid: true},
		{name: "administrator taint", offset: -time.Minute, admin: true, valid: true},
		{name: "administrator taint acquired", admin: true, owner: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			current := node.DeepCopy()
			added := metav1.NewTime(due.Add(test.offset))
			current.Spec.Taints = []corev1.Taint{
				{
					Key:       "node.kubernetes.io/out-of-service",
					Value:     "nodeshutdown",
					Effect:    corev1.TaintEffectNoExecute,
					TimeAdded: &added,
				},
			}
			if test.owner {
				current.Annotations = map[string]string{
					bpnOwnerAnnotation: `{"oosOwnerUID":"` + string(request.GetUID()) + `"}`,
				}
			}
			samples := []helpers.RecorderObservation[*corev1.Node]{
				{Object: current, UID: node.UID, At: due.Add(time.Second), EventType: watch.Modified},
			}
			err := bpnOOSTimingHistory(
				samples,
				node,
				due.Add(-time.Minute),
				due.Add(time.Minute),
				due,
				test.admin,
				request,
			)
			if (err == nil) != test.valid {
				t.Fatalf("OOS check error = %v, expected valid=%t", err, test.valid)
			}
		})
	}
}

func TestBPNRetainedPodEventRequiresCRUIDAndPodKind(t *testing.T) {
	request, _, _ := bpnNewSBRWithIncompleteCleanup()
	for _, test := range []struct {
		uid, reason, message string
		valid                bool
	}{
		{uid: string(request.GetUID()), reason: "WorkloadsRemain", message: "Pods: 1", valid: true},
		{uid: "other", reason: "WorkloadsRemain", message: "Pods: 1"},
		{uid: string(request.GetUID()), reason: "WorkloadObservationIncomplete", message: "Pods", valid: true},
		{uid: string(request.GetUID()), reason: "WorkloadsRemain", message: "VolumeAttachments: 1"},
	} {
		event := &corev1.Event{
			InvolvedObject: corev1.ObjectReference{UID: request.GetUID(), Kind: "StorageBasedRemediation"},
			Reason:         test.reason,
			Message:        test.message,
		}
		event.InvolvedObject.UID = types.UID(test.uid)
		if bpnRetainedPodEvent(event, request) != test.valid {
			t.Fatalf("unexpected retained Pod event result: %+v", test)
		}
	}
}

func TestBPNOOSConfirmationUsesConfiguredAcceptanceDelay(t *testing.T) {
	for _, delay := range []time.Duration{time.Minute, 5 * time.Minute} {
		for _, offset := range []time.Duration{-time.Second, 0, time.Second} {
			request, _, confirmedAt := bpnNewSBRWithIncompleteCleanup()
			acceptedAt := confirmedAt.Add(-delay).Add(-offset)
			_ = unstructured.SetNestedSlice(
				request.Object,
				[]interface{}{
					map[string]interface{}{
						"type":               "Accepted",
						"status":             "True",
						"reason":             "PeerConfirmedCordon",
						"lastTransitionTime": acceptedAt.Format(time.RFC3339Nano),
					},
				},
				"status",
				"conditions",
			)
			if (bpnCheckOOSDelay(request, delay) == nil) != (offset >= 0) {
				t.Fatalf("delay %s offset %s accepted an incorrect OOS confirmation", delay, offset)
			}
		}
	}
}

func TestBPNPeerDeadlineWindowDistinguishesRestartedTimer(t *testing.T) {
	acceptedAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	delay := 5 * time.Minute
	for _, example := range []struct {
		name               string
		restore, confirmed time.Duration
		valid              bool
	}{
		{name: "distinct original deadline", restore: 2 * time.Minute, confirmed: 3 * time.Minute, valid: true},
		{name: "overlapping windows", restore: time.Second, confirmed: time.Minute},
		{name: "API confirmation observedAt original deadline", restore: 2 * time.Minute, confirmed: delay},
		{name: "late API confirmation", restore: 2 * time.Minute, confirmed: delay + time.Second},
	} {
		t.Run(example.name, func(t *testing.T) {
			publishedBy, err := bpnPeerDeadlineWindow(
				acceptedAt,
				acceptedAt.Add(example.restore),
				acceptedAt.Add(example.confirmed),
				delay,
			)
			if (err == nil) != example.valid {
				t.Fatalf("deadline window = %s %v", publishedBy, err)
			}
			if example.valid &&
				(!publishedBy.Before(acceptedAt.Add(example.restore+delay)) || publishedBy.Before(acceptedAt.Add(delay))) {
				t.Fatal("window must cover the original deadline and end before a restarted deadline")
			}
		})
	}
}

func TestBPNTerminalTaintUsesEarlierStableNodeSample(t *testing.T) {
	_, node, observedAt := bpnNewSBRWithIncompleteCleanup()
	tainted := node.DeepCopy()
	tainted.Spec.Taints = []corev1.Taint{
		{Key: corev1.TaintNodeOutOfService, Value: "nodeshutdown", Effect: corev1.TaintEffectNoExecute},
	}
	samples := []helpers.RecorderObservation[*corev1.Node]{
		{At: observedAt, UID: node.UID, Object: tainted},
		{At: observedAt.Add(10 * time.Minute), UID: node.UID, Object: node},
	}
	if err := bpnTaintAtTerminal(samples, node, observedAt.Add(5*time.Minute), bpnCleanupEvidence{}); err != nil {
		t.Fatal(err)
	}
	samples = append(
		samples,
		helpers.RecorderObservation[*corev1.Node]{At: observedAt.Add(time.Minute), UID: node.UID, Object: node},
	)
	if bpnTaintAtTerminal(samples, node, observedAt.Add(5*time.Minute), bpnCleanupEvidence{}) == nil {
		t.Fatal("removal before terminal success must fail")
	}
}

func TestBPNEarlySuccessBeforeNodeWatchDelivery(t *testing.T) {
	_, node, terminal := bpnNewSBRWithIncompleteCleanup()
	evidence := bpnCleanupEvidence{
		taintObservedAt: terminal.Add(time.Second), taintAt: terminal.Add(-time.Second), taintProtocol: true,
	}
	if err := bpnTaintAtTerminal(nil, node, terminal, evidence); err != nil {
		t.Fatal(err)
	}
	evidence.taintProtocol = false
	if bpnTaintAtTerminal(nil, node, terminal, evidence) == nil {
		t.Fatal("a later watch delivery alone cannot establish when the peer applied OOS")
	}
}

func TestBPNPeerAcceptanceChecksConfigurationUID(t *testing.T) {
	request, node, observedAt := bpnNewSBRWithIncompleteCleanup()
	_ = unstructured.SetNestedSlice(
		request.Object,
		[]interface{}{
			map[string]interface{}{
				"type":               "Accepted",
				"status":             "True",
				"reason":             "PeerConfirmedCordon",
				"lastTransitionTime": observedAt.Format(time.RFC3339Nano),
			},
		},
		"status",
		"conditions",
	)
	node.Spec.Taints = []corev1.Taint{
		{Key: bpnPeerCordonTaint, Value: string(request.GetUID()), Effect: corev1.TaintEffectNoSchedule},
	}
	samples := []helpers.RecorderObservation[*unstructured.Unstructured]{bpnSBRModifiedObservation(request, observedAt)}
	nodes := []helpers.RecorderObservation[*corev1.Node]{{Object: node, UID: node.UID, At: observedAt}}
	for _, configUID := range []string{"config-original", "other-config"} {
		_, err := bpnAcceptanceEvidence(samples, nodes, request, node, configUID, observedAt, true)
		if (err == nil) != (configUID == "config-original") {
			t.Fatalf("config UID %s: %v", configUID, err)
		}
	}
}

func TestBPNPodEvictionDistinguishesCallbackOrderFromProtocolOrder(t *testing.T) {
	start := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	original := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "pod-original"}}
	for _, example := range []struct {
		name     string
		protocol bool
		deleted  time.Duration
		valid    bool
	}{
		{name: "ordered callbacks", deleted: 3 * time.Second, valid: true},
		{name: "reordered callbacks without timestamps", deleted: time.Second},
		{name: "reordered callbacks with timestamps", protocol: true, deleted: time.Second, valid: true},
		{name: "late observation", protocol: true, deleted: 10 * time.Minute},
	} {
		t.Run(example.name, func(t *testing.T) {
			evidence := bpnCleanupEvidence{
				taintAt:         start,
				taintObservedAt: start.Add(2 * time.Second),
				taintProtocol:   example.protocol,
			}
			deleted := original.DeepCopy()
			if example.protocol {
				deletionAt := metav1.NewTime(start.Add(time.Second))
				deleted.DeletionTimestamp = &deletionAt
			}
			samples := []helpers.RecorderObservation[*corev1.Pod]{
				{Object: deleted, UID: original.UID, EventType: watch.Deleted, At: start.Add(example.deleted)},
			}
			err := bpnOriginalWorkloadEviction(samples, original, evidence, start.Add(5*time.Minute))
			if (err == nil) != example.valid {
				t.Fatalf("Pod eviction = %v, expected valid=%t", err, example.valid)
			}
		})
	}
}

func TestBPNAcceptanceReadsCurrentNodeBaseline(t *testing.T) {
	request, node, observedAt := bpnNewSBRWithIncompleteCleanup()
	cordoned := node.DeepCopy()
	cordoned.Spec.Unschedulable = true
	for _, example := range []struct {
		name              string
		superseded, valid bool
	}{
		{name: "retained administrator cordon", valid: true},
		{name: "superseded administrator cordon", superseded: true},
	} {
		t.Run(example.name, func(t *testing.T) {
			samples := []helpers.RecorderObservation[*corev1.Node]{
				{Object: cordoned, UID: node.UID, At: observedAt.Add(-time.Minute)},
			}
			if example.superseded {
				samples = append(samples, helpers.RecorderObservation[*corev1.Node]{
					Object: node, UID: node.UID, At: observedAt.Add(-time.Second),
				})
			}
			err := bpnAcceptanceNodeHistory(samples, request, node, observedAt)
			if (err == nil) != example.valid {
				t.Fatalf("baseline cordon = %v", err)
			}
		})
	}
}
