//go:build bpnwatcher

package tests

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/watch"
)

func TestBPNWatcherComponentRequiresDigest(t *testing.T) {
	if !bpnWatcherImageDigest("quay.io/test/producer@sha256:" + strings.Repeat("a", 64)) {
		t.Fatal("a complete digest must be accepted")
	}
	for _, image := range []string{
		"", "quay.io/test/producer:latest", "@sha256:" + strings.Repeat("a", 64),
		"quay.io/test/producer@sha256:" + strings.Repeat("g", 64),
	} {
		if bpnWatcherImageDigest(image) {
			t.Fatalf("invalid producer image %q must fail before setup", image)
		}
	}
}

func TestBPNWatcherComponentRequiresNewTimelyTransition(t *testing.T) {
	assignment := bpnHeartbeatAssignment{
		NodeUID:       "node",
		ConfigUID:     "config",
		AgentPodUID:   "producer",
		PVCUID:        "claim",
		WatcherPodUID: "watcher",
		Generation:    "generation",
	}
	encoded, err := json.Marshal(assignment)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	sample := func(observedAt time.Time, status corev1.ConditionStatus, reason string,
	) helpers.RecorderObservation[*corev1.Node] {
		return helpers.RecorderObservation[*corev1.Node]{
			At:        observedAt,
			UID:       assignment.NodeUID,
			EventType: watch.Modified,
			Object: &corev1.Node{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "target",
					UID:         assignment.NodeUID,
					Annotations: map[string]string{bpnAssignmentAnnotation: string(encoded)},
				},
				Status: corev1.NodeStatus{
					Conditions: []corev1.NodeCondition{
						{
							Type:   corev1.NodeConditionType(sbrparams.SBRStorageUnhealthyCondition),
							Status: status,
							Reason: reason,
						},
					},
				},
			},
		}
	}
	repeated := []helpers.RecorderObservation[*corev1.Node]{
		sample(now.Add(-time.Second), corev1.ConditionFalse, "Recovered"),
		sample(now.Add(time.Second), corev1.ConditionFalse, "Recovered"),
	}
	if _, err := bpnWatcherTransition(
		repeated, assignment, corev1.ConditionFalse, "Recovered", now, now.Add(time.Minute),
	); err == nil {
		t.Fatal("a repeated pre-resume condition cannot establish recovery")
	}
	valid := []helpers.RecorderObservation[*corev1.Node]{
		sample(now.Add(-time.Second), corev1.ConditionTrue, "HeartbeatTimeout"),
		sample(now.Add(time.Second), corev1.ConditionFalse, "Recovered"),
	}
	at, err := bpnWatcherTransition(valid, assignment, corev1.ConditionFalse, "Recovered", now, now.Add(time.Minute))
	if err != nil || !at.Equal(now.Add(time.Second)) {
		t.Fatalf("a new timely recovery must pass: at=%s err=%v", at, err)
	}
	if _, err := bpnWatcherTransition(valid, assignment, corev1.ConditionFalse, "Recovered", now, now); err == nil {
		t.Fatal("a late recovery must not extend the original deadline")
	}
	current := assignment
	current.Generation = "replacement"
	if _, err := bpnWatcherTransition(
		valid, current, corev1.ConditionFalse, "Recovered", now, now.Add(time.Minute),
	); err == nil {
		t.Fatal("a stale assignment must not establish recovery")
	}
}

func TestBPNWatcherCleanupRejectsForeignOrUnrecordedAuthority(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "target", UID: "node", Annotations: map[string]string{}}}
	component := &bpnWatcherComponent{fixture: &bpnFixture{}}
	if err := component.checkNodeConfigurationRecords(node); err != nil {
		t.Fatal(err)
	}
	node.Annotations[bpnAssignmentAnnotation] = ""
	if err := component.checkNodeConfigurationRecords(node); err == nil {
		t.Fatal("partial setup must preserve an unrecorded empty assignment key")
	}
	node.Annotations[bpnAssignmentAnnotation] = `{"configUID":"foreign"}`
	if err := component.checkNodeConfigurationRecords(node); err == nil {
		t.Fatal("partial setup must not remove an unrecorded assignment")
	}
	component.fixture.config = &unstructured.Unstructured{}
	component.fixture.config.SetUID("fixture")
	if err := component.checkNodeConfigurationRecords(node); err == nil {
		t.Fatal("cleanup must preserve a foreign configuration assignment")
	}
	delete(node.Annotations, bpnAssignmentAnnotation)
	node.Annotations[bpnStorageOrderAnnotation] = `{"writer":{"configUID":"foreign"}}`
	if err := component.checkNodeConfigurationRecords(node); err == nil {
		t.Fatal("cleanup must preserve a foreign writer ordering record")
	}
	node.Annotations[bpnStorageOrderAnnotation] = `{"writer":{"configUID":"fixture"}}`
	if err := component.checkNodeConfigurationRecords(node); err != nil {
		t.Fatalf("fixture order can be removed after assignment revocation: %v", err)
	}
	node.Annotations[bpnAssignmentAnnotation] = `{"configUID":"fixture"}`
	if err := component.checkNodeConfigurationRecords(node); err == nil {
		t.Fatal("cleanup must wait for assignment revocation")
	}
}

func TestBPNWatcherPrerequisiteSkipDoesNotCheckUnchangedCluster(t *testing.T) {
	previous := bpnRecoveryFailed
	defer func() { bpnRecoveryFailed = previous }()
	component := &bpnWatcherComponent{
		fixture: &bpnFixture{
			nodes: []*bpnNode{{
				initial: &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "unreachable-prerequisite"}},
			}},
		},
	}
	if err := component.restore(); err != nil {
		t.Fatalf("a prerequisite Skip has no cluster state to restore: %v", err)
	}
	if !component.restored || bpnRecoveryFailed != previous {
		t.Fatal("read-only preparation must preserve the recovery gate")
	}
}

func TestBPNWatcherProducerRequiresFreshExactPVBinding(t *testing.T) {
	class := "rbd"
	pod := bpnWatcherTestPod("producer", "worker-a")
	pod.CreationTimestamp = metav1.NewTime(time.Now())
	pod.Labels[bpnWatcherRunLabel] = "run"
	claim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
		Name: "producer-storage-probe", Namespace: pod.Namespace, UID: "claim",
		Labels: map[string]string{bpnWatcherRunLabel: "run"},
	}, Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &class}}
	probe := &bpnWatcherProbe{writer: bpnProbeDevice{pod: &pod}, claim: claim}
	volume := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{
		Name: "volume", UID: "volume-uid", CreationTimestamp: pod.CreationTimestamp,
		Annotations: map[string]string{"pv.kubernetes.io/provisioned-by": "rbd.csi.ceph.com"},
	}, Spec: corev1.PersistentVolumeSpec{
		StorageClassName: class, PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimDelete,
		ClaimRef: &corev1.ObjectReference{Name: claim.Name, Namespace: claim.Namespace, UID: claim.UID},
		PersistentVolumeSource: corev1.PersistentVolumeSource{
			CSI: &corev1.CSIPersistentVolumeSource{VolumeHandle: "fresh-image"},
		},
	}}
	if err := bpnComponentFreshVolume(probe, volume, class, "rbd.csi.ceph.com"); err != nil {
		t.Fatal(err)
	}
	volume.Spec.ClaimRef.UID = "old-claim"
	if err := bpnComponentFreshVolume(probe, volume, class, "rbd.csi.ceph.com"); err == nil {
		t.Fatal("a different claim UID must prevent producer writes")
	}
	volume.Spec.ClaimRef.UID = claim.UID
	volume.CreationTimestamp = metav1.NewTime(pod.CreationTimestamp.Add(-time.Minute))
	if err := bpnComponentFreshVolume(probe, volume, class, "rbd.csi.ceph.com"); err == nil {
		t.Fatal("an older PV must prevent producer writes")
	}
	volume.CreationTimestamp = pod.CreationTimestamp
	volume.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimRetain
	if err := bpnComponentFreshVolume(probe, volume, class, "rbd.csi.ceph.com"); err == nil {
		t.Fatal("a retained volume must prevent producer writes")
	}
}

func TestBPNWatcherCleanupRequiresNoResidualDataWithoutRunMarker(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{}, Labels: map[string]string{}}}
	if err := bpnComponentNodeDataAbsent(node); err != nil {
		t.Fatal(err)
	}
	node.Annotations[bpnStorageOrderAnnotation] = ""
	if err := bpnComponentNodeDataAbsent(node); err == nil {
		t.Fatal("an empty residual annotation must keep cleanup incomplete")
	}
	delete(node.Annotations, bpnStorageOrderAnnotation)
	node.Labels[bpnHeartbeatGroup] = ""
	if err := bpnComponentNodeDataAbsent(node); err == nil {
		t.Fatal("a residual group label must keep cleanup incomplete")
	}
	delete(node.Labels, bpnHeartbeatGroup)
	node.Status.Conditions = []corev1.NodeCondition{{
		Type: corev1.NodeConditionType(sbrparams.SBRStorageUnhealthyCondition), Status: corev1.ConditionFalse,
	}}
	if err := bpnComponentNodeDataAbsent(node); err == nil {
		t.Fatal("a residual storage condition must keep cleanup incomplete")
	}
}

func TestBPNWatcherRecoveryReadsSequenceFromConditionEvent(t *testing.T) {
	assignment := bpnHeartbeatAssignment{
		NodeUID: "node", ConfigUID: "config", AgentPodUID: "producer", PVCUID: "claim",
		WatcherPodUID: "watcher", Generation: "generation",
	}
	identity := bpnProducerStatus{BootID: "boot", Incarnation: "incarnation"}
	encodedAssignment, err := json.Marshal(assignment)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	sample := func(observedAt time.Time, status corev1.ConditionStatus, reason string,
		completed uint64,
	) helpers.RecorderObservation[*corev1.Node] {
		order := map[string]interface{}{
			"writer": map[string]interface{}{
				"nodeUID": "node", "configUID": "config", "agentPodUID": "producer", "pvcUID": "claim",
				"bootID": "boot", "incarnation": "incarnation",
			},
			"failureProducer": map[string]string{"bootID": "boot", "incarnation": "incarnation"},
			"failureSequence": uint64(42), "completedSequence": completed,
		}
		encodedOrder, marshalErr := json.Marshal(order)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		node := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{UID: assignment.NodeUID, Annotations: map[string]string{
				bpnAssignmentAnnotation: string(encodedAssignment), bpnStorageOrderAnnotation: string(encodedOrder),
			}},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
				Type: corev1.NodeConditionType(sbrparams.SBRStorageUnhealthyCondition), Status: status, Reason: reason,
			}}},
		}

		return helpers.RecorderObservation[*corev1.Node]{
			At: observedAt, UID: node.UID, Object: node, EventType: watch.Modified,
		}
	}
	expired := sample(now.Add(-time.Second), corev1.ConditionTrue, "HeartbeatTimeout", 42)
	stale := sample(now.Add(time.Second), corev1.ConditionFalse, "Recovered", 42)
	later := sample(now.Add(2*time.Second), corev1.ConditionFalse, "Recovered", 46)
	event, err := bpnWatcherTransitionEvent(
		[]helpers.RecorderObservation[*corev1.Node]{expired, stale, later}, assignment,
		corev1.ConditionFalse, "Recovered", now, now.Add(time.Minute),
	)
	if err != nil {
		t.Fatal(err)
	}
	order, err := bpnReadComponentOrder(event.Object, assignment, identity)
	if err != nil || order.CompletedSequence != 42 {
		t.Fatalf("the matcher must retain the stale sequence in the actual recovery event: %+v %v", order, err)
	}
	fresh := sample(now.Add(time.Second), corev1.ConditionFalse, "Recovered", 43)
	event, err = bpnWatcherTransitionEvent(
		[]helpers.RecorderObservation[*corev1.Node]{expired, fresh}, assignment,
		corev1.ConditionFalse, "Recovered", now, now.Add(time.Minute),
	)
	if err != nil {
		t.Fatal(err)
	}
	order, err = bpnReadComponentOrder(event.Object, assignment, identity)
	if err != nil || order.CompletedSequence <= order.FailureSequence {
		t.Fatalf("the recovery event must carry a fresh completion: %+v %v", order, err)
	}
	identity.Incarnation = "replacement"
	if _, err = bpnReadComponentOrder(event.Object, assignment, identity); err == nil {
		t.Fatal("another registered writer must not establish recovery")
	}
}

func TestBPNRegisteredWriterDoesNotRequireAnEarlierFailure(t *testing.T) {
	assignment := bpnHeartbeatAssignment{
		NodeUID: "node", ConfigUID: "config", AgentPodUID: "producer", PVCUID: "claim",
	}
	identity := bpnProducerStatus{BootID: "boot", Incarnation: "incarnation"}
	encoded := `{
		"writer":{
			"nodeUID":"node","configUID":"config","agentPodUID":"producer","pvcUID":"claim",
			"bootID":"boot","incarnation":"incarnation"
		},
		"failureProducer":{
			"bootID":"00000000-0000-0000-0000-000000000000",
			"incarnation":"00000000-0000-0000-0000-000000000000"
		},
		"failureSequence":0,"completedSequence":0
	}`
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
		UID: assignment.NodeUID, Annotations: map[string]string{bpnStorageOrderAnnotation: encoded},
	}}
	if _, err := bpnReadComponentOrder(node, assignment, identity); err != nil {
		t.Fatalf("the initial registered writer must pass before its first expiry: %v", err)
	}
}
