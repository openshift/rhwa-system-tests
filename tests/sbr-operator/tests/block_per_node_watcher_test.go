package tests

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestBPNWatcherProbeUsesRawReadOnlyClaim(t *testing.T) {
	writer := bpnWatcherTestPod("writer", "worker-a")
	writer.Spec.Containers[0].Name = sbrparams.AgentContainerName
	writer.Labels["sbrconfig"] = "config"
	writer.Spec.Volumes[0].Ephemeral = &corev1.EphemeralVolumeSource{
		VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{},
	}
	watcher := bpnWatcherTestPod("arbitrary-pod-name", "worker-b")
	watcher.Spec.Volumes[0].PersistentVolumeClaim = &corev1.PersistentVolumeClaimVolumeSource{
		ClaimName: "writer-storage-probe", ReadOnly: true,
	}
	pods := []corev1.Pod{writer, watcher}
	agent, claim, err := bpnFindWriterProbe(pods, "config", "worker-a")
	if err != nil || agent.pod.UID != writer.UID || claim != "writer-storage-probe" {
		t.Fatalf("discover the ephemeral probe from its writer: claim=%q, error=%v", claim, err)
	}
	otherVolume := writer.DeepCopy()
	otherVolume.Spec.Volumes[0].Name = "other-probe"
	otherVolume.Spec.Containers[0].VolumeDevices[0].Name = "other-probe"
	if _, _, err := bpnFindWriterProbe([]corev1.Pod{*otherVolume}, "config", "worker-a"); err == nil {
		t.Fatal("the writer must use the storage-probe volume")
	}

	match, err := bpnFindWatcherProbe(pods, agent.pod, claim, true)
	if err != nil || match.pod.UID != watcher.UID || match.devicePath != "/dev/probe" {
		t.Fatalf("discover the assigned raw Block watcher from its configuration UID and claim reference: %v", err)
	}

	for _, scenario := range []struct {
		name   string
		change func(*corev1.Pod)
	}{
		{name: "different configuration UID", change: func(pod *corev1.Pod) {
			pod.Labels[bpnConfigUIDLabel] = "different-config-uid"
		}},
		{name: "missing configuration UID", change: func(pod *corev1.Pod) {
			delete(pod.Labels, bpnConfigUIDLabel)
		}},
		{name: "missing watcher group", change: func(pod *corev1.Pod) {
			delete(pod.Labels, bpnWatcherGroupLabel)
		}},
		{name: "writable reference", change: func(pod *corev1.Pod) {
			pod.Spec.Volumes[0].PersistentVolumeClaim.ReadOnly = false
		}},
		{name: "same node", change: func(pod *corev1.Pod) {
			pod.Spec.NodeName = writer.Spec.NodeName
		}},
		{name: "no raw block mapping", change: func(pod *corev1.Pod) {
			pod.Spec.Containers[0].VolumeDevices = nil
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			candidate := watcher.DeepCopy()
			scenario.change(candidate)
			_, err := bpnFindWatcherProbe([]corev1.Pod{writer, *candidate}, &writer, claim, true)
			if err == nil {
				t.Fatal("discovery must reject an unsafe watcher mapping")
			}
		})
	}
	foreign := watcher.DeepCopy()
	foreign.Name, foreign.UID = "foreign", "foreign-uid"
	foreign.Labels[bpnConfigUIDLabel] = "foreign-config"
	foreign.Spec.Volumes[0].PersistentVolumeClaim.ReadOnly = false
	if _, err := bpnFindWatcherProbe(append(pods, *foreign), &writer, claim, true); err == nil {
		t.Fatal("a valid watcher must not hide an additional foreign consumer")
	}
	if err := bpnSingleWriter(append(pods, *foreign), &writer, claim); err == nil {
		t.Fatal("another writer must not supply the sampled completed writes")
	}
	if err := bpnSingleWriter(pods, &writer, claim); err != nil {
		t.Fatalf("a read-only watcher must preserve the single writer: %v", err)
	}
	second := watcher.DeepCopy()
	second.Name, second.UID = "second-watcher", "second-watcher-uid"
	_, err = bpnFindWatcherProbe(append(pods, *second), &writer, claim, true)
	if err == nil {
		t.Fatal("discovery must reject multiple consumers of the probe claim")
	}
}

func TestBPNWatcherProbeAllowsReadinessChangeDuringFault(t *testing.T) {
	writer := bpnWatcherTestPod("writer", "worker-a")
	watcher := bpnWatcherTestPod("watcher", "worker-b")
	watcher.Spec.Volumes[0].PersistentVolumeClaim = &corev1.PersistentVolumeClaimVolumeSource{
		ClaimName: "writer-storage-probe", ReadOnly: true,
	}
	watcher.Status.Conditions[0].Status = corev1.ConditionFalse
	pods := []corev1.Pod{writer, watcher}
	if _, err := bpnFindWatcherProbe(pods, &writer, "writer-storage-probe", true); err == nil {
		t.Fatal("the watcher must be Ready before injection")
	}
	if _, err := bpnFindWatcherProbe(pods, &writer, "writer-storage-probe", false); err != nil {
		t.Fatalf("the running watcher can become unready during injection: %v", err)
	}
}

func TestBPNWatcherProbeRejectsReplacementBindings(t *testing.T) {
	pod := bpnWatcherTestPod("watcher", "worker-b")
	container := pod.Spec.Containers[0].Name
	containerID := strings.Repeat("a", 64)
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: container, ContainerID: "cri-o://" + containerID,
		State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	}}
	original := bpnProbeDevice{pod: &pod, devicePath: "/dev/probe", container: container, containerID: containerID}
	current := original
	current.pod = pod.DeepCopy()
	if !bpnSameProbeBinding(&original, &current) {
		t.Fatal("the original Pod and container must match")
	}

	current.pod.Status.ContainerStatuses[0].ContainerID = "cri-o://" + strings.Repeat("b", 64)
	if bpnSameProbeBinding(&original, &current) {
		t.Fatal("a restarted container must not match")
	}

	current.pod.Status.ContainerStatuses[0].ContainerID = "cri-o://" + containerID
	current.pod.UID = "replacement-pod"
	if bpnSameProbeBinding(&original, &current) {
		t.Fatal("a Pod with a replacement UID must not match")
	}
}

func bpnWatcherTestPod(name, node string) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: medik8sparams.OperatorNs, Name: name, UID: types.UID(name + "-uid"),
			Labels: map[string]string{bpnConfigUIDLabel: "config-uid", bpnWatcherGroupLabel: "group"},
		},
		Spec: corev1.PodSpec{
			NodeName: node,
			Containers: []corev1.Container{{
				Name:          "probe-container",
				VolumeDevices: []corev1.VolumeDevice{{Name: "storage-probe", DevicePath: "/dev/probe"}},
			}},
			Volumes: []corev1.Volume{{Name: "storage-probe"}},
		},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
}

func TestBPNWatcherSelectsOnlyAssignedPod(t *testing.T) {
	writer := bpnWatcherTestPod("writer", "worker-a")
	watcher := bpnWatcherTestPod("watcher", "worker-b")
	watcher.Spec.Volumes[0].PersistentVolumeClaim = &corev1.PersistentVolumeClaimVolumeSource{
		ClaimName: "writer-storage-probe",
		ReadOnly:  true,
	}
	unrelated := watcher.DeepCopy()
	unrelated.Name, unrelated.UID = "unrelated-reader", "unrelated-reader-uid"
	unrelated.Labels = nil
	pods := []corev1.Pod{writer, *unrelated, watcher}
	selected, err := bpnFindWatcherProbe(pods, &writer, "writer-storage-probe", true, watcher.UID)
	if err != nil || selected.pod.UID != watcher.UID {
		t.Fatalf("only the assigned watcher can establish watcher identity: %v", err)
	}
	if _, err := bpnFindWatcherProbe(pods, &writer, "writer-storage-probe", true, "absent-watcher"); err == nil {
		t.Fatal("an unrelated read-only Pod must not substitute for the assigned watcher")
	}
}

func TestBPNAssignmentRequiresCurrentIdentitiesAndGeneration(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-a", UID: "node-a", Annotations: map[string]string{}},
	}
	expected := bpnHeartbeatAssignment{
		NodeUID:       node.UID,
		ConfigUID:     "config",
		AgentPodUID:   "writer",
		PVCUID:        "claim",
		WatcherPodUID: "watcher",
		Generation:    "generation-new",
	}
	store := func(assignment bpnHeartbeatAssignment) {
		data, err := json.Marshal(assignment)
		if err != nil {
			t.Fatal(err)
		}
		node.Annotations[bpnAssignmentAnnotation] = string(data)
	}
	store(expected)
	if err := bpnAssignmentMatches(node, expected); err != nil {
		t.Fatal(err)
	}
	stale := expected
	stale.Generation = "generation-old"
	store(stale)
	if err := bpnAssignmentMatches(node, expected); err == nil {
		t.Fatal("a stale assignment generation must fail")
	}
	for _, scenario := range []struct {
		name   string
		change func(*bpnHeartbeatAssignment)
	}{
		{"node", func(value *bpnHeartbeatAssignment) { value.NodeUID = "replacement-node" }},
		{"config", func(value *bpnHeartbeatAssignment) { value.ConfigUID = "" }},
		{"writer", func(value *bpnHeartbeatAssignment) { value.AgentPodUID = "" }},
		{"claim", func(value *bpnHeartbeatAssignment) { value.PVCUID = "" }},
		{"watcher", func(value *bpnHeartbeatAssignment) { value.WatcherPodUID = "" }},
		{"generation", func(value *bpnHeartbeatAssignment) { value.Generation = "" }},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			incomplete := expected
			scenario.change(&incomplete)
			store(incomplete)
			if _, err := bpnReadAssignment(node); err == nil {
				t.Fatal("an incomplete assignment must fail")
			}
		})
	}
	store(expected)
	if err := bpnRetiredAssignment(node, expected.ConfigUID); err == nil {
		t.Fatal("a retired configuration must revoke its assignment")
	}
	if err := bpnRetiredAssignment(node, "unrelated"); err != nil {
		t.Fatal("retirement must preserve another configuration assignment")
	}
	delete(node.Annotations, bpnAssignmentAnnotation)
	if err := bpnRetiredAssignment(node, expected.ConfigUID); err != nil {
		t.Fatal(err)
	}
}

func TestBPNReplacementRemovesOldClaimReference(t *testing.T) {
	originalPod := bpnWatcherTestPod("writer-old", "worker-a")
	replacementPod := bpnWatcherTestPod("writer-new", "worker-a")
	watcher := bpnWatcherTestPod("watcher", "worker-b")
	watcher.Spec.Volumes[0].PersistentVolumeClaim = &corev1.PersistentVolumeClaimVolumeSource{
		ClaimName: "claim-new",
		ReadOnly:  true,
	}
	previous := &bpnWatcherProbe{
		writer: bpnProbeDevice{pod: &originalPod},
		claim: &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "claim-old", UID: "claim-old-uid"},
		},
		assignment: bpnHeartbeatAssignment{Generation: "old"},
	}
	current := &bpnWatcherProbe{
		writer:  bpnProbeDevice{pod: &replacementPod},
		watcher: bpnProbeDevice{pod: &watcher},
		claim: &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "claim-new", UID: "claim-new-uid"},
		},
		assignment: bpnHeartbeatAssignment{Generation: "new"},
	}
	if err := bpnCheckReplacementProbe(previous, current); err != nil {
		t.Fatalf("the same watcher can adopt the new claim: %v", err)
	}
	current.watcher.pod.Spec.Volumes = append(
		current.watcher.pod.Spec.Volumes,
		corev1.Volume{
			Name: "retired",
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: previous.claim.Name,
					ReadOnly:  true,
				},
			},
		},
	)
	if err := bpnCheckReplacementProbe(previous, current); err == nil {
		t.Fatal("a current watcher must not retain a retired claim reference")
	}
	current.watcher.pod.Spec.Volumes = current.watcher.pod.Spec.Volumes[:1]
	current.assignment.Generation = previous.assignment.Generation
	if err := bpnCheckReplacementProbe(previous, current); err == nil {
		t.Fatal("replacement requires a new assignment generation")
	}
}
