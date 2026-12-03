package tests

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
)

func bpnNewSBRWithIncompleteCleanup() (*unstructured.Unstructured, *corev1.Node, time.Time) {
	start := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-a", UID: "node-original"}}
	request := &unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"name": node.Name, "namespace": "operator", "uid": "request-original"},
		"status": map[string]interface{}{
			"nodeUID": string(node.UID), "configUID": "config-original", "beforeBootID": "original-boot",
			"oosConfirmedAt": start.Format(time.RFC3339Nano),
			"conditions": []interface{}{
				map[string]interface{}{
					"type":               "Accepted",
					"status":             "True",
					"reason":             "TargetConfirmedCordon",
					"lastTransitionTime": start.Add(-time.Minute).Format(time.RFC3339Nano),
				},
				map[string]interface{}{"type": "FencingSucceeded", "status": "True", "reason": bpnWaitCompletedReason},
				map[string]interface{}{"type": "Succeeded", "status": "True", "reason": bpnWaitCompletedReason},
				map[string]interface{}{"type": "Ready", "status": "True", "reason": bpnWaitCompletedReason},
				map[string]interface{}{"type": "Processing", "status": "False", "reason": bpnWaitCompletedReason},
				map[string]interface{}{"type": "FencingInProgress", "status": "False", "reason": bpnWaitCompletedReason},
			},
		},
	}}

	return request, node, start
}

func bpnSBRModifiedObservation(
	object *unstructured.Unstructured, at time.Time,
) helpers.RecorderObservation[*unstructured.Unstructured] {
	return helpers.RecorderObservation[*unstructured.Unstructured]{
		Object: object, At: at, UID: object.GetUID(), EventType: watch.Modified,
	}
}

func bpnSetTerminalReason(t *testing.T, request *unstructured.Unstructured, reason string) {
	t.Helper()
	conditions, _, err := unstructured.NestedSlice(request.Object, "status", "conditions")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range conditions[1:] {
		condition, ok := item.(map[string]interface{})
		if !ok {
			t.Fatal("condition must be an object")
		}
		condition["reason"] = reason
	}
	if err := unstructured.SetNestedSlice(request.Object, conditions, "status", "conditions"); err != nil {
		t.Fatal(err)
	}
}

func TestBPNTerminalResultRequiresAllReasons(t *testing.T) {
	request, _, _ := bpnNewSBRWithIncompleteCleanup()
	if reason, err := bpnCheckOOSPolicySuccess(request); err != nil || reason != bpnWaitCompletedReason {
		t.Fatalf("terminal reason = %q, error = %v", reason, err)
	}
	for conditionIndex := 1; conditionIndex <= 5; conditionIndex++ {
		for _, invalidReason := range []string{bpnCleanupObservedReason, ""} {
			changed := request.DeepCopy()
			conditions, _, _ := unstructured.NestedSlice(changed.Object, "status", "conditions")
			condition, ok := conditions[conditionIndex].(map[string]interface{})
			if !ok {
				t.Fatal("condition must be an object")
			}
			condition["reason"] = invalidReason
			_ = unstructured.SetNestedSlice(changed.Object, conditions, "status", "conditions")
			if _, err := bpnCheckOOSPolicySuccess(changed); err == nil {
				t.Fatalf("condition %d with reason %q must fail", conditionIndex, invalidReason)
			}
		}
	}
}

func TestBPNCleanupHistoryChecksReasonAndDeadline(t *testing.T) {
	for _, scenario := range []struct {
		name         string
		reason       string
		delay        time.Duration
		confirmation bool
		wantError    bool
	}{
		{name: "early cleanup observed", reason: bpnCleanupObservedReason, delay: time.Second, confirmation: true},
		{name: "cleanup without confirmation", reason: bpnCleanupObservedReason, delay: time.Second, wantError: true},
		{
			name: "early wait completed", reason: bpnWaitCompletedReason,
			delay: time.Second, confirmation: true, wantError: true,
		},
		{
			name: "wait completed at deadline", reason: bpnWaitCompletedReason,
			delay: sbrparams.BPNCleanupPeriod, confirmation: true,
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			request, node, start := bpnNewSBRWithIncompleteCleanup()
			bpnSetTerminalReason(t, request, scenario.reason)
			if !scenario.confirmation {
				unstructured.RemoveNestedField(request.Object, "status", "oosConfirmedAt")
			}
			samples := []helpers.RecorderObservation[*unstructured.Unstructured]{
				bpnSBRModifiedObservation(request, start.Add(scenario.delay)),
			}
			err := bpnCleanupHistory(samples, request, node, bpnCleanupEvidence{
				startedAt: start, deadline: start.Add(sbrparams.BPNCleanupPeriod), publishedAt: start,
			})
			if (err != nil) != scenario.wantError {
				t.Fatalf("cleanup history error = %v", err)
			}
		})
	}
}

func TestBPNCleanupHistoryRetainsTerminalReason(t *testing.T) {
	for _, change := range []string{"unchanged", "replaced", "removed"} {
		t.Run(change, func(t *testing.T) {
			request, node, start := bpnNewSBRWithIncompleteCleanup()
			bpnSetTerminalReason(t, request, bpnCleanupObservedReason)
			changed := request.DeepCopy()
			switch change {
			case "replaced":
				bpnSetTerminalReason(t, changed, bpnWaitCompletedReason)
			case "removed":
				conditions, _, _ := unstructured.NestedSlice(changed.Object, "status", "conditions")
				_ = unstructured.SetNestedSlice(changed.Object, conditions[:1], "status", "conditions")
			}
			deadline := start.Add(sbrparams.BPNCleanupPeriod)
			samples := []helpers.RecorderObservation[*unstructured.Unstructured]{
				bpnSBRModifiedObservation(request, deadline),
				bpnSBRModifiedObservation(changed, deadline.Add(time.Second)),
				bpnSBRModifiedObservation(request, deadline.Add(2*time.Second)),
			}
			err := bpnCleanupHistory(samples, request, node, bpnCleanupEvidence{
				startedAt: start, deadline: deadline, publishedAt: start,
			})
			if (err != nil) != (change != "unchanged") {
				t.Fatalf("terminal reason change %s: %v", change, err)
			}
		})
	}
}

func TestBPNRequestIdentityUsesOriginalNode(t *testing.T) {
	for _, field := range []string{"unchanged", "uid", "name", "namespace", "nodeUID"} {
		t.Run(field, func(t *testing.T) {
			request, node, _ := bpnNewSBRWithIncompleteCleanup()
			current := request.DeepCopy()
			switch field {
			case "uid":
				current.SetUID("replacement")
			case "name":
				current.SetName("other-worker")
			case "namespace":
				current.SetNamespace("other-operator")
			case "nodeUID":
				if err := unstructured.SetNestedField(current.Object, "replacement-node", "status", "nodeUID"); err != nil {
					t.Fatal(err)
				}
			}
			err := bpnRequestIdentity(current, request, node)
			if (err == nil) != (field == "unchanged") {
				t.Fatalf("field %s: got %v", field, err)
			}
		})
	}
}

func TestBPNCleanupHistoryRejectsTemporaryTimestampChanges(t *testing.T) {
	for _, action := range []string{"change", "remove"} {
		t.Run(action, func(t *testing.T) {
			request, node, start := bpnNewSBRWithIncompleteCleanup()
			// These observations precede terminal success.
			_ = unstructured.SetNestedSlice(
				request.Object,
				[]interface{}{
					map[string]interface{}{
						"type":               "Accepted",
						"status":             "True",
						"reason":             "TargetConfirmedCordon",
						"lastTransitionTime": start.Add(-time.Minute).Format(time.RFC3339Nano),
					},
				},
				"status",
				"conditions",
			)
			changed := request.DeepCopy()
			if action == "remove" {
				unstructured.RemoveNestedField(changed.Object, "status", "oosConfirmedAt")
			} else {
				_ = unstructured.SetNestedField(
					changed.Object, start.Add(time.Hour).Format(time.RFC3339Nano), "status", "oosConfirmedAt",
				)
			}
			samples := []helpers.RecorderObservation[*unstructured.Unstructured]{
				bpnSBRModifiedObservation(request, start),
				bpnSBRModifiedObservation(changed, start.Add(time.Second)),
				bpnSBRModifiedObservation(request, start.Add(2*time.Second)),
			}
			if bpnCleanupHistory(
				samples,
				request,
				node,
				bpnCleanupEvidence{startedAt: start, deadline: start.Add(sbrparams.BPNCleanupPeriod)},
			) == nil {
				t.Fatal("temporary confirmation change must fail")
			}
		})
	}
}

func TestBPNConfirmationCanPrecedeTerminalSuccessAndDeletion(t *testing.T) {
	request, node, start := bpnNewSBRWithIncompleteCleanup()
	_ = unstructured.SetNestedSlice(
		request.Object,
		[]interface{}{
			map[string]interface{}{
				"type":               "Accepted",
				"status":             "True",
				"reason":             "TargetConfirmedCordon",
				"lastTransitionTime": start.Add(-time.Minute).Format(time.RFC3339Nano),
			},
		},
		"status",
		"conditions",
	)
	deleted := bpnSBRModifiedObservation(request, start.Add(time.Minute))
	deleted.EventType = watch.Deleted
	samples := []helpers.RecorderObservation[*unstructured.Unstructured]{
		bpnSBRModifiedObservation(request, start),
		deleted,
	}
	evidence, err := bpnOOSPolicyEvidence(samples, request, node, start, start.Add(time.Minute))
	if err != nil || !evidence.deadline.Equal(start.Add(sbrparams.BPNCleanupPeriod)) {
		t.Fatalf("confirmation evidence: %+v %v", evidence, err)
	}
	if err := bpnCleanupHistory(samples, request, node, evidence); err != nil {
		t.Fatal(err)
	}
	if _, err := bpnOOSPolicyEvidence(samples[1:], request, node, start, start.Add(time.Minute)); err == nil {
		t.Fatal("Delete event cannot prove active confirmation")
	}
}

func TestBPNEarlyDeletionHistoryRejectsTerminalReport(t *testing.T) {
	for _, reason := range []string{bpnCleanupObservedReason, bpnWaitCompletedReason} {
		t.Run(reason, func(t *testing.T) {
			request, node, start := bpnNewSBRWithIncompleteCleanup()
			bpnSetTerminalReason(t, request, reason)
			evidence := bpnCleanupEvidence{startedAt: start, deadline: start.Add(5 * time.Minute), publishedAt: start}
			samples := []helpers.RecorderObservation[*unstructured.Unstructured]{
				bpnSBRModifiedObservation(request, evidence.deadline),
			}
			if bpnEarlyDeletionHistory(samples, request, node, evidence) == nil {
				t.Fatal("15A must reject either terminal reason before deletion")
			}
			conditions, _, _ := unstructured.NestedSlice(request.Object, "status", "conditions")
			_ = unstructured.SetNestedSlice(request.Object, conditions[:1], "status", "conditions")
			if err := bpnEarlyDeletionHistory(samples, request, node, evidence); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBPNObservationRejectsUnhealthyBaselineWithoutLaterEvents(t *testing.T) {
	for _, unhealthyIndex := range []int{-1, 0, 4} {
		t.Run(fmt.Sprintf("unhealthy worker index %d", unhealthyIndex), func(t *testing.T) {
			caseRun := &bpnFixture{}
			for nodeIndex := range 5 {
				status := corev1.ConditionFalse
				if nodeIndex == unhealthyIndex {
					status = corev1.ConditionTrue
				}
				node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
					Name: fmt.Sprintf("worker-%d", nodeIndex), UID: types.UID(fmt.Sprintf("uid-%d", nodeIndex)),
				}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
					Type: "SBRStorageUnhealthy", Status: status,
				}}}}
				watcher := watch.NewRaceFreeFake()
				recorder, err := helpers.StartObjectRecorder(helpers.RecorderConfig[*corev1.Node]{
					List: func(context.Context) ([]*corev1.Node, string, error) {
						return []*corev1.Node{node}, "1", nil
					},
					Watch: func(context.Context, string) (watch.Interface, error) { return watcher, nil },
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(recorder.Stop)
				caseRun.nodes = append(caseRun.nodes, &bpnNode{initial: node, recorder: recorder})
			}
			from := time.Now()
			err := caseRun.checkHealthyBoots(from)
			if (err != nil) != (unhealthyIndex >= 0) {
				t.Fatalf("initial health error = %v, unhealthy worker index = %d", err, unhealthyIndex)
			}
		})
	}
}

func TestBPNPeerRestrictionsPermitOnlyTargetRemediation(t *testing.T) {
	for _, scenario := range []struct {
		name         string
		peerRequest  int
		cordon       bool
		outOfService bool
	}{
		{name: "target remediation"},
		{name: "deleted B request", peerRequest: 1},
		{name: "deleted C request", peerRequest: 2},
		{name: "deleted request for fifth worker", peerRequest: 4},
		{name: "restored B cordon", cordon: true},
		{name: "removed C OutOfService", outOfService: true},
	} {
		from := time.Now()
		caseRun := &bpnFixture{}
		for index := range 5 {
			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
				Name: fmt.Sprintf("worker-%d", index), UID: types.UID(fmt.Sprintf("node-%d", index)),
			}}
			current := node.DeepCopy()
			current.Spec.Unschedulable = index == 0 || (index == 1 && scenario.cordon)
			if index == 0 || (index == 2 && scenario.outOfService) {
				current.Spec.Taints = []corev1.Taint{{
					Key: "node.kubernetes.io/out-of-service", Value: "nodeshutdown", Effect: corev1.TaintEffectNoExecute,
				}}
			}
			watcher := watch.NewRaceFreeFake()
			recorder, err := helpers.StartObjectRecorder(helpers.RecorderConfig[*corev1.Node]{
				List: func(context.Context) ([]*corev1.Node, string, error) {
					return []*corev1.Node{current}, "1", nil
				},
				Watch: func(context.Context, string) (watch.Interface, error) { return watcher, nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(recorder.Stop)
			caseRun.nodes = append(caseRun.nodes, &bpnNode{initial: node, recorder: recorder})
			watcher.Modify(node)
		}
		request := &unstructured.Unstructured{}
		request.SetName(caseRun.nodes[scenario.peerRequest].initial.Name)
		request.SetUID("request-original")
		requestWatcher := watch.NewRaceFreeFake()
		recorder, err := helpers.StartObjectRecorder(helpers.RecorderConfig[*unstructured.Unstructured]{
			List: func(context.Context) ([]*unstructured.Unstructured, string, error) {
				return []*unstructured.Unstructured{request}, "1", nil
			},
			Watch: func(context.Context, string) (watch.Interface, error) { return requestWatcher, nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(recorder.Stop)
		caseRun.crRecorder = recorder
		requestWatcher.Delete(request)
		err = wait.PollUntilContextTimeout(context.Background(), time.Millisecond, 5*time.Second, true,
			func(context.Context) (bool, error) {
				for _, node := range caseRun.nodes {
					if len(node.recorder.Snapshot().Observations) < 2 {
						return false, nil
					}
				}

				return len(recorder.Snapshot().Observations) >= 2, nil
			})
		if err != nil {
			t.Fatal(err)
		}
		err = caseRun.checkNoSBRsOrRestrictionChanges(from, caseRun.peerIndices()...)
		wantFailure := scenario.peerRequest != 0 || scenario.cordon || scenario.outOfService
		if (err != nil) != wantFailure {
			t.Fatalf("%s: got %v, want failure %t", scenario.name, err, wantFailure)
		}
		if err := caseRun.checkNoSBRsOrRestrictionChanges(from); err == nil {
			t.Fatal("the default scope must still reject target requests and restrictions")
		}
	}
}

func TestBPNPermanentCoverageUsesOnlyRequiredInterval(t *testing.T) {
	start := time.Now().Add(-time.Minute)
	for _, example := range []struct {
		name             string
		gapStart, gapEnd time.Time
		wantPermanent    bool
	}{
		{"earlier history", start.Add(-time.Minute), start.Add(-time.Second), false},
		{"later history", start.Add(2 * time.Minute), start.Add(3 * time.Minute), false},
		{"intersecting history", start.Add(-time.Second), start.Add(time.Second), true},
	} {
		t.Run(example.name, func(t *testing.T) {
			snapshot := helpers.RecorderSnapshot[*corev1.Node]{
				PendingSince: start,
				Gaps: []helpers.RecorderGap{
					{StartedAt: example.gapStart, EndedAt: example.gapEnd, Reason: "expired"},
				},
			}
			err := bpnPermanentCoverage(snapshot, start, start.Add(time.Minute))
			if bpnIsPermanent(err) != example.wantPermanent {
				t.Fatalf("permanent coverage failure = %v, want %t", err, example.wantPermanent)
			}
		})
	}
	snapshot := helpers.RecorderSnapshot[*corev1.Node]{PendingSince: start}
	if err := bpnPermanentCoverage(snapshot, start, time.Now()); err != nil {
		t.Fatalf("pending replay must remain retryable: %v", err)
	}
}

func TestBPNRetryResultStopsOnlyPermanentEvidence(t *testing.T) {
	transient := fmt.Errorf("temporary API failure")
	if !errors.Is(bpnRetryResult(transient), transient) || bpnRetryResult(nil) != nil {
		t.Fatal("transient errors and success must retain their normal polling behavior")
	}
	permanent := bpnPermanentError{fmt.Errorf("Node UID changed")}
	if result := bpnRetryResult(fmt.Errorf("Node check: %w", permanent)); result == nil ||
		!strings.Contains(result.Error(), "Required evidence cannot recover") {
		t.Fatalf("permanent wrapped evidence must stop retries: %v", result)
	}
}

func TestBPNCrashReplaysNHCRequestAfterDeletion(t *testing.T) {
	request, node, start := bpnNewSBRWithIncompleteCleanup()
	const nhcUID types.UID = "test-nhc"
	request.SetNamespace(medik8sparams.OperatorNs)
	request.SetOwnerReferences([]metav1.OwnerReference{{UID: nhcUID}})
	added := bpnSBRModifiedObservation(request, start.Add(time.Second))
	added.EventType = watch.Added
	deleted := bpnSBRModifiedObservation(request, start.Add(time.Minute))
	deleted.EventType = watch.Deleted
	samples := []helpers.RecorderObservation[*unstructured.Unstructured]{added, deleted}
	observed, at, err := bpnRecordedNHCOwnedSBRCR(samples, node, nhcUID, start, deleted.At)
	if err != nil || observed.GetUID() != request.GetUID() || !at.Equal(added.At) {
		t.Fatalf("a timely NHC request must remain observable after deletion: got %v at %v, err %v", observed, at, err)
	}
	if _, _, err := bpnRecordedNHCOwnedSBRCR(samples, node, "other-nhc", start, deleted.At); err == nil {
		t.Fatal("the request must belong to the test NHC")
	}
	if _, _, err := bpnRecordedNHCOwnedSBRCR(samples, node, nhcUID, start, start); err == nil {
		t.Fatal("the request must be observed before the deadline")
	}
	if _, _, err := bpnRecordedNHCOwnedSBRCR(samples, node, nhcUID, deleted.At, deleted.At); err == nil {
		t.Fatal("a Delete event alone must not prove the request was active during the interval")
	}
}

func TestBPNCrashRequestLifetimeRequiresOriginalUIDAndDeletion(t *testing.T) {
	request, node, start := bpnNewSBRWithIncompleteCleanup()
	baseline := start.Add(-time.Minute)
	added := bpnSBRModifiedObservation(request, start.Add(time.Second))
	added.EventType = watch.Added
	deleted := bpnSBRModifiedObservation(request, start.Add(time.Minute))
	deleted.EventType = watch.Deleted
	samples := []helpers.RecorderObservation[*unstructured.Unstructured]{added, deleted}
	if err := bpnCheckCrashRequestLifetime(samples, node, request, baseline, start); err != nil {
		t.Fatalf("the original request must be deleted: %v", err)
	}
	if err := bpnCheckCrashRequestLifetime(samples[:1], node, request, baseline, start); err == nil {
		t.Fatal("an original request with no Delete event must fail")
	}
	replacement := request.DeepCopy()
	replacement.SetUID("replacement")
	samples = append(samples, bpnSBRModifiedObservation(replacement, deleted.At.Add(time.Second)))
	if err := bpnCheckCrashRequestLifetime(samples, node, request, baseline, start); err == nil {
		t.Fatal("a replacement request must fail even after the original was deleted")
	}
}
