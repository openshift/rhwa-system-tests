package tests

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	// operator namespace, used to find the pods whose logs carry the denial.
	deploymentName string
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

// boundaryOperators returns the four remediation operators the boundary specs
// cycle through, one at a time. The operator facts come from
// roleadmissionparams, which duplicates the operator params packages
// (farparams, snrparams, sbrparams, mdrparams) because Go's
// internal-package rule blocks importing them from another suite -- keep them
// in sync.
func boundaryOperators() []boundaryOperator {
	return []boundaryOperator{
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
		{
			name:            "SBR",
			kind:            "StorageBasedRemediation",
			group:           roleadmissionparams.SBRCRDGroup,
			deploymentName:  roleadmissionparams.SBROperatorDeploymentName,
			spec:            nil,
			denialLogMarker: "Ignoring StorageBasedRemediation in untrusted namespace",
			// SBR fences through storage; it does not taint the node.
			remediationTaintKeys: nil,
		},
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
			podName, &corev1.PodLogOptions{SinceTime: createdTime}).DoRaw(ctx)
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
			podName, &corev1.PodLogOptions{SinceTime: createdTime}).DoRaw(ctx)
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

// listBoundaryOperatorPods returns the names of the pods behind one
// operator's controller-manager deployment.
func listBoundaryOperatorPods(ctx context.Context, operator boundaryOperator) ([]string, error) {
	operatorDeployment, err := deployment.Pull(
		APIClient, operator.deploymentName, medik8sparams.OperatorNs)
	if err != nil {
		return nil, fmt.Errorf("failed to pull the %s deployment: %w", operator.name, err)
	}

	podList := &corev1.PodList{}
	if err := APIClient.List(ctx, podList,
		client.InNamespace(medik8sparams.OperatorNs),
		client.MatchingLabels(operatorDeployment.Definition.Spec.Selector.MatchLabels),
	); err != nil {
		return nil, fmt.Errorf("failed to list %s controller pods: %w", operator.name, err)
	}

	names := make([]string, 0, len(podList.Items))
	for podIdx := range podList.Items {
		names = append(names, podList.Items[podIdx].Name)
	}

	return names, nil
}

// deleteBoundaryCR deletes the named CR and waits until it is gone. It is
// safe to call when the CR was never created or is already gone -- used both
// for teardown of the foreign CRs and for pre-cleaning stale CRs in the
// operator namespace.
func deleteBoundaryCR(ctx context.Context, operator boundaryOperator, crName, namespace string) {
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(operator.gvk())
	current.SetName(crName)
	current.SetNamespace(namespace)

	if err := APIClient.Delete(ctx, current); err != nil && !k8serrors.IsNotFound(err) {
		GinkgoWriter.Printf("WARNING: failed to delete %s %s/%s: %v\n",
			operator.kind, namespace, crName, err)

		return
	}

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
