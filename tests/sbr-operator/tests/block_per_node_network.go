package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrutils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
)

const (
	bpnConfigUIDLabel    = "sbr.medik8s.io/configuration-uid"
	bpnWatcherGroupLabel = "sbr.medik8s.io/watcher-group"
)

func bpnQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }

func bpnResolveAPI(ctx context.Context, value string) ([]sbrutils.BlockEndpoint, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid API address %q", value)
	}

	port := 443
	if parsed.Port() != "" {
		port, err = strconv.Atoi(parsed.Port())
		if err != nil {
			return nil, err
		}
	}

	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, parsed.Hostname())
	if err != nil {
		return nil, err
	}

	var endpoints []sbrutils.BlockEndpoint
	for _, address := range addresses {
		endpoints = append(endpoints, sbrutils.BlockEndpoint{Address: address.IP.String(), Port: port})
	}

	return endpoints, nil
}

func bpnUniqueEndpoints(endpoints []sbrutils.BlockEndpoint) []sbrutils.BlockEndpoint {
	seen := map[sbrutils.BlockEndpoint]bool{}
	result := make([]sbrutils.BlockEndpoint, 0, len(endpoints))
	for _, endpoint := range endpoints {
		if !seen[endpoint] {
			seen[endpoint] = true
			result = append(result, endpoint)
		}
	}

	return result
}

// bpnResolveAPIOnHost resolves one API address through a prepared host connection.
// A literal IP address needs no host lookup. A name resolves with getent ahosts on the host.
func bpnResolveAPIOnHost(ctx context.Context, host sbrutils.BlockHost, value string) ([]sbrutils.BlockEndpoint, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid API address %q", value)
	}

	port := 443
	if parsed.Port() != "" {
		port, err = strconv.Atoi(parsed.Port())
		if err != nil {
			return nil, err
		}
	}

	hostname := parsed.Hostname()
	if address := net.ParseIP(hostname); address != nil {
		return []sbrutils.BlockEndpoint{{Address: address.String(), Port: port}}, nil
	}

	output, err := host.Run(ctx, sbrparams.BPNHostCall, "getent ahosts "+bpnQuote(hostname))
	if err != nil {
		return nil, fmt.Errorf("resolve the API name %s: %w", hostname, err)
	}

	var endpoints []sbrutils.BlockEndpoint
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 {
			if address := net.ParseIP(fields[0]); address != nil {
				endpoints = append(endpoints, sbrutils.BlockEndpoint{Address: address.String(), Port: port})
			}
		}
	}

	return endpoints, nil
}

// bpnNodeHost pairs a Node name with its prepared host connection.
type bpnNodeHost struct {
	name string
	host sbrutils.BlockHost
}

// bpnResolveAPIOnEveryNode resolves one API address on every Node and unions the results.
// One Node that resolves the address is sufficient, because the union enters every fault set.
func bpnResolveAPIOnEveryNode(
	ctx context.Context, hosts []bpnNodeHost, value string,
) ([]sbrutils.BlockEndpoint, error) {
	var endpoints []sbrutils.BlockEndpoint
	var failures []error
	for _, node := range hosts {
		resolved, err := bpnResolveAPIOnHost(ctx, node.host, value)
		if err == nil && len(resolved) == 0 {
			err = fmt.Errorf("resolved no address")
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("node %s: %w", node.name, err))

			continue
		}
		endpoints = append(endpoints, resolved...)
	}
	if len(endpoints) == 0 {
		return nil, fmt.Errorf("no Node resolved the API address %s: %w", value, errors.Join(failures...))
	}

	return bpnUniqueEndpoints(endpoints), nil
}

// resolveRunnerAPI resolves one API address from the runner process. The
// discovery tests can replace the resolver to exercise the Node fallback.
func (test *bpnFixture) resolveRunnerAPI(ctx context.Context, value string) ([]sbrutils.BlockEndpoint, error) {
	if test.runnerAPIResolver != nil {
		return test.runnerAPIResolver(ctx, value)
	}

	return bpnResolveAPI(ctx, value)
}

// resolveInternalAPIFromClusterNodes resolves the internal API address on the
// selected Nodes. The runner resolver can return no record for the internal API
// name of the test cluster.
func (test *bpnFixture) resolveInternalAPIFromClusterNodes(value string) ([]sbrutils.BlockEndpoint, error) {
	hosts := test.nodeAPIHosts
	if hosts == nil {
		hosts = make([]bpnNodeHost, 0, len(test.nodes))
		for _, node := range test.nodes {
			hosts = append(hosts, bpnNodeHost{name: node.initial.Name, host: node.host})
		}
	}

	return bpnResolveAPIOnEveryNode(test.ctx, hosts, value)
}

// bpnNodeFaultAPIEndpoints builds the API endpoint set of one Node's fault. The
// set carries every commonly discovered address and the Node's own kubeconfig
// addresses, without duplicates.
func bpnNodeFaultAPIEndpoints(common, hostAPI []sbrutils.BlockEndpoint) []sbrutils.BlockEndpoint {
	return bpnUniqueEndpoints(append(append([]sbrutils.BlockEndpoint{}, common...), hostAPI...))
}

func (test *bpnFixture) resolveNodeKubeconfigAPIEndpoints(node *bpnNode) ([]sbrutils.BlockEndpoint, error) {
	command := "sudo sh -c " + bpnQuote("set -eu\n"+
		"for file in /etc/kubernetes/kubeconfig /var/lib/kubelet/kubeconfig; do\n"+
		"if test -r \"$file\"; then awk '$1 == \"server:\" { print $2 }' \"$file\"; fi\ndone")
	output, err := node.host.Run(test.ctx, sbrparams.BPNHostCall, command)
	if err != nil {
		return nil, err
	}

	var result []sbrutils.BlockEndpoint
	for _, server := range strings.Fields(output) {
		resolved, resolveErr := bpnResolveAPIOnHost(test.ctx, node.host, server)
		if resolveErr != nil {
			return nil, resolveErr
		}
		result = append(result, resolved...)
	}

	if len(result) == 0 {
		return nil, fmt.Errorf("the host kubelet configuration must identify an API endpoint")
	}

	return bpnUniqueEndpoints(result), nil
}

func (test *bpnFixture) skipOrFailOnPrerequisiteError(err error, reason string) {
	GinkgoHelper()
	if err == nil {
		return
	}
	if !test.disrupted {
		Skip("BLOCKED: " + reason + ": " + err.Error())
	}
	Fail(bpnInconclusiveMessage(reason + ": " + err.Error()))
}

func bpnInconclusiveMessage(message string) string {
	return "INCONCLUSIVE: " + message
}

func (test *bpnFixture) execPod(ctx context.Context, pod *corev1.Pod,
	container string, command []string,
) ([]byte, error) {
	request := APIClient.CoreV1Interface.RESTClient().Post().Resource("pods").Namespace(pod.Namespace).
		Name(pod.Name).SubResource("exec").VersionedParams(&corev1.PodExecOptions{
		Container: container, Command: command, Stdout: true, Stderr: true,
	}, scheme.ParameterCodec)
	executor, err := remotecommand.NewSPDYExecutor(APIClient.Config, "POST", request.URL())
	if err != nil {
		return nil, err
	}
	var output, stderr bytes.Buffer
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: &output, Stderr: &stderr})
	if err != nil {
		return nil, fmt.Errorf("the Pod %s/%s: %w: %s", pod.Namespace, pod.Name, err, stderr.String())
	}

	return output.Bytes(), nil
}

func (test *bpnFixture) apiEndpoints(ctx context.Context) ([]sbrutils.BlockEndpoint, error) {
	var endpoints []sbrutils.BlockEndpoint
	resolved, err := test.resolveRunnerAPI(ctx, APIClient.Config.Host)
	if err != nil {
		return nil, err
	}
	endpoints = append(endpoints, resolved...)
	service, err := APIClient.CoreV1Interface.Services("default").Get(ctx, "kubernetes", metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	for _, address := range service.Spec.ClusterIPs {
		for _, servicePort := range service.Spec.Ports {
			endpoints = append(endpoints, sbrutils.BlockEndpoint{Address: address, Port: int(servicePort.Port)})
		}
	}
	backends, err := APIClient.CoreV1Interface.Endpoints("default").Get(ctx, "kubernetes", metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	for _, subset := range backends.Subsets {
		for _, address := range subset.Addresses {
			for _, backendPort := range subset.Ports {
				endpoints = append(endpoints, sbrutils.BlockEndpoint{Address: address.IP, Port: int(backendPort.Port)})
			}
		}
	}

	infrastructure := &unstructured.Unstructured{}
	infrastructure.SetAPIVersion("config.openshift.io/v1")
	infrastructure.SetKind("Infrastructure")
	if err := APIClient.Get(ctx, types.NamespacedName{Name: "cluster"}, infrastructure); err != nil {
		return nil, err
	}

	for _, field := range []string{"apiServerURL", "apiServerInternalURI"} {
		address, found, fieldErr := unstructured.NestedString(infrastructure.Object, "status", field)
		if fieldErr != nil || !found || address == "" {
			return nil, fmt.Errorf("the Infrastructure status.%s must expose its API address", field)
		}

		resolved, resolveErr := test.resolveRunnerAPI(ctx, address)
		if resolveErr != nil {
			if field != "apiServerInternalURI" {
				return nil, resolveErr
			}
			// The runner resolver can return no record for the internal API name of the
			// test cluster. The fault must still cover the internal API path on every
			// Node, so resolve the address on the cluster Nodes through the host calls.
			runnerErr := resolveErr
			resolved, resolveErr = test.resolveInternalAPIFromClusterNodes(address)
			if resolveErr != nil {
				return nil, fmt.Errorf(
					"the internal API address %s must resolve from the runner or the cluster Nodes: %w: %w",
					address, runnerErr, resolveErr)
			}
		}

		endpoints = append(endpoints, resolved...)
	}

	return endpoints, nil
}

func (test *bpnFixture) discoverAndCacheFaultEndpoints() {
	if len(test.networks) > 0 {
		return
	}
	var endpoints []sbrutils.BlockEndpoint
	Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
		var err error
		endpoints, err = test.apiEndpoints(ctx)

		return err
	})).To(Succeed(), "The runner must discover every configured API endpoint")
	storage, err := test.cephEndpoints()
	test.skipOrFailOnPrerequisiteError(err, "authoritative Ceph monitor and OSD endpoints are required")
	for _, node := range test.nodes {
		management, hostErr := node.host.Run(test.ctx, sbrparams.BPNHostCall, "printf '%s\\n' \"$SSH_CONNECTION\"")
		test.skipOrFailOnPrerequisiteError(hostErr, "the runner must retain its SSH management address")
		parts := strings.Fields(management)
		if len(parts) != 4 {
			test.skipOrFailOnPrerequisiteError(fmt.Errorf("SSH_CONNECTION is unavailable"), "management path")
		}
		hostAPI, hostAPIErr := test.resolveNodeKubeconfigAPIEndpoints(node)
		test.skipOrFailOnPrerequisiteError(hostAPIErr, "host kubeconfig API endpoints must be discoverable")
		network := sbrutils.BlockNetwork{
			API:     bpnNodeFaultAPIEndpoints(endpoints, hostAPI),
			Storage: storage, Management: []string{parts[0]},
		}
		for _, peer := range test.nodes {
			if peer == node {
				continue
			}
			for _, address := range peer.initial.Status.Addresses {
				if address.Type == corev1.NodeInternalIP {
					network.Peers = append(network.Peers, address.Address)
				}
			}

			network.Peers = append(network.Peers, peer.initial.Spec.PodCIDRs...)
		}
		test.networks = append(test.networks, network)
	}
	AddReportEntry("bpn-endpoints", test.networks)
}

func (test *bpnFixture) cephCSIConfig() (string, []string, error) {
	className, _, _ := unstructured.NestedString(test.config.Object, "spec", "sharedStorageClass")
	var storageNamespace string
	var monitors []string
	err := test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
		class, getErr := APIClient.StorageV1Interface.StorageClasses().Get(ctx, className, metav1.GetOptions{})
		if getErr != nil {
			return getErr
		}
		clusterID := class.Parameters["clusterID"]
		storageNamespace = class.Parameters["csi.storage.k8s.io/provisioner-secret-namespace"]
		if storageNamespace == "" {
			storageNamespace = clusterID
		}
		maps, getErr := APIClient.CoreV1Interface.ConfigMaps(storageNamespace).List(ctx, metav1.ListOptions{})
		if getErr != nil {
			return getErr
		}
		for _, config := range maps.Items {
			for _, value := range config.Data {
				var clusters []struct {
					ClusterID string   `json:"clusterID"`
					Monitors  []string `json:"monitors"`
				}
				if json.Unmarshal([]byte(value), &clusters) != nil {
					continue
				}
				for _, cluster := range clusters {
					if cluster.ClusterID == clusterID {
						monitors = cluster.Monitors
					}
				}
			}
		}
		if len(monitors) == 0 {
			return fmt.Errorf("CSI cluster %s has no authoritative monitor configuration", clusterID)
		}

		return nil
	})

	return storageNamespace, monitors, err
}

func (test *bpnFixture) cephEndpoints() ([]sbrutils.BlockEndpoint, error) {
	storageNamespace, monitors, err := test.cephCSIConfig()
	if err != nil {
		return nil, err
	}
	var pods *corev1.PodList
	err = test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
		var listErr error
		pods, listErr = APIClient.CoreV1Interface.Pods(storageNamespace).List(ctx, metav1.ListOptions{})

		return listErr
	})
	if err != nil {
		return nil, err
	}
	for _, pod := range pods.Items {
		if !bpnPodReady(&pod) {
			continue
		}
		for _, container := range pod.Spec.Containers {
			if !strings.Contains(container.Name, "rook-ceph-operator") && !strings.Contains(container.Name, "ceph-tools") {
				continue
			}
			endpoints, parseErr := test.cephMapsFromPod(&pod, container.Name, storageNamespace)
			if parseErr != nil {
				continue
			}
			if bpnCephMonitorsMatch(monitors, endpoints) {
				return endpoints, nil
			}
		}
	}

	return nil, fmt.Errorf("no existing Ceph command returned maps matching the selected CSI monitors")
}

func bpnCephMonitorsMatch(monitors []string, endpoints []sbrutils.BlockEndpoint) bool {
	for _, monitor := range monitors {
		address, portText, err := net.SplitHostPort(monitor)
		if err != nil {
			return false
		}
		port, err := strconv.Atoi(portText)
		if err != nil {
			return false
		}
		parsed := net.ParseIP(address)
		if parsed == nil {
			return false
		}
		found := false
		for _, endpoint := range endpoints {
			if endpoint.Address == parsed.String() && endpoint.Port == port {
				found = true
			}
		}
		if !found {
			return false
		}
	}

	return len(monitors) > 0
}

func (test *bpnFixture) cephMapsFromPod(pod *corev1.Pod, container, namespace string,
) ([]sbrutils.BlockEndpoint, error) {
	commands := []string{"ceph --conf " + bpnQuote("/var/lib/rook/"+namespace+"/"+namespace+".config"), "ceph"}
	for _, command := range commands {
		ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNAPICall)
		monDump, monErr := test.execPod(ctx, pod, container, []string{"sh", "-c", command + " mon dump --format json"})
		cancel()
		if monErr != nil {
			continue
		}
		ctx, cancel = context.WithTimeout(test.ctx, sbrparams.BPNAPICall)
		osdDump, osdErr := test.execPod(ctx, pod, container, []string{"sh", "-c", command + " osd dump --format json"})
		cancel()
		if osdErr != nil {
			continue
		}
		endpoints, parseErr := sbrutils.ParseCephEndpoints(monDump, osdDump)
		if parseErr == nil {
			return endpoints, nil
		}
	}

	return nil, fmt.Errorf("existing Pod %s/%s did not return valid Ceph maps", pod.Namespace, pod.Name)
}

func (test *bpnFixture) requireHostAndSBRNetNSPIDs(index int) []int {
	ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNFaultReady)
	defer cancel()
	pids, err := test.currentNamespacePIDs(ctx, index, true)
	test.skipOrFailOnPrerequisiteError(err, "native CRI access must identify every SBR network namespace")

	return pids
}

type bpnCRISandbox struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Metadata struct {
		UID string `json:"uid"`
	} `json:"metadata"`
	Annotations map[string]string `json:"annotations"`
}

// bpnCNIResultAnnotation is the annotation that CRI-O uses to publish the CNI
// result of a sandbox. Its interfaces name the sandbox network namespace path.
const bpnCNIResultAnnotation = "io.kubernetes.cri-o.CNIResult"

func bpnReadySandboxID(sandboxes []bpnCRISandbox, podUID types.UID) (string, error) {
	sandboxID := ""
	for _, sandbox := range sandboxes {
		if sandbox.Metadata.UID != string(podUID) || sandbox.State != "SANDBOX_READY" {
			continue
		}
		if sandboxID != "" {
			return "", fmt.Errorf("the Pod %s has multiple Ready CRI sandboxes", podUID)
		}
		sandboxID = sandbox.ID
	}

	return sandboxID, nil
}

// bpnSandboxInspection is the part of the crictl inspectp output that identifies
// the sandbox network namespace. Older CRI-O versions expose the sandbox PID in
// info.pid. Newer versions omit it and name the network namespace path in the
// sandbox runtime spec instead.
type bpnSandboxInspection struct {
	Info struct {
		PID         int `json:"pid"`
		RuntimeSpec struct {
			Linux struct {
				Namespaces []struct {
					Type string `json:"type"`
					Path string `json:"path"`
				} `json:"namespaces"`
			} `json:"linux"`
		} `json:"runtimeSpec"`
	} `json:"info"`
}

// bpnInspectIdentity reads the identity candidates from one crictl inspectp
// output. It returns the sandbox PID when the output carries it, the network
// namespace path of the sandbox runtime spec otherwise, and a problem line for
// the final gate error when a source is unusable.
func bpnInspectIdentity(inspection string) (int, string, string) {
	var parsed bpnSandboxInspection
	if err := json.Unmarshal([]byte(inspection), &parsed); err != nil {
		return 0, "", "the inspectp output: " + err.Error()
	}
	if parsed.Info.PID > 1 {
		return parsed.Info.PID, "", ""
	}
	pidProblem := "the inspectp info.pid field: missing"
	for _, namespace := range parsed.Info.RuntimeSpec.Linux.Namespaces {
		if namespace.Type == "network" && namespace.Path != "" {
			return 0, namespace.Path, pidProblem
		}
	}

	return 0, "", pidProblem
}

// bpnCNINetnsPath returns the network namespace path that the CNI result
// annotation of one sandbox names. The annotation lists the CNI interfaces and
// their sandbox namespace paths.
func bpnCNINetnsPath(sandboxes []bpnCRISandbox, sandboxID string) string {
	for _, sandbox := range sandboxes {
		if sandbox.ID != sandboxID {
			continue
		}
		result, found := sandbox.Annotations[bpnCNIResultAnnotation]
		if !found {
			return ""
		}
		var cni struct {
			Result struct {
				Interfaces []struct {
					Sandbox string `json:"sandbox"`
				} `json:"interfaces"`
			} `json:"result"`
			Interfaces []struct {
				Sandbox string `json:"sandbox"`
			} `json:"interfaces"`
		}
		if json.Unmarshal([]byte(result), &cni) != nil {
			return ""
		}
		for _, entry := range cni.Interfaces {
			if entry.Sandbox != "" {
				return entry.Sandbox
			}
		}
		for _, entry := range cni.Result.Interfaces {
			if entry.Sandbox != "" {
				return entry.Sandbox
			}
		}

		return ""
	}

	return ""
}

// bpnNetnsPID returns one live process PID inside the network namespace that the
// path names. The namespace inode of the path matches the net namespace link of
// every process in it.
func bpnNetnsPID(ctx context.Context, host sbrutils.BlockHost, netnsPath string) (int, error) {
	script := "t=$(stat -Lc %i \"$1\" 2>/dev/null)\n" +
		"[ -n \"$t\" ] || exit 1\n" +
		"for p in /proc/[0-9]*; do\n" +
		"l=$(readlink \"$p/ns/net\" 2>/dev/null)\n" +
		"[ \"$l\" = \"net:[$t]\" ] && echo \"${p#/proc/}\"\n" +
		"done | sort -n | head -n 1\n"
	output, err := host.Run(ctx, sbrparams.BPNHostCall,
		"sudo sh -c "+bpnQuote(script)+" sh "+bpnQuote(netnsPath))
	if err != nil {
		return 0, fmt.Errorf("resolve the sandbox network namespace %s: %w", netnsPath, err)
	}
	pid, convErr := strconv.Atoi(strings.TrimSpace(output))
	if convErr != nil || pid <= 1 {
		return 0, fmt.Errorf("the sandbox network namespace %s holds no live process", netnsPath)
	}

	return pid, nil
}

// bpnPodNetnsPID reads the sandbox network namespace identity of one pod and
// returns a live process PID inside that namespace. The inspectp PID comes
// first, then the network namespace path of the inspectp runtime spec, then the
// path of the CNI result annotation of the sandbox. Every failed source falls
// through to the next one. The gate blocks only when every source failed, and
// the final error names each attempted source with its problem.
func bpnPodNetnsPID(
	ctx context.Context, host sbrutils.BlockHost, sandboxes []bpnCRISandbox, sandboxID string,
	pod *corev1.Pod,
) (int, error) {
	var problems []string
	pid, netnsPath := 0, ""
	output, inspectErr := host.Run(ctx, sbrparams.BPNHostCall, "sudo crictl inspectp "+bpnQuote(sandboxID))
	if inspectErr != nil {
		problems = append(problems, "the inspectp command: "+inspectErr.Error())
	} else {
		var inspectProblem string
		pid, netnsPath, inspectProblem = bpnInspectIdentity(output)
		if inspectProblem != "" {
			problems = append(problems, inspectProblem)
		}
	}
	if pid > 1 {
		return pid, nil
	}
	if netnsPath != "" {
		pathPID, pathErr := bpnNetnsPID(ctx, host, netnsPath)
		if pathErr == nil {
			return pathPID, nil
		}
		problems = append(problems, "the runtime spec network namespace: "+pathErr.Error())
	} else {
		problems = append(problems, "the runtime spec network namespace: missing")
	}
	cniPath := bpnCNINetnsPath(sandboxes, sandboxID)
	if cniPath != "" {
		cniPID, cniErr := bpnNetnsPID(ctx, host, cniPath)
		if cniErr == nil {
			return cniPID, nil
		}
		problems = append(problems, "the CNI result annotation: "+cniErr.Error())
	} else {
		problems = append(problems, "the CNI result annotation: missing")
	}

	return 0, fmt.Errorf("the Pod %s sandbox PID unavailable: %s", pod.UID, strings.Join(problems, " | "))
}

func (test *bpnFixture) currentNamespacePIDs(ctx context.Context, index int, required bool) ([]int, error) {
	apiCtx, cancel := context.WithTimeout(ctx, sbrparams.BPNAPICall)
	pods, err := APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).List(apiCtx,
		metav1.ListOptions{
			FieldSelector: "spec.nodeName=" + test.nodes[index].initial.Name,
		})
	cancel()
	if err != nil {
		return nil, err
	}

	result := []int{1}
	var sandboxes struct {
		Items []bpnCRISandbox `json:"items"`
	}
	loaded := false
	for _, pod := range pods.Items {
		_, hasGroup := pod.Labels[bpnWatcherGroupLabel]
		watcher := hasGroup && test.config != nil && test.config.GetUID() != "" &&
			pod.Labels[bpnConfigUIDLabel] == string(test.config.GetUID())
		if pod.Labels["sbrconfig"] != test.name && !watcher {
			continue
		}
		if pod.Spec.HostNetwork || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
			continue
		}

		if !loaded {
			output, listErr := test.nodes[index].host.Run(ctx, sbrparams.BPNHostCall, "sudo crictl pods --output json")
			if listErr != nil {
				return nil, listErr
			}
			if decodeErr := json.Unmarshal([]byte(output), &sandboxes); decodeErr != nil {
				return nil, decodeErr
			}
			loaded = true
		}

		sandboxID, sandboxErr := bpnReadySandboxID(sandboxes.Items, pod.UID)
		if sandboxErr != nil {
			return nil, sandboxErr
		}
		if sandboxID == "" {
			if required {
				return nil, fmt.Errorf("the Pod %s has no Ready CRI sandbox", pod.UID)
			}

			continue
		}

		pid, pidErr := bpnPodNetnsPID(ctx, test.nodes[index].host, sandboxes.Items, sandboxID, &pod)
		if pidErr != nil {
			return nil, pidErr
		}
		result = append(result, pid)
	}

	return result, nil
}

func (test *bpnFixture) prepareAndTrackNetworkFault(
	index int, kind sbrutils.BlockFaultKind, persistent bool,
) *sbrutils.BlockNetworkFault {
	GinkgoHelper()
	test.discoverAndCacheFaultEndpoints()
	network := test.networks[index]
	if kind == sbrutils.BlockSingletonIsolation {
		var clusterNodes *corev1.NodeList
		Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
			var err error
			clusterNodes, err = APIClient.CoreV1Interface.Nodes().List(ctx, metav1.ListOptions{})

			return err
		})).To(Succeed(), "Singleton isolation must cover all cluster Nodes")
		network.Peers = nil
		for _, clusterNode := range clusterNodes.Items {
			if clusterNode.UID != test.nodes[index].initial.UID {
				for _, address := range clusterNode.Status.Addresses {
					if address.Type == corev1.NodeInternalIP {
						network.Peers = append(network.Peers, address.Address)
					}
				}
			}

			network.Peers = append(network.Peers, clusterNode.Spec.PodCIDRs...)
		}
	}

	network.NamespacePIDs = test.requireHostAndSBRNetNSPIDs(index)
	fault, err := sbrutils.NewBlockNetworkFault(test.nodes[index].host, network, kind,
		fmt.Sprintf("%s-%d-%d", test.name, index, len(test.faults)), persistent)
	test.skipOrFailOnPrerequisiteError(err, "native fault preparation")
	if persistent && test.bootUnit != "" {
		Expect(fault.SetBootUnitOrdering(test.bootUnit)).To(Succeed(), "The fault must start before the boot service")
	}
	test.faults = append(test.faults, fault)
	if test.faultNodes == nil {
		test.faultNodes = map[*sbrutils.BlockNetworkFault]int{}
	}
	test.faultNodes[fault] = index
	ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNFaultReady)
	defer cancel()
	err = fault.Prepare(ctx)
	var prerequisite *sbrutils.BlockPrerequisiteError
	if errors.As(err, &prerequisite) {
		test.skipOrFailOnPrerequisiteError(err, "native fault preparation")
	}
	Expect(err).NotTo(HaveOccurred(), "Native fault preparation must finish")

	return fault
}

func (test *bpnFixture) applyAndConfirmNetworkFault(fault *sbrutils.BlockNetworkFault) {
	test.applyAndConfirmNetworkFaultWithFailurePrefix(fault, "INCONCLUSIVE: ")
}

func (test *bpnFixture) applyAndConfirmNetworkFaultWithFailurePrefix(
	fault *sbrutils.BlockNetworkFault, failurePrefix string,
) {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNFaultReady)
	defer cancel()
	test.applyAndRecordNetworkFault(ctx, fault, failurePrefix)
	if fault.Kind() == sbrutils.BlockStorageLoss || fault.Kind() == sbrutils.BlockStorageTimeout {
		Expect(test.probeAPIFromNodeNamespaces(ctx, test.faultNodes[fault])).To(Succeed(),
			"Storage faults must preserve API transport")
	}
}

func (test *bpnFixture) applyAndConfirmStorageLossDuringAPILoss(storage, api *sbrutils.BlockNetworkFault) {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNFaultReady)
	defer cancel()
	test.applyAndRecordNetworkFault(ctx, storage, "INCONCLUSIVE: ")
	Expect(api.Confirm(ctx)).To(Succeed(), "Target API transport must remain blocked after storage loss")
}

func (test *bpnFixture) applyAndRecordNetworkFault(
	ctx context.Context, fault *sbrutils.BlockNetworkFault, failurePrefix string,
) {
	GinkgoHelper()
	test.disrupted = true
	Expect(fault.Activate(ctx)).To(Succeed(), failurePrefix+"the owned fault must be installed")
	Eventually(func() error { return fault.Confirm(ctx) }, sbrparams.BPNFaultReady, sbrparams.BPNPoll).
		Should(Succeed(), failurePrefix+"the intended fault must be confirmed")
	if fault.Kind() == sbrutils.BlockStorageLoss || fault.Kind() == sbrutils.BlockStorageTimeout ||
		fault.Kind() == sbrutils.BlockStorageLatency {
		if test.healthFaults == nil {
			test.healthFaults = map[int]sbrutils.BlockFaultEvidence{}
		}
		test.healthFaults[test.faultNodes[fault]] = fault.Evidence()
	}
	AddReportEntry("bpn-fault-active", fault.Evidence())
}

func (test *bpnFixture) removeNetworkFault(fault *sbrutils.BlockNetworkFault) {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNFaultReady)
	defer cancel()
	index := test.faultNodes[fault]
	pids, err := test.currentNamespacePIDs(ctx, index, false)
	Expect(err).NotTo(HaveOccurred(), "Fault restoration must use the current SBR network namespaces")
	fault.SetNamespacePIDs(pids)
	Expect(fault.Restore(ctx)).To(Succeed(), "Owned fault removal must restore access")
	AddReportEntry("bpn-fault-restored", fault.Evidence())
}

func (test *bpnFixture) removeTrackedNetworkFaults() {
	for _, fault := range test.faults {
		test.removeNetworkFault(fault)
	}
}

func (test *bpnFixture) applyStorageLossThenAPILoss() (
	*sbrutils.BlockNetworkFault, *sbrutils.BlockNetworkFault, time.Time,
) {
	storage := test.prepareAndTrackNetworkFault(0, sbrutils.BlockStorageLoss, true)
	api := test.prepareAndTrackNetworkFault(0, sbrutils.BlockAPILoss, true)
	test.applyAndConfirmNetworkFault(storage)
	test.waitForStorageUnhealthy(0)
	test.assertCurrentHostBootIDsMatch(0)
	test.applyAndConfirmNetworkFault(api)

	return storage, api, time.Now()
}

func (test *bpnFixture) assertNetworkFaultsPersistAfterReboot(faults ...*sbrutils.BlockNetworkFault) {
	for _, fault := range faults {
		index := test.faultNodes[fault]
		ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNFaultReady)
		pids, err := test.currentNamespacePIDs(ctx, index, false)
		Expect(err).NotTo(HaveOccurred(),
			bpnInconclusiveMessage("live SBR network namespaces must be identifiable after reboot"))
		fault.SetNamespacePIDs(pids)
		Expect(fault.Confirm(ctx)).To(Succeed(),
			bpnInconclusiveMessage("persistent rules must remain effective after reboot"))
		cancel()
	}
}

func (test *bpnFixture) probeAPIFromNodeNamespaces(ctx context.Context, index int) error {
	pids, err := test.currentNamespacePIDs(ctx, index, false)
	if err != nil {
		return err
	}

	network := test.networks[index]
	network.NamespacePIDs = pids
	probe, err := sbrutils.NewBlockNetworkFault(test.nodes[index].host, network,
		sbrutils.BlockAPILoss, test.name+"-probe", false)
	if err != nil {
		return err
	}

	return probe.ProbeAPI(ctx)
}

func bpnJournalMountMatches(mount corev1.VolumeMount, volumes []corev1.Volume) bool {
	const journalDirectory = "/var/lib/medik8s/state"
	if mount.ReadOnly || mount.SubPathExpr != "" {
		return false
	}
	mountDirectory := path.Clean(mount.MountPath)
	if journalDirectory != mountDirectory && !strings.HasPrefix(journalDirectory, mountDirectory+"/") {
		return false
	}
	relative := strings.TrimPrefix(strings.TrimPrefix(journalDirectory, mountDirectory), "/")
	for _, volume := range volumes {
		if volume.Name == mount.Name && volume.HostPath != nil {
			return path.Join(volume.HostPath.Path, mount.SubPath, relative) == journalDirectory
		}
	}

	return false
}

func (test *bpnFixture) assertAgentSharesHostJournalDirectory(index int, agent *corev1.Pod) {
	GinkgoHelper()
	_, commandErr := test.nodes[index].host.Run(test.ctx, sbrparams.BPNHostCall, "command -v stat >/dev/null")
	test.skipOrFailOnPrerequisiteError(commandErr, "native stat must check the mounted journal directory")
	containerID := ""
	for _, status := range agent.Status.ContainerStatuses {
		if status.Name == sbrparams.AgentContainerName {
			_, containerID, _ = strings.Cut(status.ContainerID, "://")
		}
	}
	Expect(containerID).NotTo(BeEmpty(), "The Ready agent must expose its actual container identity")
	output, err := test.nodes[index].host.Run(test.ctx, sbrparams.BPNHostCall,
		"sudo crictl inspect "+bpnQuote(containerID))
	test.skipOrFailOnPrerequisiteError(err, "native CRI inspection must identify the agent mount namespace")
	var inspection struct {
		Info struct {
			PID int `json:"pid"`
		} `json:"info"`
	}
	Expect(json.Unmarshal([]byte(output), &inspection)).To(Succeed())
	Expect(inspection.Info.PID).To(BeNumerically(">", 1), "The agent container must have a live host PID")
	command := "sudo stat -Lc '%d:%i' /var/lib/medik8s/state /proc/" +
		strconv.Itoa(inspection.Info.PID) + "/root/var/lib/medik8s/state"
	output, err = test.nodes[index].host.Run(test.ctx, sbrparams.BPNHostCall, command)
	Expect(err).NotTo(HaveOccurred(), "The host and agent must expose their state directories")
	identities := strings.Fields(output)
	Expect(identities).To(HaveLen(2))
	Expect(identities[0]).To(Equal(identities[1]), "The agent and host must use the same state directory")
}

func (test *bpnFixture) blockJournalWrites(index int) *bpnOwnedJournalFault {
	GinkgoHelper()
	var pods *corev1.PodList
	Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
		var err error
		pods, err = APIClient.CoreV1Interface.Pods(medik8sparams.OperatorNs).List(ctx,
			metav1.ListOptions{
				LabelSelector: "sbrconfig=" + test.name,
				FieldSelector: "spec.nodeName=" + test.nodes[index].initial.Name,
			})

		return err
	})).To(Succeed())
	var agent *corev1.Pod
	for podIndex := range pods.Items {
		pod := &pods.Items[podIndex]
		if pod.DeletionTimestamp != nil || !bpnPodReady(pod) {
			continue
		}
		for _, container := range pod.Spec.Containers {
			if container.Name != sbrparams.AgentContainerName {
				continue
			}
			for _, mount := range container.VolumeMounts {
				if bpnJournalMountMatches(mount, pod.Spec.Volumes) {
					agent = pod
				}
			}
		}
	}
	Expect(agent).NotTo(BeNil(), "A Ready agent must mount the host state directory as its journal backing directory")
	test.assertAgentSharesHostJournalDirectory(index, agent)
	fault, err := sbrutils.NewBlockJournalFault(test.nodes[index].host, test.name+"-"+strconv.Itoa(index))
	test.skipOrFailOnPrerequisiteError(err, "journal access fault")
	owned := &bpnOwnedJournalFault{BlockJournalFault: fault}
	test.journalFaults = append(test.journalFaults, owned)
	ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNFaultReady)
	defer cancel()
	test.skipOrFailOnPrerequisiteError(fault.Prepare(ctx), "native immutable-directory support")
	// The helper tests a disposable file before any remediation trigger.
	test.skipOrFailOnPrerequisiteError(fault.Activate(ctx), "effective immutable-directory fault")
	test.disrupted = true

	return owned
}

func (test *bpnFixture) restoreJournalDirectoryFlags(fault *bpnOwnedJournalFault) {
	ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNFaultReady)
	defer cancel()
	Expect(fault.Restore(ctx)).To(Succeed(), "The test must restore the original state-directory flags")
}

func (test *bpnFixture) waitUntil(deadline time.Time) {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-test.ctx.Done():
		Fail("The case context expired")
	}
}
