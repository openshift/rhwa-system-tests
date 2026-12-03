package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	"k8s.io/apimachinery/pkg/watch"

	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const bpnHeartbeatGroup = "sbr.medik8s.io/heartbeat-group"

const (
	bpnAssignmentAnnotation         = "sbr.medik8s.io/heartbeat-assignment"
	bpnConfigurationOwnerAnnotation = "sbr.medik8s.io/configuration-owner"
	bpnStorageOrderAnnotation       = "sbr.medik8s.io/storage-order"
)

type bpnHeartbeatAssignment struct {
	NodeUID       types.UID `json:"nodeUID"`
	ConfigUID     types.UID `json:"configUID"`
	AgentPodUID   types.UID `json:"agentPodUID"`
	PVCUID        types.UID `json:"pvcUID"`
	WatcherPodUID types.UID `json:"watcherPodUID"`
	Generation    string    `json:"generation"`
}

func bpnReadAssignment(node *corev1.Node) (bpnHeartbeatAssignment, error) {
	var assignment bpnHeartbeatAssignment
	if err := json.Unmarshal([]byte(node.Annotations[bpnAssignmentAnnotation]), &assignment); err != nil {
		return assignment, fmt.Errorf("node %s requires a valid heartbeat assignment: %w", node.Name, err)
	}
	if assignment.NodeUID != node.UID || assignment.ConfigUID == "" || assignment.AgentPodUID == "" ||
		assignment.PVCUID == "" || assignment.WatcherPodUID == "" || assignment.Generation == "" {
		return assignment, fmt.Errorf("node %s requires all heartbeat assignment identities and generation", node.Name)
	}

	return assignment, nil
}

func bpnRetiredAssignment(node *corev1.Node, configUID types.UID) error {
	if node.Annotations[bpnAssignmentAnnotation] == "" {
		return nil
	}
	var assignment bpnHeartbeatAssignment
	if err := json.Unmarshal([]byte(node.Annotations[bpnAssignmentAnnotation]), &assignment); err != nil {
		return err
	}
	if assignment.ConfigUID == configUID {
		return fmt.Errorf("node %s retains assignment for retired configuration UID %s", node.Name, configUID)
	}

	return nil
}

func (test *bpnFixture) validateWatcherOwner(ctx context.Context, target *corev1.Node, pod *corev1.Pod) error {
	group := target.Labels[bpnHeartbeatGroup]
	if group == "" || target.Annotations[bpnHeartbeatGroup] != group || pod.Labels[bpnWatcherGroupLabel] != group {
		return fmt.Errorf("watcher Pod %s does not match target %s group", pod.Name, target.Name)
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.Kind != "ReplicaSet" {
		return fmt.Errorf("watcher Pod %s requires a controlling ReplicaSet", pod.Name)
	}
	replica, err := APIClient.AppsV1Interface.ReplicaSets(pod.Namespace).Get(ctx, owner.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if replica.UID != owner.UID {
		return fmt.Errorf("watcher ReplicaSet UID changed")
	}
	owner = metav1.GetControllerOf(replica)
	if owner == nil || owner.Kind != "Deployment" {
		return fmt.Errorf("watcher ReplicaSet requires a controlling Deployment")
	}
	deployment, err := APIClient.AppsV1Interface.Deployments(pod.Namespace).Get(ctx, owner.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if deployment.UID != owner.UID || deployment.DeletionTimestamp != nil ||
		deployment.Labels[bpnConfigUIDLabel] != string(test.config.GetUID()) {
		return fmt.Errorf("watcher Deployment does not belong to the current configuration")
	}
	owner = metav1.GetControllerOf(deployment)
	if owner == nil || owner.UID != test.config.GetUID() || owner.Kind != "StorageBasedRemediationConfig" {
		return fmt.Errorf("watcher Deployment has another configuration owner")
	}
	host, err := APIClient.CoreV1Interface.Nodes().Get(ctx, pod.Spec.NodeName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if host.UID == target.UID || host.Status.NodeInfo.OperatingSystem != "linux" {
		return fmt.Errorf("watcher must run on a remote Linux Node")
	}

	return nil
}

func bpnAssignmentMatches(node *corev1.Node, expected bpnHeartbeatAssignment) error {
	current, err := bpnReadAssignment(node)
	if err != nil {
		return err
	}
	if current != expected {
		return fmt.Errorf("node %s heartbeat assignment changed", node.Name)
	}

	return nil
}

func (test *bpnFixture) checkRemoteWatcherPaths(probe *bpnWatcherProbe) error {
	if err := test.checkWatcherProbeBindings(test.ctx, probe, true); err != nil {
		return err
	}
	if err := probe.watcher.directRead(test.ctx); err != nil {
		return err
	}
	address, port := test.watcherAPIEndpoint()

	return probe.watcher.probeAPI(test.ctx, address, port)
}

func (test *bpnFixture) checkReplacementAssignment(ctx context.Context, previous *bpnWatcherProbe) error {
	current, err := test.findWatcherProbe(ctx, true)
	if err != nil {
		return err
	}

	return bpnCheckReplacementProbe(previous, current)
}

func bpnCheckReplacementProbe(previous, current *bpnWatcherProbe) error {
	if current.assignment.Generation == previous.assignment.Generation || current.claim.UID == previous.claim.UID ||
		current.writer.pod.UID == previous.writer.pod.UID {
		return fmt.Errorf("replacement requires new writer, claim and assignment generation")
	}
	for _, volume := range current.watcher.pod.Spec.Volumes {
		if claim := volume.PersistentVolumeClaim; claim != nil && claim.ClaimName == previous.claim.Name {
			return fmt.Errorf(
				"current watcher Pod %s still references retired claim %s",
				current.watcher.pod.Name,
				claim.ClaimName,
			)
		}
	}

	return nil
}

func bpnWatcherTransition(samples []helpers.RecorderObservation[*corev1.Node], assignment bpnHeartbeatAssignment,
	status corev1.ConditionStatus, reason string, from, deadline time.Time,
) (time.Time, error) {
	sample, err := bpnWatcherTransitionEvent(samples, assignment, status, reason, from, deadline)

	return sample.At, err
}

func bpnWatcherTransitionEvent(samples []helpers.RecorderObservation[*corev1.Node], assignment bpnHeartbeatAssignment,
	status corev1.ConditionStatus, reason string, from, deadline time.Time,
) (helpers.RecorderObservation[*corev1.Node], error) {
	previousStatus := corev1.ConditionStatus("")
	previousReason := ""
	for _, sample := range samples {
		if sample.Object == nil || sample.EventType == watch.Deleted || sample.UID != assignment.NodeUID {
			continue
		}
		for _, condition := range sample.Object.Status.Conditions {
			if string(condition.Type) != sbrparams.SBRStorageUnhealthyCondition {
				continue
			}
			changed := condition.Status != previousStatus || condition.Reason != previousReason
			previousStatus, previousReason = condition.Status, condition.Reason
			if !changed || sample.EventType == "" || sample.At.Before(from) || sample.At.After(deadline) ||
				condition.Status != status ||
				condition.Reason != reason {
				continue
			}
			if err := bpnAssignmentMatches(sample.Object, assignment); err != nil {
				return helpers.RecorderObservation[*corev1.Node]{}, bpnPermanentError{err}
			}

			return sample, nil
		}
	}

	return helpers.RecorderObservation[*corev1.Node]{}, fmt.Errorf(
		"no new watcher %s/%s event in the original interval", status, reason,
	)
}
