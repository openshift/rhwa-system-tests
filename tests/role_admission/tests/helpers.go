package tests

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/deployment"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/role_admission/internal/roleadmissionparams"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// boundaryOperator describes one workload-availability operator whose
// controller-side trusted-namespace gate the boundary specs exercise. The
// remediation operators deploy no admission webhook: the API server accepts a
// remediation CR in any namespace, and the operator's controller must ignore
// every CR created outside its trusted namespaces (the operator namespace and
// the openshift-workload-availability prefix) instead of acting on it with its
// cluster-wide privileges.
type boundaryOperator struct {
	// name is the operator abbreviation used in output (FAR, SNR, SBR, MDR).
	name string
	// kind is the remediation CR kind the operator acts on. The CR is named
	// after the node it targets.
	kind string
	// group is the CR's API group.
	group string
	// deploymentName is the operator's controller-manager deployment in the
	// operator namespace, used to find the pods whose logs carry the denial
	// when logSourcePodLabels is nil.
	deploymentName string
	// logSourcePodLabels, when set, selects the pods whose logs carry the
	// denial line directly by label. It is needed when the operator's
	// remediation reconciler does not run in its controller-manager
	// Deployment -- SBR runs its StorageBasedRemediation reconciler in the
	// sbr-agent DaemonSet (cmd/sbr-agent), so the denial comes from the
	// agent pods. nil means the deploymentName selector is the log source.
	logSourcePodLabels map[string]string
	// spec is the minimal CR spec the API server accepts against the CRD
	// schema; nil when the kind has no required spec fields.
	spec map[string]interface{}
	// denialLogMarker is the log message the controller's trusted-namespace
	// gate emits when it ignores a foreign-namespace CR.
	denialLogMarker string
	// remediationTaintKeys are the taint keys the operator puts on a node
	// when it really remediates it; nil when it fences through other means.
	remediationTaintKeys []string
}

// sbrAgentAvailable records whether the sbr-agent DaemonSet (which hosts the
// StorageBasedRemediation reconciler and its trusted-namespace gate) is
// Running on this cluster. It is probed once in BeforeAll by
// ensureSBRAgentRunning; when false the SBR leg falls back to the
// manager-side StorageBasedRemediationConfig boundary, which runs everywhere.
var sbrAgentAvailable bool

// boundaryOperators returns the four remediation operators the boundary specs
// cycle through, one at a time -- three when roleadmissionparams.SkipSBR is
// set (ROLE_ADMISSION_SKIP_SBR=true, for older RHWA versions without SBR
// installed), in which case SBR is omitted entirely: no setup, no CRs, no
// logs. The operator facts come from roleadmissionparams, which duplicates
// the operator params packages
// (farparams, snrparams, sbrparams, mdrparams) because Go's
// internal-package rule blocks importing them from another suite -- keep them
// in sync.
func boundaryOperators() []boundaryOperator {
	// The StorageBasedRemediation reconciler -- and its gate -- does
	// NOT run in the controller-manager (cmd/main.go registers only
	// the StorageBasedRemediationConfig controller there); it runs in
	// the sbr-agent DaemonSet (cmd/sbr-agent), which the config
	// controller creates only when a StorageBasedRemediationConfig CR
	// exists. Every agent pod watches StorageBasedRemediation CRs
	// cluster-wide, so every agent logs the denial.
	sbr := boundaryOperator{
		name:           "SBR",
		kind:           "StorageBasedRemediation",
		group:          roleadmissionparams.SBRCRDGroup,
		deploymentName: roleadmissionparams.SBROperatorDeploymentName,
		logSourcePodLabels: map[string]string{
			roleadmissionparams.SBRAgentLabelKey: roleadmissionparams.SBRAgentLabelValue,
		},
		spec:            nil,
		denialLogMarker: "Ignoring StorageBasedRemediation in untrusted namespace",
		// SBR fences through storage; it does not taint the node.
		remediationTaintKeys: nil,
	}
	if !sbrAgentAvailable {
		// No sbr-agent can roll on this cluster (no RWX-capable
		// StorageClass, and no pre-existing agent): the SBR operator's
		// config controller refuses to create the agent DaemonSet without
		// shared storage, so StorageBasedRemediation CRs have no controller
		// at all and their boundary is vacuously enforced. The
		// StorageBasedRemediationConfig controller in the manager carries
		// the same trusted-namespace gate and runs on every cluster: a
		// foreign StorageBasedRemediationConfig would otherwise make the
		// manager create PVCs, RBAC and DaemonSets in the tenant namespace.
		// Test that manager-side gate instead of failing the whole suite.
		sbr.kind = "StorageBasedRemediationConfig"
		sbr.logSourcePodLabels = nil
		sbr.spec = map[string]interface{}{"sharedStorageClass": "boundary-fallback"}
		sbr.denialLogMarker = "Ignoring StorageBasedRemediationConfig in untrusted namespace"
	}

	operators := []boundaryOperator{
		{
			name:           "FAR",
			kind:           "FenceAgentsRemediation",
			group:          roleadmissionparams.FARCRDGroup,
			deploymentName: roleadmissionparams.FAROperatorDeploymentName,
			// The CRD requires spec.agent to match the fence_ prefix, and
			// FAR's own spec-validation webhook (vfenceagentsremediation.kb.io,
			// pre-existing and unrelated to the trusted-namespace boundary)
			// rejects a CR with no parameters at all. A shared parameter
			// carrying the {{ .NodeName }} template satisfies both: it
			// renders per node, which is what the validator requires, and it
			// can never fence anything real without node secrets. The
			// trusted-namespace gate runs before the controller ever looks
			// at the spec.
			spec: map[string]interface{}{
				"agent": "fence_ipmilan",
				"sharedparameters": map[string]interface{}{
					"ip": "{{ .NodeName }}",
				},
			},
			denialLogMarker:      "Ignoring FenceAgentsRemediation in untrusted namespace",
			remediationTaintKeys: []string{roleadmissionparams.FenceAgentsRemediationTaintKey},
		},
		{
			name:            "SNR",
			kind:            "SelfNodeRemediation",
			group:           roleadmissionparams.SNRCRDGroup,
			deploymentName:  roleadmissionparams.SNROperatorDeploymentName,
			spec:            nil,
			denialLogMarker: "Ignoring SelfNodeRemediation in untrusted namespace",
			remediationTaintKeys: []string{
				roleadmissionparams.SelfNodeRemediationTaintKey,
			},
		},
		sbr,
		{
			name:            "MDR",
			kind:            "MachineDeletionRemediation",
			group:           roleadmissionparams.MDRCRDGroup,
			deploymentName:  roleadmissionparams.MDROperatorDeploymentName,
			spec:            nil,
			denialLogMarker: "Ignoring MachineDeletionRemediation in untrusted namespace",
			// MDR deletes the Machine backing the node; it does not taint it.
			remediationTaintKeys: nil,
		},
	}

	if roleadmissionparams.SkipSBR {
		// ROLE_ADMISSION_SKIP_SBR=true (older RHWA versions without SBR
		// installed): omit SBR entirely -- no setup, no CRs, no logs.
		operators = slices.DeleteFunc(operators, func(operator boundaryOperator) bool {
			return operator.name == "SBR"
		})
	}

	return operators
}

// gvk returns the GroupVersionKind of the operator's remediation CR.
func (operator boundaryOperator) gvk() schema.GroupVersionKind {
	return schema.GroupVersionKind{
		Group:   operator.group,
		Version: roleadmissionparams.BoundaryCRDVersion,
		Kind:    operator.kind,
	}
}

// nodeBaseline captures the pre-test state of the real target node so the
// real-node spec can prove the foreign-namespace CRs never remediated it.
type nodeBaseline struct {
	name              string
	bootID            string
	creationTimestamp metav1.Time
}

// verifyNotRemediated checks the externally observable invariants a real node
// named by foreign-namespace remediation CRs must keep while every
// trusted-namespace gate holds: it stays Ready, keeps its boot ID and
// creation timestamp, and never gains a remediation taint.
func (b *nodeBaseline) verifyNotRemediated(ctx context.Context) error {
	node := &corev1.Node{}
	if err := APIClient.Get(ctx, client.ObjectKey{Name: b.name}, node); err != nil {
		return fmt.Errorf("failed to get target node %s: %w", b.name, err)
	}

	if !helpers.IsNodeReady(node) {
		return fmt.Errorf("target node %s is not Ready", b.name)
	}

	if bootID := node.Status.NodeInfo.BootID; bootID != b.bootID {
		return fmt.Errorf("target node %s boot ID changed %s -> %s (node rebooted)",
			b.name, b.bootID, bootID)
	}

	if !node.CreationTimestamp.Equal(&b.creationTimestamp) {
		return fmt.Errorf("target node %s creation timestamp changed (node re-created)", b.name)
	}

	for _, taint := range node.Spec.Taints {
		for _, key := range boundaryRemediationTaintKeys() {
			if taint.Key == key {
				return fmt.Errorf("target node %s gained remediation taint %q", b.name, taint.Key)
			}
		}
	}

	return nil
}

// boundaryRemediationTaintKeys collects the taint keys any of the four
// operators puts on a node when it really remediates it, plus the shared
// out-of-service taint.
func boundaryRemediationTaintKeys() []string {
	keys := []string{roleadmissionparams.OutOfServiceTaintKey}

	for _, operator := range boundaryOperators() {
		keys = append(keys, operator.remediationTaintKeys...)
	}

	return keys
}

// listMasterNodes returns all master/control-plane nodes, trying both
// the "master" and "control-plane" role labels for OCP 4.14+ compat.
func listMasterNodes(ctx context.Context, k8sClient client.Client) (*corev1.NodeList, error) {
	nodeList := &corev1.NodeList{}

	// Try "master" label first (OCP <= 4.13).
	if err := k8sClient.List(ctx, nodeList,
		client.MatchingLabels{"node-role.kubernetes.io/master": ""}); err != nil {
		return nil, fmt.Errorf("failed to list master nodes: %w", err)
	}

	// Fall back to "control-plane" label (OCP 4.14+).
	if len(nodeList.Items) == 0 {
		if err := k8sClient.List(ctx, nodeList,
			client.MatchingLabels{"node-role.kubernetes.io/control-plane": ""}); err != nil {
			return nil, fmt.Errorf("failed to list control-plane nodes: %w", err)
		}
	}

	sort.Slice(nodeList.Items, func(i, j int) bool {
		return nodeList.Items[i].Name < nodeList.Items[j].Name
	})

	return nodeList, nil
}

// selectMasterNode returns a Ready master node that is not in the
// excludeNodes list. Tries both "master" and "control-plane" role labels.
func selectMasterNode(
	ctx context.Context, k8sClient client.Client, excludeNodes ...string,
) (*corev1.Node, error) {
	nodeList, err := listMasterNodes(ctx, k8sClient)
	if err != nil {
		return nil, err
	}

	excluded := make(map[string]bool, len(excludeNodes))
	for _, name := range excludeNodes {
		excluded[name] = true
	}

	for i := range nodeList.Items {
		node := &nodeList.Items[i]

		if excluded[node.Name] || node.Spec.Unschedulable {
			continue
		}

		if helpers.IsNodeReady(node) {
			return node, nil
		}
	}

	return nil, fmt.Errorf(
		"no eligible Ready master node found (excluded: %v)", excludeNodes)
}

// countReadyMasterNodes returns the number of Ready master/control-plane nodes.
func countReadyMasterNodes(ctx context.Context, k8sClient client.Client) (int, error) {
	nodeList, err := listMasterNodes(ctx, k8sClient)
	if err != nil {
		return 0, err
	}

	count := 0

	for i := range nodeList.Items {
		if helpers.IsNodeReady(&nodeList.Items[i]) {
			count++
		}
	}

	return count, nil
}

// createBoundaryNamespace creates a generated namespace that matches no
// operator's trusted set (the operator namespace plus the
// openshift-workload-availability prefix, and openshift-machine-api for MDR).
func createBoundaryNamespace(ctx context.Context) *corev1.Namespace {
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "namespace-boundary-",
		},
	}
	Expect(APIClient.Create(ctx, namespace)).To(Succeed(),
		"Failed to create the namespace-boundary test namespace")
	GinkgoWriter.Printf("Namespace boundary test namespace: %s\n", namespace.Name)

	return namespace
}

// deleteBoundaryNamespace deletes the generated namespace and waits until it
// is gone. A missing namespace is already clean.
func deleteBoundaryNamespace(ctx context.Context, namespace *corev1.Namespace) error {
	if namespace == nil || namespace.Name == "" {
		return nil
	}

	if err := APIClient.Delete(ctx, namespace); err != nil && !k8serrors.IsNotFound(err) {
		return err
	}

	Eventually(func() bool {
		current := &corev1.Namespace{}

		return k8serrors.IsNotFound(APIClient.Get(ctx, client.ObjectKey{Name: namespace.Name}, current))
	}, medik8sparams.DefaultTimeout, roleadmissionparams.DefaultPollInterval).Should(BeTrue(),
		"Namespace %q must be deleted during cleanup", namespace.Name)

	return nil
}

// buildBoundaryCR builds an unstructured remediation CR of the operator's
// kind, named after the target node, in the given namespace.
func buildBoundaryCR(operator boundaryOperator, nodeName, namespace string) *unstructured.Unstructured {
	resource := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": operator.group + "/" + roleadmissionparams.BoundaryCRDVersion,
			"kind":       operator.kind,
			"metadata": map[string]interface{}{
				"name":      nodeName,
				"namespace": namespace,
			},
		},
	}

	if operator.spec != nil {
		resource.Object["spec"] = operator.spec
	}

	return resource
}

// verifyForeignCRIsIgnored checks every externally observable invariant that
// distinguishes an ignored foreign-namespace CR from one that reaches the
// real reconciler: an honored CR gains a finalizer and status conditions
// (a NodeNotFound error, since the CR may target a node that does not
// exist), while an ignored one is never touched.
func verifyForeignCRIsIgnored(
	ctx context.Context, operator boundaryOperator, crName, namespace string,
) error {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(operator.gvk())
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		return fmt.Errorf("failed to get foreign %s %s/%s: %w",
			operator.kind, namespace, crName, err)
	}

	if finalizers := liveCR.GetFinalizers(); len(finalizers) > 0 {
		return fmt.Errorf("foreign %s %s/%s must not gain finalizers, got %v",
			operator.kind, namespace, crName, finalizers)
	}

	conditions, _, err := unstructured.NestedSlice(liveCR.Object, "status", "conditions")
	if err != nil {
		return fmt.Errorf("failed to read status conditions from %s %s/%s: %w",
			operator.kind, namespace, crName, err)
	}

	if len(conditions) > 0 {
		return fmt.Errorf("foreign %s %s/%s must not gain status conditions, got %d",
			operator.kind, namespace, crName, len(conditions))
	}

	return nil
}

// waitForBoundaryDenialLog scans every controller pod behind the operator's
// deployment for the trusted-namespace gate's denial line naming the foreign
// CR, and prints the line when found. The gate logs -- it emits no event --
// so that log line is the controller's positive acknowledgement that it
// ignores the CR. Only the leader replica reconciles, but leadership can move
// mid-spec, so every replica is scanned. This is the assertion's evidence:
// the printed denial is what the spec's Eventually waits for.
func waitForBoundaryDenialLog(
	ctx context.Context, operator boundaryOperator, createdTime *metav1.Time,
	crName, namespace string,
) error {
	podNames, err := listBoundaryOperatorPods(ctx, operator)
	if err != nil {
		return err
	}

	for _, podName := range podNames {
		logs, logErr := APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).GetLogs(
			podName, &corev1.PodLogOptions{
				SinceTime: createdTime,
				Container: boundaryLogContainer(ctx, podName),
			}).DoRaw(ctx)
		if logErr != nil {
			continue
		}

		for line := range strings.SplitSeq(string(logs), "\n") {
			if strings.Contains(line, operator.denialLogMarker) &&
				strings.Contains(line, crName) &&
				strings.Contains(line, namespace) {
				GinkgoWriter.Printf("%s controller denial: %s\n",
					operator.name, strings.TrimSpace(line))

				return nil
			}
		}
	}

	return fmt.Errorf("waiting for the %s controller to log %q naming %s/%s",
		operator.name, operator.denialLogMarker, namespace, crName)
}

// printBoundaryCRYaml dumps the live foreign-namespace CR as YAML through
// GinkgoWriter, so a failed run's output shows exactly what was created and
// what the controller did -- or did not do -- to it: a regressed build that
// processes the CR leaves a finalizer and status conditions visible right in
// the failure log. GinkgoWriter emits on failure (or with
// -ginkgo.always-emit-ginkgo-writer), so a passing run stays quiet.
func printBoundaryCRYaml(
	ctx context.Context, operator boundaryOperator, message, crName, namespace string,
) {
	liveCR := &unstructured.Unstructured{}
	liveCR.SetGroupVersionKind(operator.gvk())
	if err := APIClient.Get(ctx, client.ObjectKey{
		Name:      crName,
		Namespace: namespace,
	}, liveCR); err != nil {
		GinkgoWriter.Printf("%s: failed to get %s %s/%s: %v\n",
			message, operator.kind, namespace, crName, err)

		return
	}

	yamlBytes, err := yaml.Marshal(liveCR.Object)
	if err != nil {
		GinkgoWriter.Printf("%s: failed to marshal %s %s/%s: %v\n",
			message, operator.kind, namespace, crName, err)

		return
	}

	GinkgoWriter.Printf("%s:\n%s\n", message, string(yamlBytes))
}

// printBoundaryControllerLogs dumps the controller-manager pod-log lines that
// mention the foreign CR, fetched from every replica behind the operator's
// deployment and bounded to the moment just before the CR was created. Like
// the CR YAML dump this goes to GinkgoWriter: emitted on failure (or with
// -ginkgo.always-emit-ginkgo-writer), quiet on pass. It is reporting
// evidence only -- the spec's assertions use the denial line search and the
// CR invariants, never these dumps.
func printBoundaryControllerLogs(
	ctx context.Context, operator boundaryOperator, createdTime *metav1.Time, crName string,
) {
	podNames, err := listBoundaryOperatorPods(ctx, operator)
	if err != nil {
		GinkgoWriter.Printf("%s controller logs: %v\n", operator.name, err)

		return
	}

	for _, podName := range podNames {
		logs, logErr := APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).GetLogs(
			podName, &corev1.PodLogOptions{
				SinceTime: createdTime,
				Container: boundaryLogContainer(ctx, podName),
			}).DoRaw(ctx)
		if logErr != nil {
			GinkgoWriter.Printf("%s controller logs: failed to get logs from pod %s: %v\n",
				operator.name, podName, logErr)

			continue
		}

		matching := filterLinesMentioningCR(string(logs), crName)
		if matching == "" {
			GinkgoWriter.Printf(
				"%s controller logs: pod %s has no lines mentioning %q or untrusted-namespace handling\n",
				operator.name, podName, crName)

			continue
		}

		GinkgoWriter.Printf("%s controller-manager %s, lines mentioning %q:\n%s\n",
			operator.name, podName, crName, matching)
	}
}

// listBoundaryOperatorPods returns the names of the pods whose logs carry the
// operator's denial line: the pods selected by logSourcePodLabels when set,
// otherwise every pod behind the controller-manager Deployment. Only the
// leader replica reconciles in a multi-replica Deployment (but leadership can
// move mid-spec), and for SBR every agent pod watches the CR, so all pods are
// returned either way.
// boundaryLogContainer names the container whose logs carry the denial line.
// A pod with a single container needs no name, and passing one that does not
// exist is an error; older builds add a kube-rbac-proxy sidecar, and then the
// API rejects a log request that does not say which container it means.
func boundaryLogContainer(ctx context.Context, podName string) string {
	pod := &corev1.Pod{}
	if err := APIClient.Get(ctx, client.ObjectKey{
		Namespace: medik8sparams.OperatorNs,
		Name:      podName,
	}, pod); err != nil {
		return ""
	}

	if len(pod.Spec.Containers) < 2 {
		return ""
	}

	for containerIdx := range pod.Spec.Containers {
		if pod.Spec.Containers[containerIdx].Name == "manager" {
			return "manager"
		}
	}

	for containerIdx := range pod.Spec.Containers {
		if pod.Spec.Containers[containerIdx].Name != "kube-rbac-proxy" {
			return pod.Spec.Containers[containerIdx].Name
		}
	}

	return pod.Spec.Containers[0].Name
}

func listBoundaryOperatorPods(ctx context.Context, operator boundaryOperator) ([]string, error) {
	podList := &corev1.PodList{}

	if operator.logSourcePodLabels != nil {
		if err := APIClient.List(ctx, podList,
			client.InNamespace(medik8sparams.OperatorNs),
			client.MatchingLabels(operator.logSourcePodLabels),
		); err != nil {
			return nil, fmt.Errorf("failed to list %s pods by label %v: %w",
				operator.name, operator.logSourcePodLabels, err)
		}
	} else {
		operatorDeployment, err := deployment.Pull(
			APIClient, operator.deploymentName, medik8sparams.OperatorNs)
		if err != nil {
			return nil, fmt.Errorf("failed to pull the %s deployment: %w", operator.name, err)
		}

		if err := APIClient.List(ctx, podList,
			client.InNamespace(medik8sparams.OperatorNs),
			client.MatchingLabels(operatorDeployment.Definition.Spec.Selector.MatchLabels),
		); err != nil {
			return nil, fmt.Errorf("failed to list %s controller pods: %w", operator.name, err)
		}
	}

	names := make([]string, 0, len(podList.Items))
	for podIdx := range podList.Items {
		names = append(names, podList.Items[podIdx].Name)
	}

	return names, nil
}

// sbrcGVK is the GroupVersionKind for StorageBasedRemediationConfig CRs.
func sbrcGVK() schema.GroupVersionKind {
	return schema.GroupVersionKind{
		Group:   roleadmissionparams.SBRCRDGroup,
		Version: roleadmissionparams.BoundaryCRDVersion,
		Kind:    "StorageBasedRemediationConfig",
	}
}

// sbrcListGVK is the GroupVersionKind for StorageBasedRemediationConfig lists.
func sbrcListGVK() schema.GroupVersionKind {
	return schema.GroupVersionKind{
		Group:   roleadmissionparams.SBRCRDGroup,
		Version: roleadmissionparams.BoundaryCRDVersion,
		Kind:    "StorageBasedRemediationConfigList",
	}
}

// sbrAgentPodsRunning returns how many sbr-agent DaemonSet pods are Running
// with at least one Ready container.
func sbrAgentPodsRunning(ctx context.Context) int {
	podList := &corev1.PodList{}
	if err := APIClient.List(ctx, podList,
		client.InNamespace(medik8sparams.OperatorNs),
		client.MatchingLabels{
			roleadmissionparams.SBRAgentLabelKey: roleadmissionparams.SBRAgentLabelValue,
		},
	); err != nil {
		return 0
	}

	running := 0

	for podIdx := range podList.Items {
		pod := &podList.Items[podIdx]
		if pod.Status.Phase != corev1.PodRunning {
			continue
		}

		for csIdx := range pod.Status.ContainerStatuses {
			if pod.Status.ContainerStatuses[csIdx].Ready {
				running++

				break
			}
		}
	}

	return running
}

// errNoRWXCompatibleStorageClass is returned when StorageClasses list
// successfully but none have a provisioner in RWXCompatibleProvisioners.
// Callers may fall back to the manager-side SBR boundary for this error only;
// API list failures must fail the suite instead of selecting that fallback.
var errNoRWXCompatibleStorageClass = errors.New(
	"no RWX-compatible StorageClass found: SBR's fs mode requires shared storage, " +
		"and without spec.sharedStorageClass the config controller fails with " +
		"\"no shared storage configured\" before creating the sbr-agent DaemonSet")

// findRWXStorageClass returns the name of the first StorageClass whose
// provisioner is known to support ReadWriteMany. SBR's fs mode requires
// shared storage: without spec.sharedStorageClass the config controller
// fails with "no shared storage configured" before ever creating the
// sbr-agent DaemonSet. Provisioner membership is the only signal — a class
// name that merely contains "nfs" is not treated as RWX-capable.
func findRWXStorageClass(ctx context.Context) (string, error) {
	compatible := make(map[string]bool, len(roleadmissionparams.RWXCompatibleProvisioners))
	for _, provisioner := range roleadmissionparams.RWXCompatibleProvisioners {
		compatible[provisioner] = true
	}

	storageClasses := &storagev1.StorageClassList{}
	if err := APIClient.List(ctx, storageClasses); err != nil {
		return "", fmt.Errorf("failed to list StorageClasses: %w", err)
	}

	for scIdx := range storageClasses.Items {
		sc := &storageClasses.Items[scIdx]
		if compatible[sc.Provisioner] {
			GinkgoWriter.Printf("sbr-agent: using RWX-compatible StorageClass %s (provisioner %s)\n",
				sc.Name, sc.Provisioner)

			return sc.Name, nil
		}
	}

	return "", errNoRWXCompatibleStorageClass
}

// deferSBRCleanup registers the suite-level cleanup for the default
// StorageBasedRemediationConfig the specs created: delete it and wait until
// it is gone, which tears down the sbr-agent DaemonSet it rolled.
// DeferCleanup runs LIFO and this is registered in BeforeAll, before any
// spec's cleanups, so the config (and its DaemonSet) lives until both specs
// have finished.
func deferSBRCleanup(ctx context.Context) {
	DeferCleanup(func() {
		By("DeferCleanup: deleting the StorageBasedRemediationConfig created by the boundary specs")

		Eventually(func() error {
			current := &unstructured.Unstructured{}
			current.SetGroupVersionKind(sbrcGVK())
			current.SetName(roleadmissionparams.DefaultSBRCName)
			current.SetNamespace(medik8sparams.OperatorNs)
			err := APIClient.Delete(ctx, current)
			if err != nil && !k8serrors.IsNotFound(err) {
				return err
			}

			return nil
		}, roleadmissionparams.RemediationCRDeletionTimeout, roleadmissionparams.DefaultPollInterval).
			Should(Succeed(),
				"Failed to delete StorageBasedRemediationConfig %s/%s during cleanup",
				medik8sparams.OperatorNs, roleadmissionparams.DefaultSBRCName)

		Eventually(func() bool {
			live := &unstructured.Unstructured{}
			live.SetGroupVersionKind(sbrcGVK())

			return k8serrors.IsNotFound(APIClient.Get(ctx, client.ObjectKey{
				Name:      roleadmissionparams.DefaultSBRCName,
				Namespace: medik8sparams.OperatorNs,
			}, live))
		}, roleadmissionparams.RemediationCRDeletionTimeout, roleadmissionparams.DefaultPollInterval).
			Should(BeTrue(),
				"StorageBasedRemediationConfig %s/%s must be deleted during cleanup",
				medik8sparams.OperatorNs, roleadmissionparams.DefaultSBRCName)
	})
}

// repairLeftoverSBRC brings a config named DefaultSBRCName that cannot roll
// back to the specs' canonical spec. It only runs when no sbr-agent pod is
// Running, and only on the specs' own config name: a leftover from an
// earlier (aborted or older) run of these specs cannot start -- without the
// shared storage class the config controller fails with "no shared storage
// configured" before creating the DaemonSet, and without detect-only the
// agent crash-loops on the watchdog the SNR agent already holds. Configs
// under any other name are left untouched; they are mid-rollout or degraded,
// not the specs' own.
func repairLeftoverSBRC(ctx context.Context, sbrcList *unstructured.UnstructuredList) {
	for sbrcIdx := range sbrcList.Items {
		sbrc := sbrcList.Items[sbrcIdx].DeepCopy()
		if sbrc.GetName() != roleadmissionparams.DefaultSBRCName {
			continue
		}

		needsRepair := false
		shared, sharedFound, nestedErr := unstructured.NestedString(
			sbrc.Object, "spec", "sharedStorageClass")
		if nestedErr != nil || !sharedFound || shared == "" {
			needsRepair = true
		}

		mode, modeFound, modeErr := unstructured.NestedString(
			sbrc.Object, "spec", "detectOnlyMode")
		if modeErr != nil || !modeFound || mode == "" {
			needsRepair = true
		}

		if !needsRepair {
			continue
		}

		sharedStorageClass, scErr := findRWXStorageClass(ctx)
		Expect(scErr).ToNot(HaveOccurred(),
			"cannot repair StorageBasedRemediationConfig %s/%s on this cluster",
			sbrc.GetNamespace(), sbrc.GetName())

		By(fmt.Sprintf(
			"Repairing leftover StorageBasedRemediationConfig %s/%s: setting "+
				"sharedStorageClass to %s and detectOnlyMode to %s",
			sbrc.GetNamespace(), sbrc.GetName(),
			sharedStorageClass, roleadmissionparams.DefaultSBRCDetectOnlyMode))
		Expect(unstructured.SetNestedField(
			sbrc.Object, sharedStorageClass, "spec", "sharedStorageClass")).To(Succeed())
		Expect(unstructured.SetNestedField(
			sbrc.Object, roleadmissionparams.DefaultSBRCDetectOnlyMode,
			"spec", "detectOnlyMode")).To(Succeed())
		Expect(APIClient.Update(ctx, sbrc)).To(Succeed(),
			"Failed to repair StorageBasedRemediationConfig %s/%s",
			sbrc.GetNamespace(), sbrc.GetName())
		printUnstructuredYaml("Repaired StorageBasedRemediationConfig", sbrc)

		break
	}
}

// ensureSBRAgentRunning proves the SBR remediation controller is deployed
// before the specs rely on it, creating the default
// StorageBasedRemediationConfig when the cluster has none. The
// StorageBasedRemediation reconciler -- with its trusted-namespace gate --
// runs in the sbr-agent DaemonSet (cmd/sbr-agent), which the config
// controller creates only when an SBRC exists; without it no SBR component
// watches StorageBasedRemediation CRs at all and the SBR leg would wait
// forever for a denial that no controller can log. The config created here
// points spec.sharedStorageClass at an RWX-compatible StorageClass (fs mode
// requires it) and is deleted in cleanup. A pre-existing config is left
// untouched unless it cannot roll because it is missing the shared storage
// class -- exactly that one field is then repaired, since the controller
// rejects the config without it.
func ensureSBRAgentRunning(ctx context.Context) {
	if running := sbrAgentPodsRunning(ctx); running > 0 {
		sbrAgentAvailable = true
		GinkgoWriter.Printf("sbr-agent: %d pods already Running and Ready, no setup needed\n", running)

		return
	}

	sbrcList := &unstructured.UnstructuredList{}
	sbrcList.SetGroupVersionKind(sbrcListGVK())
	err := APIClient.List(ctx, sbrcList, client.InNamespace(medik8sparams.OperatorNs))
	Expect(err).ToNot(HaveOccurred(), "failed to list StorageBasedRemediationConfigs")

	if len(sbrcList.Items) == 0 {
		sharedStorageClass, scErr := findRWXStorageClass(ctx)
		if scErr != nil {
			// Only a successful list with no compatible class selects the
			// manager-side fallback. An API failure must not look like
			// "no RWX" — that would silently drop the agent-side SBR leg on
			// a cluster that does have shared storage.
			Expect(errors.Is(scErr, errNoRWXCompatibleStorageClass)).To(BeTrue(),
				"failed to discover an RWX-compatible StorageClass for the sbr-agent: %v", scErr)

			// No RWX-capable StorageClass and no running agent: the SBR
			// operator cannot deploy the sbr-agent on this cluster at all,
			// so the StorageBasedRemediation leg is vacuously enforced
			// (nothing watches those CRs). Do not fail the whole suite --
			// boundaryOperators() falls back to the manager-side
			// StorageBasedRemediationConfig gate, which runs everywhere.
			sbrAgentAvailable = false
			GinkgoWriter.Printf("sbr-agent: %v\nsbr-agent: falling back to the manager-side "+
				"StorageBasedRemediationConfig boundary for the SBR leg\n", scErr)

			return
		}

		By("Creating the default StorageBasedRemediationConfig so the sbr-agent DaemonSet rolls")

		sbrc := &unstructured.Unstructured{
			Object: map[string]interface{}{
				"apiVersion": roleadmissionparams.SBRCRDGroup + "/" +
					roleadmissionparams.BoundaryCRDVersion,
				"kind": "StorageBasedRemediationConfig",
				"metadata": map[string]interface{}{
					"name":      roleadmissionparams.DefaultSBRCName,
					"namespace": medik8sparams.OperatorNs,
				},
				// Only the shared storage class and detect-only mode are
				// set: the watchdog path is defaulted by the CRD and the
				// controller auto-detects the storage backend from the
				// class. Detect-only keeps the agent's
				// StorageBasedRemediation controller running (the component
				// under test) while disarming the watchdog pre-flight check,
				// which would otherwise fail with "device or resource busy"
				// on nodes where the SNR agent holds /dev/watchdog.
				"spec": map[string]interface{}{
					"sharedStorageClass": sharedStorageClass,
					"detectOnlyMode":     roleadmissionparams.DefaultSBRCDetectOnlyMode,
				},
			},
		}
		Expect(APIClient.Create(ctx, sbrc)).To(Succeed(),
			"Failed to create the default StorageBasedRemediationConfig %s/%s",
			medik8sparams.OperatorNs, roleadmissionparams.DefaultSBRCName)
		printUnstructuredYaml("Created StorageBasedRemediationConfig", sbrc)
		deferSBRCleanup(ctx)
	} else {
		repairLeftoverSBRC(ctx, sbrcList)

		By("Waiting for the existing StorageBasedRemediationConfig to roll the sbr-agent DaemonSet")
	}

	By("Waiting for the sbr-agent DaemonSet pods to be Running and Ready")

	Eventually(func() int {
		return sbrAgentPodsRunning(ctx)
	}, roleadmissionparams.SBRAgentRolloutTimeout, roleadmissionparams.DefaultPollInterval).
		Should(BeNumerically(">", 0),
			"no sbr-agent DaemonSet pod became Running and Ready within %s. The SBR "+
				"StorageBasedRemediation reconciler runs in the sbr-agent DaemonSet, which "+
				"the config controller rolls from a StorageBasedRemediationConfig. Inspect "+
				"the config's status conditions and the controller-manager logs in %s",
			roleadmissionparams.SBRAgentRolloutTimeout, medik8sparams.OperatorNs)

	sbrAgentAvailable = true
	GinkgoWriter.Printf("sbr-agent: %d pods Running and Ready\n", sbrAgentPodsRunning(ctx))
}

// printUnstructuredYaml dumps an unstructured object as YAML through
// GinkgoWriter, so a failed run's output shows exactly what the specs
// created. GinkgoWriter emits on failure (or with
// -ginkgo.always-emit-ginkgo-writer), so a passing run stays quiet.
func printUnstructuredYaml(message string, obj *unstructured.Unstructured) {
	yamlBytes, err := yaml.Marshal(obj.Object)
	if err != nil {
		GinkgoWriter.Printf("%s: failed to marshal: %v\n", message, err)

		return
	}

	GinkgoWriter.Printf("%s:\n%s\n", message, string(yamlBytes))
}

// deleteBoundaryCR deletes the named CR and waits until it is gone. It is
// safe to call when the CR was never created or is already gone -- used both
// for teardown of the foreign CRs and for pre-cleaning stale CRs in the
// operator namespace.
func deleteBoundaryCR(ctx context.Context, operator boundaryOperator, crName, namespace string) {
	Eventually(func() error {
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(operator.gvk())
		current.SetName(crName)
		current.SetNamespace(namespace)
		err := APIClient.Delete(ctx, current)
		if err != nil && !k8serrors.IsNotFound(err) {
			return err
		}

		return nil
	}, roleadmissionparams.RemediationCRDeletionTimeout, roleadmissionparams.DefaultPollInterval).
		Should(Succeed(),
			"Failed to delete %s %s/%s during cleanup", operator.kind, namespace, crName)

	Eventually(func() bool {
		liveCR := &unstructured.Unstructured{}
		liveCR.SetGroupVersionKind(operator.gvk())

		return k8serrors.IsNotFound(APIClient.Get(ctx, client.ObjectKey{
			Name:      crName,
			Namespace: namespace,
		}, liveCR))
	}, roleadmissionparams.RemediationCRDeletionTimeout, roleadmissionparams.DefaultPollInterval).Should(BeTrue(),
		"%s %s/%s must be deleted during cleanup", operator.kind, namespace, crName)
}

// printSNRWatchSnapshot runs tools/watch/snr-watch.sh once and pipes its
// cluster snapshot -- nodes, remediation CRs, the live
// minPeersForRemediation and the agent pods -- into GinkgoWriter, so a failed
// run's log carries the cluster view alongside the controller logs and the CR
// YAML. The foreign-namespace CRs are visible in the snapshot's remediation
// CRs block before cleanup deletes them. The script is read-only and this is
// reporting evidence only: the spec's assertions never read the snapshot.
func printSNRWatchSnapshot(ctx context.Context) {
	scriptPath := findSNRWatchScript()
	if scriptPath == "" {
		GinkgoWriter.Printf(
			"snr-watch: tools/watch/snr-watch.sh not found; skipping the cluster snapshot\n")

		return
	}

	watchCtx, cancel := context.WithTimeout(ctx, roleadmissionparams.WatchSnapshotTimeout)
	defer cancel()

	output, err := exec.CommandContext(watchCtx, scriptPath).CombinedOutput()
	if err != nil {
		GinkgoWriter.Printf("snr-watch: snapshot exited with %v; output follows:\n%s\n",
			err, string(output))

		return
	}

	GinkgoWriter.Printf("snr-watch.sh snapshot:\n%s\n", string(output))
}

// findSNRWatchScript locates tools/watch/snr-watch.sh relative to this source
// file's compile-time location, falling back to walking up from the working
// directory. Returns "" when the script is not present -- e.g. a compiled test
// binary run without the source tree -- which the caller reports and skips.
func findSNRWatchScript() string {
	_, filename, _, _ := runtime.Caller(0)
	sourceRelative := filepath.Join(
		filepath.Dir(filename), "..", "..", "..", "tools", "watch", "snr-watch.sh")
	if fileExists(sourceRelative) {
		return sourceRelative
	}

	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}

	for dir := cwd; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		candidate := filepath.Join(dir, "tools", "watch", "snr-watch.sh")
		if fileExists(candidate) {
			return candidate
		}
	}

	return ""
}

// fileExists reports whether the path names an existing file.
func fileExists(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}

// filterLinesMentioningCR keeps log lines that name the CR or reference
// untrusted-namespace handling, dropping the reconcile/operator noise around
// them. A regressed build logs NodeNotFound processing errors naming the CR;
// a fixed build's gate logs the ignore.
func filterLinesMentioningCR(logs, crName string) string {
	var matching []string

	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, crName) ||
			strings.Contains(strings.ToLower(line), "untrusted") {
			matching = append(matching, line)
		}
	}

	return strings.Join(matching, "\n")
}
