package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrutils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	klabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

const bpnOwnerAnnotation = "sbr.medik8s.io/remediation-owner"

var bpnRecoveryFailed bool

type bpnNode struct {
	initial          *corev1.Node
	host             *helpers.PreparedNodeAccess
	boot             string
	rebootObservedAt time.Time
	watchdogTimeout  time.Duration
	recorder         *helpers.ObjectRecorder[*corev1.Node]
}

type bpnBootSample struct {
	At    time.Time
	Node  string
	ID    string
	Error string
}

type bpnFixture struct {
	allowAdditionalTargetBoots bool
	writers                    map[int]*bpnWriterProgress
	assignedProbe              *bpnWatcherProbe
	caseID                     string
	recoveryPeriod             time.Duration
	bootUnit                   string
	watcherGroupSize           int64
	peerOOSDelay               time.Duration
	nhcHealthyDelay            time.Duration
	nhcUnhealthyDuration       time.Duration
	ctx                        context.Context
	nodes                      []*bpnNode
	name                       string
	config, template, nhc      *unstructured.Unstructured
	namespace                  *corev1.Namespace
	requests                   []*unstructured.Unstructured
	crRecorder                 *helpers.ObjectRecorder[*unstructured.Unstructured]
	podRecorder                *helpers.ObjectRecorder[*corev1.Pod]
	workload                   *corev1.Pod
	faults                     []*sbrutils.BlockNetworkFault
	journalFaults              []*bpnOwnedJournalFault
	nhcRequests                map[types.UID]bool
	networks                   []sbrutils.BlockNetwork
	baseline                   time.Time
	samplingCancel             context.CancelFunc
	samplingDone               chan struct{}
	mu                         sync.Mutex
	samples                    []bpnBootSample
	labelsAdded                bool
	adminAdded                 bool
	hostSettings               *bpnHostSettings
	cleaning                   bool
	prepared                   bool
	disrupted                  bool
	// runnerAPIResolver overrides the runner-side API address resolution. It is
	// nil in production and set by the discovery tests.
	runnerAPIResolver func(context.Context, string) ([]sbrutils.BlockEndpoint, error)
	// nodeAPIHosts overrides the Node host connections that the internal API
	// fallback resolves on. It is nil in production and set by the discovery
	// tests.
	nodeAPIHosts []bpnNodeHost
	faultNodes   map[*sbrutils.BlockNetworkFault]int
	healthFaults map[int]sbrutils.BlockFaultEvidence
	released     map[types.UID]time.Time
	quietSince   time.Time
}

func bpnResource(kind string) dynamic.ResourceInterface {
	return APIClient.Resource(schema.GroupVersionResource{
		Group: sbrparams.CRDGroup, Version: sbrparams.CRDVersion, Resource: kind,
	}).Namespace(medik8sparams.OperatorNs)
}

func newBPNFixture(caseID string) *bpnFixture {
	GinkgoHelper()
	if bpnRecoveryFailed {
		Skip("BLOCKED: an earlier case did not restore the cluster")
	}
	test := &bpnFixture{
		ctx: context.Background(), caseID: caseID, recoveryPeriod: sbrparams.BPNRecoveryPeriod,
		nhcUnhealthyDuration: sbrparams.BPNNHCUnhealthyDuration,
		nhcHealthyDelay:      sbrparams.BPNNHCHealthyDelay, peerOOSDelay: sbrparams.BPNPeerOOSDelay,
		name: "sbr-bpn-" + strings.ToLower(strings.TrimPrefix(caseID, "RHWA-2092-")),
	}
	DeferCleanup(test.cleanup)

	return test
}

func (test *bpnFixture) callAPIWithNodeIdentityChecks(operation func(context.Context) error) error {
	if !test.cleaning {
		if err := test.checkNodeIdentities(); err != nil {
			return err
		}
	}

	ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNAPICall)
	defer cancel()

	if err := operation(ctx); err != nil {
		return err
	}

	if !test.cleaning {
		return test.checkNodeIdentities()
	}

	return nil
}

func (test *bpnFixture) waitForAPICheck(timeout time.Duration, reason string, operation func(context.Context) error) {
	GinkgoHelper()
	Eventually(func() error {
		return bpnRetryResult(test.callAPIWithNodeIdentityChecks(operation))
	}, timeout, sbrparams.BPNPoll).
		Should(Succeed(), reason)
}

func (test *bpnFixture) prepareNodesAndCreateSBRConfig() {
	GinkgoHelper()
	test.selectWorkersAndPrepareHostAccess()
	storageClass, err := sbrutils.DiscoverRBDStorageClass(test.ctx, APIClient, sbrparams.SBRRBDStorageClass)
	if err != nil {
		Skip(fmt.Sprintf("BLOCKED: RBD storage: %v", err))
	}

	test.startNodeSBRAndPodRecorders()
	test.startHostBootIDSampling()
	test.labelsAdded = true
	for _, node := range test.nodes {
		Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
			current, getErr := APIClient.CoreV1Interface.Nodes().Get(ctx, node.initial.Name, metav1.GetOptions{})
			if getErr != nil {
				return getErr
			}
			if current.UID != node.initial.UID {
				return fmt.Errorf("node %s UID changed", current.Name)
			}
			if current.Labels == nil {
				current.Labels = map[string]string{}
			}
			current.Labels["tests.medik8s.io/block-per-node"] = test.name
			_, getErr = APIClient.CoreV1Interface.Nodes().Update(ctx, current, metav1.UpdateOptions{})

			return getErr
		})).To(Succeed(), "The test must label Node %s", node.initial.Name)
	}

	test.config = buildSBRC(test.name, map[string]interface{}{
		"nodeSelector":            map[string]interface{}{"tests.medik8s.io/block-per-node": test.name},
		"sharedStorageVolumeMode": "BlockPerNode", "sharedStorageClass": storageClass,
		"ioTimeout": "15s", "sbrTimeoutSeconds": int64(sbrparams.BPNSBRTimeoutSeconds),
		"maxConsecutiveFailures": int64(sbrparams.BPNMaxConsecutiveFailures),
		"totalOutageGracePeriod": "60s", "autonomousRebootRecoveryPeriod": test.recoveryPeriod.String(),
		"detectOnlyMode": "Disabled", "watchdogPath": sbrparams.AgentDefaultWatchdogPath,
		"bootUnitEnabled": test.bootUnit != "",
	})
	if test.bootUnit != "" {
		timeout := sbrparams.BPNBootUnitTimeout.String()
		Expect(unstructured.SetNestedField(test.config.Object, timeout, "spec", "bootUnitTimeout")).
			To(Succeed(), "The test must set the boot unit timeout")
	}
	if test.watcherGroupSize > 0 {
		Expect(unstructured.SetNestedField(test.config.Object, test.watcherGroupSize, "spec", "watcherGroupSize")).
			To(Succeed(), "The test must set the watcher group size")
	}
	if test.peerOOSDelay != sbrparams.BPNPeerOOSDelay {
		Expect(unstructured.SetNestedField(test.config.Object, test.peerOOSDelay.String(), "spec", "peerOOSDelay")).
			To(Succeed(), "The test must store the selected peer OOS delay")
	}
	expectedConfigSpec, _, err := unstructured.NestedMap(test.config.Object, "spec")
	Expect(err).NotTo(HaveOccurred())
	Expect(test.callAPIWithNodeIdentityChecks(
		func(ctx context.Context) error { return APIClient.Create(ctx, test.config) },
	)).To(Succeed(),
		"BlockPerNode configuration must accept the proposed API")
	test.config = test.readAndAssertStoredSpec(
		test.config, expectedConfigSpec, bpnResource("storagebasedremediationconfigs"))
	DeferCleanup(func() {
		if !test.prepared && CurrentSpecReport().Failed() {
			test.reportDaemonSetCreationEvents()
		}
	})
}

func (test *bpnFixture) selectWorkersAndPrepareHostAccess() {
	GinkgoHelper()
	var nodeList *corev1.NodeList
	Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
		var err error
		nodeList, err = APIClient.CoreV1Interface.Nodes().List(ctx, metav1.ListOptions{
			LabelSelector: "node-role.kubernetes.io/worker",
		})

		return err
	})).To(Succeed(), "The runner must list worker Nodes")
	workers, err := bpnValidateAndSortWorkerNodes(nodeList.Items)
	Expect(err).NotTo(HaveOccurred(), "%s requires a valid worker topology", test.caseID)
	test.nodes = workers
	test.skipIfRemediationConflicts()
	test.recordOperatorImages()
	for _, node := range test.nodes {
		node.host, err = helpers.PrepareNodeAccess(test.ctx, APIClient, node.initial.Name,
			node.initial.UID, sbrparams.BPNObserverStart)
		if err != nil {
			Skip(fmt.Sprintf("BLOCKED: prepare SSH for Node %s: %v", node.initial.Name, err))
		}

		node.boot, err = node.host.BootID(test.ctx, sbrparams.BPNHostCall)
		Expect(err).NotTo(HaveOccurred(), "Node %s must expose its actual boot ID", node.initial.Name)
		Expect(node.boot).NotTo(BeEmpty(), "Node %s must have a nonempty host boot ID", node.initial.Name)
		Expect(node.boot).To(Equal(node.initial.Status.NodeInfo.BootID),
			"Node %s API and host boot IDs must match", node.initial.Name)
	}
}

func bpnValidateAndSortWorkerNodes(workers []corev1.Node) ([]*bpnNode, error) {
	if len(workers) < sbrparams.BPNMinWorkers {
		return nil, fmt.Errorf("the test needs at least %d worker Nodes, found %d", sbrparams.BPNMinWorkers, len(workers))
	}
	nodes := make([]*bpnNode, 0, len(workers))
	for nodeIndex := range workers {
		node := &workers[nodeIndex]
		_, controlPlane := node.Labels["node-role.kubernetes.io/control-plane"]
		_, master := node.Labels["node-role.kubernetes.io/master"]
		if controlPlane || master || node.Status.NodeInfo.OperatingSystem != "linux" || !isNodeSchedulable(node) {
			return nil, fmt.Errorf("worker Node %q must be a Ready, schedulable Linux Node outside the control plane", node.Name)
		}
		nodes = append(nodes, &bpnNode{initial: node.DeepCopy()})
	}
	sort.Slice(nodes, func(left, right int) bool {
		return nodes[left].initial.Name < nodes[right].initial.Name
	})

	return nodes, nil
}

func (test *bpnFixture) workerIndices() []int {
	indices := make([]int, len(test.nodes))
	for nodeIndex := range indices {
		indices[nodeIndex] = nodeIndex
	}

	return indices
}

func (test *bpnFixture) peerIndices() []int {
	return test.workerIndices()[1:]
}

func (test *bpnFixture) recordOperatorImages() {
	GinkgoHelper()
	var pods *corev1.PodList
	Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
		var err error
		pods, err = APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).List(ctx, metav1.ListOptions{})

		return err
	})).To(Succeed(), "The runner must record installed operator image identities")
	images := make([]map[string]interface{}, 0, len(pods.Items))
	for _, pod := range pods.Items {
		containers := make([]map[string]string, 0, len(pod.Spec.Containers)+len(pod.Spec.InitContainers))
		imageIDs := map[string]string{}
		for _, status := range append(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses...) {
			imageIDs[status.Name] = status.ImageID
		}
		for _, container := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
			containers = append(containers, map[string]string{
				"name": container.Name, "image": container.Image, "imageID": imageIDs[container.Name],
			})
		}
		images = append(images, map[string]interface{}{
			"pod": pod.Name, "uid": pod.UID, "node": pod.Spec.NodeName, "containers": containers,
		})
	}
	AddReportEntry("bpn-existing-operator-images", images, ReportEntryVisibilityNever)
}

func (test *bpnFixture) readAndAssertStoredSpec(object *unstructured.Unstructured, expected map[string]interface{},
	resource dynamic.ResourceInterface,
) *unstructured.Unstructured {
	GinkgoHelper()
	var stored *unstructured.Unstructured
	Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
		var err error
		stored, err = resource.Get(ctx, object.GetName(), metav1.GetOptions{})

		return err
	})).To(Succeed(), "The runner must read back %s %s", object.GetKind(), object.GetName())
	Expect(stored.GetUID()).To(Equal(object.GetUID()), "%s identity must remain unchanged", object.GetKind())
	for field, value := range expected {
		actual, found, err := unstructured.NestedFieldNoCopy(stored.Object, "spec", field)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue(), "%s must preserve spec.%s", object.GetKind(), field)
		switch field {
		case "ioTimeout", "totalOutageGracePeriod", "autonomousRebootRecoveryPeriod",
			"healthyDelay", "bootUnitTimeout", "peerOOSDelay":
			actualText, actualIsString := actual.(string)
			Expect(actualIsString).To(BeTrue(), "%s spec.%s must be a duration string", object.GetKind(), field)
			expectedText, expectedIsString := value.(string)
			Expect(expectedIsString).To(BeTrue(), "The expected spec.%s must be a duration string", field)
			actual, err = time.ParseDuration(actualText)
			Expect(err).NotTo(HaveOccurred(), "%s spec.%s must contain a valid duration", object.GetKind(), field)
			value, err = time.ParseDuration(expectedText)
			Expect(err).NotTo(HaveOccurred(), "The expected spec.%s must contain a valid duration", field)
		}
		Expect(actual).To(Equal(value), "%s must preserve the fixed spec.%s", object.GetKind(), field)
	}

	return stored
}

func (test *bpnFixture) skipIfRemediationConflicts() {
	for _, resource := range []struct{ group, version, resource string }{
		{sbrparams.CRDGroup, sbrparams.CRDVersion, "storagebasedremediationconfigs"},
		{"self-node-remediation.medik8s.io", "v1alpha1", "selfnoderemediationconfigs"},
		{"remediation.medik8s.io", "v1alpha1", "nodehealthchecks"},
	} {
		var existing *unstructured.UnstructuredList
		Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
			var err error
			existing, err = APIClient.Resource(schema.GroupVersionResource{
				Group: resource.group, Version: resource.version,
				Resource: resource.resource,
			}).List(ctx, metav1.ListOptions{})
			if apierrors.IsNotFound(err) {
				return nil
			}

			return err
		})).To(Succeed(), "The runner must check existing remediation policies")
		if existing == nil {
			continue
		}
		for _, object := range existing.Items {
			if resource.resource == "storagebasedremediationconfigs" {
				Skip(fmt.Sprintf("BLOCKED: existing SBR configuration %s/%s UID %s deletionTimestamp=%v",
					object.GetNamespace(), object.GetName(), object.GetUID(), object.GetDeletionTimestamp()))
			}
			// An unselected configuration can select any worker. Do not modify it to make this test eligible.
			if test.policySelectsWorkers(&object) {
				Skip(fmt.Sprintf("BLOCKED: existing %s %s can act on a selected worker", resource.resource, object.GetName()))
			}
		}
	}

	var requests *unstructured.UnstructuredList
	Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
		var err error
		requests, err = APIClient.Resource(schema.GroupVersionResource{
			Group: sbrparams.CRDGroup, Version: sbrparams.CRDVersion, Resource: "storagebasedremediations",
		}).List(ctx, metav1.ListOptions{})

		return err
	})).To(Succeed(), "The runner must check existing SBR requests in every namespace")
	for _, request := range requests.Items {
		for _, node := range test.nodes {
			if request.GetName() == node.initial.Name {
				Skip(fmt.Sprintf("BLOCKED: existing SBR CR %s/%s can act on selected Node %s",
					request.GetNamespace(), request.GetName(), node.initial.Name))
			}
		}
	}
}

func (test *bpnFixture) requireWatchdogDeviceAndTimeout(node *bpnNode) {
	GinkgoHelper()
	output, err := node.host.Run(test.ctx, sbrparams.BPNHostCall,
		"sudo sh -c 'test -c /dev/watchdog && cat /sys/class/watchdog/watchdog0/timeout'")
	if err != nil {
		Skip(fmt.Sprintf("BLOCKED: Node %s needs /dev/watchdog and a readable sysfs timeout after SBR agent startup: %v",
			node.initial.Name, err),
		)
	}

	seconds, err := strconv.Atoi(strings.TrimSpace(output))
	if err != nil || seconds <= 0 || seconds > int(sbrparams.BPNWatchdogMaxTimeout/time.Second) {
		Skip(fmt.Sprintf("BLOCKED: Node %s watchdog timeout must be greater than zero and at most 120s, found %q",
			node.initial.Name, strings.TrimSpace(output)))
	}

	node.watchdogTimeout = time.Duration(seconds) * time.Second
}

func (test *bpnFixture) policySelectsWorkers(object *unstructured.Unstructured) bool {
	selector, found, _ := unstructured.NestedMap(object.Object, "spec", "selector")
	if found {
		data, _ := json.Marshal(selector)
		parsed := metav1.LabelSelector{}
		if json.Unmarshal(data, &parsed) != nil {
			return true
		}
		match, err := metav1.LabelSelectorAsSelector(&parsed)
		if err != nil {
			return true
		}
		for _, node := range test.nodes {
			if match.Matches(klabels.Set(node.initial.Labels)) {
				return true
			}
		}

		return false
	}

	match, found, err := unstructured.NestedStringMap(object.Object, "spec", "nodeSelector")
	if err != nil || !found || len(match) == 0 {
		return true
	}
	for _, node := range test.nodes {
		matches := true
		for key, value := range match {
			if node.initial.Labels[key] != value {
				matches = false
			}
		}
		if matches {
			return true
		}
	}

	return false
}

const bpnNHCPauseRequest = "sbr-block-test"

func (test *bpnFixture) createNHCAndSBRTemplate(paused, targetOnly bool) {
	GinkgoHelper()
	selector := map[string]interface{}{"tests.medik8s.io/block-per-node": test.name}
	minHealthy := int64(len(test.nodes) - 1)
	if targetOnly {
		hostname := test.nodes[0].initial.Labels[corev1.LabelHostname]
		Expect(hostname).NotTo(BeEmpty(), "The target must have a hostname label for the NHC selector")
		for _, peer := range test.nodes[1:] {
			Expect(peer.initial.Labels[corev1.LabelHostname]).NotTo(Equal(hostname),
				"The NHC selector must exclude peer Node %s", peer.initial.Name)
		}
		selector[corev1.LabelHostname] = hostname
		minHealthy = 0
	}
	test.template = buildSBRUnstructured("StorageBasedRemediationTemplate", test.name,
		map[string]interface{}{"template": map[string]interface{}{"spec": map[string]interface{}{}}})
	Expect(test.callAPIWithNodeIdentityChecks(
		func(ctx context.Context) error { return APIClient.Create(ctx, test.template) },
	)).To(Succeed())
	test.nhc = buildNHC(test.name)
	_ = unstructured.SetNestedField(test.nhc.Object, minHealthy, "spec", "minHealthy")
	_ = unstructured.SetNestedField(test.nhc.Object, test.nhcHealthyDelay.String(), "spec", "healthyDelay")
	_ = unstructured.SetNestedField(test.nhc.Object, map[string]interface{}{
		"matchLabels": selector,
	}, "spec", "selector")
	_ = unstructured.SetNestedField(test.nhc.Object, []interface{}{map[string]interface{}{
		"type": sbrparams.SBRStorageUnhealthyCondition, "status": "True", "duration": test.nhcUnhealthyDuration.String(),
	}}, "spec", "unhealthyConditions")
	_ = unstructured.SetNestedField(test.nhc.Object, test.name, "spec", "remediationTemplate", "name")
	if paused {
		_ = unstructured.SetNestedStringSlice(test.nhc.Object, []string{bpnNHCPauseRequest}, "spec", "pauseRequests")
	}

	expectedSpec, _, err := unstructured.NestedMap(test.nhc.Object, "spec")
	Expect(err).NotTo(HaveOccurred())
	Expect(test.callAPIWithNodeIdentityChecks(
		func(ctx context.Context) error { return APIClient.Create(ctx, test.nhc) },
	)).To(Succeed(),
		"NHC must accept the fixed storage-only policy")
	test.nhc = test.readAndAssertStoredSpec(test.nhc, expectedSpec, APIClient.Resource(schema.GroupVersionResource{
		Group: sbrparams.NHCAPIGroup, Version: sbrparams.NHCAPIVersion, Resource: "nodehealthchecks",
	}))
	pauseRequests, _, err := unstructured.NestedStringSlice(test.nhc.Object, "spec", "pauseRequests")
	Expect(err).NotTo(HaveOccurred())
	if !paused {
		Expect(pauseRequests).To(BeEmpty(), "The active NHC policy must have no pause requests")
	} else {
		Expect(pauseRequests).To(Equal([]string{bpnNHCPauseRequest}),
			"The NHC policy must keep exactly the test pause request")
	}
	for _, field := range []string{"stormCooldownDuration", "escalatingRemediations", "maxUnhealthy"} {
		_, found, readErr := unstructured.NestedFieldNoCopy(test.nhc.Object, "spec", field)
		Expect(readErr).NotTo(HaveOccurred())
		Expect(found).To(BeFalse(), "The fixed NHC policy must omit spec.%s", field)
	}
}

func (test *bpnFixture) checkAgentReadiness(ctx context.Context) error {
	return test.checkAgentState(ctx, nil, false)
}

func (test *bpnFixture) checkAgentState(
	ctx context.Context, runningTargetContainers map[string]bool, targetStorageUnhealthy bool,
) error {
	pods, err := APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).List(ctx,
		metav1.ListOptions{LabelSelector: "sbrconfig=" + test.name})
	if err != nil {
		return err
	}
	for index, node := range test.nodes {
		var runningContainers map[string]bool
		if index == 0 {
			runningContainers = runningTargetContainers
		}
		storageUnhealthy := index == 0 && targetStorageUnhealthy
		if err := bpnCheckNodeOperands(
			pods.Items, test.name, node.initial.Name, runningContainers, storageUnhealthy,
		); err != nil {
			return err
		}
	}

	return nil
}

func bpnCheckNodeOperands(
	pods []corev1.Pod, configName, nodeName string, runningContainers map[string]bool, storageUnhealthy bool,
) error {
	for index := range pods {
		pod := &pods[index]
		if !bpnSelectedAgentPod(pod, configName, nodeName) {
			continue
		}
		if bpnOperandPodMatchesExpectedState(pod, runningContainers, storageUnhealthy) {
			return nil
		}
	}
	agentState := "Ready"
	if storageUnhealthy {
		agentState = "Running"
	}

	return fmt.Errorf("node %s requires a %s agent",
		nodeName, agentState)
}

func bpnOperandPodMatchesExpectedState(
	pod *corev1.Pod, runningContainers map[string]bool, allowUnreadyAgent bool,
) bool {
	if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return false
	}
	if !allowUnreadyAgent && !bpnPodReady(pod) {
		return false
	}
	for _, container := range pod.Spec.Containers {
		ready := false
		readyRequired := !allowUnreadyAgent || container.Name != sbrparams.AgentContainerName
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == container.Name && (!readyRequired || status.Ready) && status.State.Running != nil {
				_, id, _ := strings.Cut(status.ContainerID, "://")
				ready = runningContainers == nil || runningContainers[id]

				break
			}
		}
		if !ready {
			return false
		}
	}

	return true
}

func bpnPodReady(pod *corev1.Pod) bool {
	if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}

	return false
}

func (test *bpnFixture) nodesEvidence() []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(test.nodes))
	for _, node := range test.nodes {
		result = append(result, map[string]interface{}{
			"name": node.initial.Name, "uid": node.initial.UID,
			"bootID": node.boot, "addresses": node.initial.Status.Addresses, "watchdogPath": sbrparams.AgentDefaultWatchdogPath,
			"watchdogTimeout": node.watchdogTimeout.String(),
		})
	}

	return result
}

func (test *bpnFixture) getNode(ctx context.Context, index int) (*corev1.Node, error) {
	node, err := APIClient.CoreV1Interface.Nodes().Get(ctx, test.nodes[index].initial.Name, metav1.GetOptions{})
	if err == nil && node.UID != test.nodes[index].initial.UID {
		return nil, bpnPermanentError{fmt.Errorf("node UID changed for %s", node.Name)}
	}

	return node, err
}

func (test *bpnFixture) createActiveNHCAndSBRTemplate() {
	test.createNHCAndSBRTemplate(false, false)
}

func (test *bpnFixture) createPausedNHCAndSBRTemplate() {
	test.createNHCAndSBRTemplate(true, false)
}

func (test *bpnFixture) createActiveTargetOnlyNHCAndSBRTemplate() {
	test.createNHCAndSBRTemplate(false, true)
}

func (test *bpnFixture) setNHCRequestCreationPaused(paused bool) {
	GinkgoHelper()
	test.waitForAPICheck(sbrparams.BPNFaultReady, "NHC must reconcile the requested pause state",
		func(ctx context.Context) error { return test.reconcileNHCPause(ctx, paused) })
}

func (test *bpnFixture) reconcileNHCPause(ctx context.Context, paused bool) error {
	resource := APIClient.Resource(schema.GroupVersionResource{
		Group: sbrparams.NHCAPIGroup, Version: sbrparams.NHCAPIVersion, Resource: "nodehealthchecks",
	})
	current, err := resource.Get(ctx, test.nhc.GetName(), metav1.GetOptions{})
	if err != nil {
		return err
	}
	if current.GetUID() != test.nhc.GetUID() {
		return bpnPermanentError{fmt.Errorf("the test NHC UID changed")}
	}
	requests, _, err := unstructured.NestedStringSlice(current.Object, "spec", "pauseRequests")
	if err != nil {
		return err
	}
	if len(requests) > 1 || (len(requests) == 1 && requests[0] != bpnNHCPauseRequest) {
		return bpnPermanentError{fmt.Errorf("the test NHC has an external pause request")}
	}
	if paused != (len(requests) == 1) {
		unstructured.RemoveNestedField(current.Object, "spec", "pauseRequests")
		if paused {
			err := unstructured.SetNestedStringSlice(
				current.Object, []string{bpnNHCPauseRequest}, "spec", "pauseRequests")
			if err != nil {
				return err
			}
		}
		current, err = resource.Update(ctx, current, metav1.UpdateOptions{})
		if err != nil {
			return err
		}
	}
	test.nhc = current
	phase, _, err := unstructured.NestedString(current.Object, "status", "phase")
	if err != nil {
		return err
	}
	if (paused && phase == "Paused") || (!paused && (phase == "Enabled" || phase == "Remediating")) {
		return nil
	}

	return fmt.Errorf("NHC phase %q has not reached the requested pause state", phase)
}

func (test *bpnFixture) waitForAgentAndStorageReadiness() {
	if test.writerChecksRequired() {
		test.waitForWriterProgress()
	}
	test.waitForAPICheck(
		sbrparams.BPNAgentReady, "Each selected Node must run an agent", test.checkAgentReadiness)
	test.waitForHealthyStorage()
	// The agent can create /dev/watchdog by loading softdog during startup.
	for _, node := range test.nodes {
		test.requireWatchdogDeviceAndTimeout(node)
	}
}

func (test *bpnFixture) observeAndRecordHealthyBaseline(duration time.Duration) {
	GinkgoHelper()
	test.baseline = time.Now()
	test.quietSince = test.baseline
	test.prepared = true
	test.observeHealthyWithoutRequests(duration)
	storageClass, _, _ := unstructured.NestedString(test.config.Object, "spec", "sharedStorageClass")
	recoveryPeriod, _, _ := unstructured.NestedString(test.config.Object, "spec", "autonomousRebootRecoveryPeriod")
	AddReportEntry("bpn-identities", map[string]interface{}{
		"case": test.caseID, "configUID": test.config.GetUID(),
		"storageClass": storageClass, "profile": recoveryPeriod, "nodes": test.nodesEvidence(),
	})
}
