//go:build bpnwatcher

package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

func bpnComponentAnnotations() []string {
	return []string{
		bpnConfigurationOwnerAnnotation, bpnAssignmentAnnotation, bpnStorageOrderAnnotation,
		bpnHeartbeatGroup, "sbr.medik8s.io/agent-storage-observation", "sbr.medik8s.io/heartbeat-observation",
	}
}

func (component *bpnWatcherComponent) cleanup() {
	err := component.restore()
	var observerErrors []error
	component.fixture.stopObserversCloseSSHAndReportEvidence(func(description string, operation func() error) {
		if err := operation(); err != nil {
			observerErrors = append(observerErrors, fmt.Errorf("%s: %w", description, err))
		}
	})
	err = errors.Join(append(observerErrors, err)...)
	if err != nil {
		bpnRecoveryFailed = true
	}
	Expect(err).NotTo(HaveOccurred(), "The watcher component must restore the cluster and close its observers")
}

func (component *bpnWatcherComponent) restore() error {
	if component.restored {
		return nil
	}
	if component.fixture.baseline.IsZero() && component.fixture.config == nil && component.daemon == nil {
		component.restored = true

		return nil
	}
	var failures []error
	record := func(description string, operation func(context.Context) error) bool {
		ctx, cancel := context.WithTimeout(context.Background(), sbrparams.BPNCleanupPeriod)
		defer cancel()
		err := operation(ctx)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", description, err))
		}

		return err == nil
	}
	if component.pausePossible && component.probe != nil {
		record("resume the original controlled producer", component.resumeForCleanup)
	}
	producerGone := record("delete the run-owned producer and wait for its Pods", component.removeProducer)
	if producerGone && record("delete the configuration and revoke its assignment", component.removeConfiguration) {
		if record("wait for run-owned PVCs and fresh PVs", component.waitForVolumes) {
			record("remove only fixture Node data", component.restoreNode)
		}
	}
	record("remove the run-owned producer service account", component.removeAccount)
	record("check baseline host boots and SBR restrictions", component.checkBaselineForCleanup)
	if len(failures) > 0 {
		bpnRecoveryFailed = true

		return errors.Join(failures...)
	}
	component.restored = true

	return nil
}

func (component *bpnWatcherComponent) resumeForCleanup(ctx context.Context) error {
	if err := component.command(ctx, "resume"); err != nil {
		return err
	}

	return bpnCleanupPollWithin(ctx, func(call context.Context) error {
		status, err := component.status(call)
		if err != nil {
			return err
		}
		node, err := component.fixture.getNode(call, 0)
		if err != nil {
			return err
		}
		if status.State != "running" || bpnStorageUnhealthyStatus(node) != corev1.ConditionFalse {
			return fmt.Errorf("the original producer has not restored healthy storage")
		}

		return nil
	})
}

func (component *bpnWatcherComponent) checkBaselineForCleanup(ctx context.Context) error {
	for index, node := range component.fixture.nodes {
		if node.host == nil {
			continue
		}
		boot, err := node.host.BootID(ctx, sbrparams.BPNHostCall)
		if err != nil {
			return err
		}
		if node.boot != "" && boot != node.boot {
			return fmt.Errorf("node %s rebooted during the watcher component", node.initial.Name)
		}
		current, err := component.fixture.getNodeForCleanup(ctx, index)
		if err != nil {
			return err
		}
		if current.Spec.Unschedulable != node.initial.Spec.Unschedulable ||
			bpnOutOfService(current) != bpnOutOfService(node.initial) {
			return fmt.Errorf("node %s does not retain baseline restrictions", current.Name)
		}
		if err := bpnCheckClearedRejoin(current); err != nil {
			return err
		}
	}

	return nil
}

func (component *bpnWatcherComponent) removeProducer(ctx context.Context) error {
	if component.daemon == nil {
		return nil
	}
	test := component.fixture

	return bpnCleanupPollWithin(ctx, func(call context.Context) error {
		if err := component.captureVolumes(call); err != nil {
			return err
		}
		daemon, err := APIClient.AppsV1Interface.DaemonSets(medik8sparams.OperatorNs).
			Get(call, component.daemon.Name, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		if err == nil {
			if daemon.Labels[bpnWatcherRunLabel] != test.name ||
				(component.daemon.UID != "" && daemon.UID != component.daemon.UID) {
				return bpnPermanentError{fmt.Errorf("the producer DaemonSet belongs to another run or UID")}
			}
			component.daemon = daemon
			uid := daemon.UID
			if err := APIClient.AppsV1Interface.DaemonSets(daemon.Namespace).Delete(
				call, daemon.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}},
			); err != nil &&
				!apierrors.IsNotFound(err) {
				return err
			}
		}
		pods, err := APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).List(call, metav1.ListOptions{})
		if err != nil {
			return err
		}
		for _, pod := range pods.Items {
			if metav1.IsControlledBy(&pod, component.daemon) {
				return fmt.Errorf("producer Pod UID %s remains", pod.UID)
			}
		}
		if daemon != nil && daemon.UID != "" {
			return fmt.Errorf("producer DaemonSet deletion is pending")
		}

		return nil
	})
}

func (component *bpnWatcherComponent) removeConfiguration(ctx context.Context) error {
	test := component.fixture
	if test.config == nil {
		return nil
	}
	if test.config.GetUID() == "" {
		current, err := bpnResource(
			"storagebasedremediationconfigs",
		).Get(ctx, test.config.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.GetLabels()[bpnWatcherRunLabel] != test.name {
			return bpnPermanentError{
				fmt.Errorf("configuration creation is uncertain and the current object belongs to another run"),
			}
		}
		test.config = current
	}
	owners := map[types.UID]bool{test.config.GetUID(): true}

	return bpnCleanupPollWithin(ctx, func(call context.Context) error {
		if err := test.deleteFixture(call, test.config); err != nil {
			return err
		}
		if err := test.checkNoOwnedSBRConfigOperands(call, owners); err != nil {
			return err
		}

		return component.checkNoComponentActors(call)
	})
}

func (component *bpnWatcherComponent) checkNoComponentActors(ctx context.Context) error {
	test := component.fixture
	for _, item := range []struct{ group, version, resource string }{
		{"apps", "v1", "daemonsets"},
		{"apps", "v1", "deployments"},
		{"apps", "v1", "replicasets"},
		{"", "v1", "pods"},
		{"", "v1", "serviceaccounts"},
		{"rbac.authorization.k8s.io", "v1", "clusterrolebindings"},
	} {
		namespace := medik8sparams.OperatorNs
		if item.resource == "clusterrolebindings" {
			namespace = ""
		}
		objects, err := APIClient.Resource(schema.GroupVersionResource{
			Group: item.group, Version: item.version, Resource: item.resource,
		}).
			Namespace(namespace).
			List(ctx, metav1.ListOptions{})
		if err != nil {
			return err
		}
		for _, object := range objects.Items {
			if (item.resource != "serviceaccounts" || object.GetName() != bpnWatcherProducerAccount) &&
				(object.GetLabels()[bpnWatcherRunLabel] == test.name ||
					object.GetLabels()[bpnConfigUIDLabel] == string(test.config.GetUID())) {
				return fmt.Errorf("test %s/%s UID %s remains", item.resource, object.GetName(), object.GetUID())
			}
		}
	}

	return nil
}

func (component *bpnWatcherComponent) waitForVolumes(ctx context.Context) error {
	return bpnCleanupPollWithin(ctx, func(call context.Context) error {
		if err := component.captureVolumes(call); err != nil {
			return err
		}
		claims, err := APIClient.CoreV1Interface.PersistentVolumeClaims(medik8sparams.OperatorNs).
			List(call, metav1.ListOptions{LabelSelector: bpnWatcherRunLabel + "=" + component.fixture.name})
		if err != nil {
			return err
		}
		if len(claims.Items) > 0 {
			return fmt.Errorf("%d run-owned PVCs remain", len(claims.Items))
		}
		for name, uid := range component.volumes {
			volume, err := APIClient.CoreV1Interface.PersistentVolumes().Get(call, name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return err
			}
			if volume.UID != uid {
				return bpnPermanentError{fmt.Errorf("the recorded PV name now belongs to another UID")}
			}

			return fmt.Errorf("fresh PV UID %s deletion is pending", volume.UID)
		}

		return nil
	})
}

func (component *bpnWatcherComponent) removeAccount(ctx context.Context) error {
	if component.account == nil || !component.accountCreated {
		return nil
	}

	return bpnCleanupPollWithin(ctx, func(call context.Context) error {
		current, err := APIClient.CoreV1Interface.ServiceAccounts(medik8sparams.OperatorNs).
			Get(call, component.account.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.Labels[bpnWatcherRunLabel] != component.fixture.name ||
			(component.account.UID != "" && current.UID != component.account.UID) {
			return bpnPermanentError{fmt.Errorf("the producer service account has another run or UID")}
		}
		uid := current.UID
		if err := APIClient.CoreV1Interface.ServiceAccounts(current.Namespace).Delete(
			call, current.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}},
		); err != nil &&
			!apierrors.IsNotFound(err) {
			return err
		}

		return fmt.Errorf("producer service account deletion is pending")
	})
}

func (component *bpnWatcherComponent) restoreNode(ctx context.Context) error {
	test := component.fixture
	if len(test.nodes) == 0 {
		return nil
	}

	return bpnCleanupPollWithin(ctx, func(call context.Context) error {
		node, err := test.getNodeForCleanup(call, 0)
		if err != nil {
			return err
		}
		if _, exists := node.Labels[bpnWatcherRunLabel]; !exists {
			return bpnComponentNodeDataAbsent(node)
		}
		if node.Labels[bpnWatcherRunLabel] != test.name {
			return bpnPermanentError{fmt.Errorf("target Node run label changed")}
		}
		if err := component.checkNodeCleanupAuthority(call, node); err != nil {
			return err
		}
		annotations := map[string]interface{}{}
		for _, key := range bpnComponentAnnotations() {
			annotations[key] = nil
		}
		patch, err := json.Marshal(map[string]interface{}{
			"metadata": map[string]interface{}{
				"uid":             node.UID,
				"resourceVersion": node.ResourceVersion,
				"annotations":     annotations,
			},
			"status": map[string]interface{}{
				"conditions": []map[string]string{{"type": sbrparams.SBRStorageUnhealthyCondition, "$patch": "delete"}},
			},
		})
		if err != nil {
			return err
		}
		node, err = APIClient.CoreV1Interface.Nodes().
			Patch(call, node.Name, types.StrategicMergePatchType, patch, metav1.PatchOptions{}, "status")
		if err != nil {
			return err
		}
		values := map[string]interface{}{bpnWatcherRunLabel: nil, bpnHeartbeatGroup: nil}
		if previous, exists := test.nodes[0].initial.Labels[bpnWatcherRunLabel]; exists {
			values[bpnWatcherRunLabel] = previous
		}
		patch, err = json.Marshal(
			map[string]interface{}{
				"metadata": map[string]interface{}{
					"uid":             node.UID,
					"resourceVersion": node.ResourceVersion,
					"labels":          values,
				},
			},
		)
		if err != nil {
			return err
		}
		_, err = APIClient.CoreV1Interface.Nodes().
			Patch(call, node.Name, types.MergePatchType, patch, metav1.PatchOptions{})

		return err
	})
}

func bpnComponentNodeDataAbsent(node *corev1.Node) error {
	for _, key := range bpnComponentAnnotations() {
		if _, exists := node.Annotations[key]; exists {
			return bpnPermanentError{fmt.Errorf("the run marker is absent but Node annotation %s remains", key)}
		}
	}
	if _, exists := node.Labels[bpnHeartbeatGroup]; exists {
		return bpnPermanentError{fmt.Errorf("the run marker is absent but the heartbeat group label remains")}
	}
	if bpnStorageUnhealthyStatus(node) != "" {
		return bpnPermanentError{fmt.Errorf("the run marker is absent but the storage condition remains")}
	}

	return nil
}

func (component *bpnWatcherComponent) captureVolumes(ctx context.Context) error {
	if component.volumes == nil {
		component.volumes = map[string]types.UID{}
	}
	if component.claims == nil {
		component.claims = map[string]types.UID{}
	}
	component.captureClaimNames()
	if component.volume != nil {
		component.volumes[component.volume.Name] = component.volume.UID
	}
	claims, err := APIClient.CoreV1Interface.PersistentVolumeClaims(medik8sparams.OperatorNs).
		List(ctx, metav1.ListOptions{LabelSelector: bpnWatcherRunLabel + "=" + component.fixture.name})
	if err != nil {
		return err
	}
	for _, claim := range claims.Items {
		if err := component.captureClaimVolume(ctx, &claim); err != nil {
			return err
		}
	}

	volumes, err := APIClient.CoreV1Interface.PersistentVolumes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, volume := range volumes.Items {
		ref := volume.Spec.ClaimRef
		if ref == nil || ref.Namespace != medik8sparams.OperatorNs {
			continue
		}
		expected, tracked := component.claims[ref.Name]
		if !tracked {
			continue
		}
		if expected != "" && expected != ref.UID {
			return bpnPermanentError{fmt.Errorf("a recorded claim name now refers to another PVC UID")}
		}
		component.claims[ref.Name] = ref.UID
		if previous := component.volumes[volume.Name]; previous != "" && previous != volume.UID {
			return bpnPermanentError{fmt.Errorf("the cleanup PV UID changed")}
		}
		component.volumes[volume.Name] = volume.UID
	}

	return nil
}

func (component *bpnWatcherComponent) checkNodeCleanupAuthority(ctx context.Context, node *corev1.Node) error {
	configs, err := APIClient.Resource(schema.GroupVersionResource{
		Group: sbrparams.CRDGroup, Version: sbrparams.CRDVersion, Resource: "storagebasedremediationconfigs",
	}).
		List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	if len(configs.Items) != 0 {
		return fmt.Errorf("a configuration exists, preserve Node state")
	}
	if err := component.checkNodeConfigurationRecords(node); err != nil {
		return err
	}

	for _, key := range []string{"sbr.medik8s.io/agent-storage-observation", "sbr.medik8s.io/heartbeat-observation"} {
		if _, exists := node.Annotations[key]; exists {
			return bpnPermanentError{
				fmt.Errorf("the controlled fixture does not write %s, preserve the unexpected observation", key),
			}
		}
	}
	if bpnStorageUnhealthyStatus(node) != "" {
		var order bpnComponentOrder
		if err := json.Unmarshal([]byte(node.Annotations[bpnStorageOrderAnnotation]), &order); err != nil {
			return err
		}
		if component.probe == nil || order.Writer.AgentPodUID != component.probe.writer.pod.UID ||
			order.Writer.PVCUID != component.probe.claim.UID ||
			order.Writer.Incarnation != component.identity.Incarnation {
			return bpnPermanentError{
				fmt.Errorf("the current ordering record does not establish fixture condition ownership"),
			}
		}
	}
	if component.group == "" {
		component.group = node.Annotations[bpnHeartbeatGroup]
	}
	if node.Labels[bpnHeartbeatGroup] != "" && node.Labels[bpnHeartbeatGroup] != component.group {
		return bpnPermanentError{fmt.Errorf("the target heartbeat group changed")}
	}

	return nil
}

func (component *bpnWatcherComponent) checkNodeConfigurationRecords(node *corev1.Node) error {
	test := component.fixture
	if test.config == nil || test.config.GetUID() == "" {
		return bpnComponentNodeDataAbsent(node)
	}
	if err := bpnRetiredAssignment(node, test.config.GetUID()); err != nil {
		return err
	}
	for _, key := range []string{bpnConfigurationOwnerAnnotation, bpnStorageOrderAnnotation, bpnAssignmentAnnotation} {
		if node.Annotations[key] == "" {
			continue
		}
		var data struct {
			ConfigUID types.UID `json:"configUID"`
			NodeUID   types.UID `json:"nodeUID"`
			Writer    struct {
				ConfigUID types.UID `json:"configUID"`
				NodeUID   types.UID `json:"nodeUID"`
			} `json:"writer"`
		}
		if err := json.Unmarshal([]byte(node.Annotations[key]), &data); err != nil {
			return err
		}
		if (data.NodeUID != "" && data.NodeUID != node.UID) ||
			(data.Writer.NodeUID != "" && data.Writer.NodeUID != node.UID) {
			return bpnPermanentError{fmt.Errorf("node %s identifies another Node UID", key)}
		}
		if data.ConfigUID != test.config.GetUID() && data.Writer.ConfigUID != test.config.GetUID() {
			return bpnPermanentError{fmt.Errorf("node %s belongs to another configuration", key)}
		}
	}

	return nil
}

func (component *bpnWatcherComponent) captureClaimNames() {
	if component.fixture.podRecorder != nil {
		for _, sample := range component.fixture.podRecorder.Snapshot().Observations {
			pod := sample.Object
			if pod != nil && pod.Namespace == medik8sparams.OperatorNs &&
				pod.Labels[bpnWatcherRunLabel] == component.fixture.name {
				name := pod.Name + "-storage-probe"
				if _, exists := component.claims[name]; !exists {
					component.claims[name] = ""
				}
			}
		}
	}
}

func (component *bpnWatcherComponent) captureClaimVolume(
	ctx context.Context,
	claim *corev1.PersistentVolumeClaim,
) error {
	if previous := component.claims[claim.Name]; previous != "" && previous != claim.UID {
		return bpnPermanentError{fmt.Errorf("the recorded PVC name now belongs to another UID")}
	}
	component.claims[claim.Name] = claim.UID
	if claim.Spec.VolumeName == "" {
		return nil
	}
	volume, err := APIClient.CoreV1Interface.PersistentVolumes().Get(ctx, claim.Spec.VolumeName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if volume.Spec.ClaimRef == nil || volume.Spec.ClaimRef.UID != claim.UID {
		return bpnPermanentError{fmt.Errorf("the cleanup PV references another claim UID")}
	}
	if previous := component.volumes[volume.Name]; previous != "" && previous != volume.UID {
		return bpnPermanentError{fmt.Errorf("the cleanup PV UID changed")}
	}
	component.volumes[volume.Name] = volume.UID

	return nil
}
