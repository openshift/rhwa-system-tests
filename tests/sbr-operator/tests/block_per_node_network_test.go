package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrutils"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/clients"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clientgofake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type bpnGetentTestHost struct {
	commands []string
	output   string
	err      error
}

func (host *bpnGetentTestHost) Run(_ context.Context, _ time.Duration, command string) (string, error) {
	host.commands = append(host.commands, command)
	if host.err != nil {
		return "", host.err
	}

	return host.output, nil
}

func TestBPNResolveAPIOnHostParsesGetentRows(t *testing.T) {
	host := &bpnGetentTestHost{output: "10.0.14.10 STREAM api-int.cluster.example\n" +
		"10.0.14.10 DGRAM api-int.cluster.example\n" +
		"fd01::10 STREAM api-int.cluster.example\n" +
		"not-an-address STREAM api-int.cluster.example\n"}
	endpoints, err := bpnResolveAPIOnHost(t.Context(), host, "https://api-int.cluster.example:6443")
	if err != nil {
		t.Fatal(err)
	}
	if len(host.commands) != 1 || !strings.Contains(host.commands[0], "getent ahosts ") {
		t.Fatalf("resolution must run getent ahosts on the host, ran %v", host.commands)
	}
	want := []sbrutils.BlockEndpoint{
		{Address: "10.0.14.10", Port: 6443},
		{Address: "10.0.14.10", Port: 6443},
		{Address: "fd01::10", Port: 6443},
	}
	if len(endpoints) != len(want) {
		t.Fatalf("parsed endpoints = %v, want %v", endpoints, want)
	}
	for index, endpoint := range endpoints {
		if endpoint != want[index] {
			t.Fatalf("parsed endpoints = %v, want %v", endpoints, want)
		}
	}
}

func TestBPNResolveAPIOnHostUsesLiteralAddressWithoutLookup(t *testing.T) {
	host := &bpnGetentTestHost{err: fmt.Errorf("the host must not be called for a literal address")}
	endpoints, err := bpnResolveAPIOnHost(t.Context(), host, "https://10.0.14.151:6443")
	if err != nil {
		t.Fatal(err)
	}
	if len(endpoints) != 1 || endpoints[0] != (sbrutils.BlockEndpoint{Address: "10.0.14.151", Port: 6443}) {
		t.Fatalf("literal address resolution = %v", endpoints)
	}
	endpoints, err = bpnResolveAPIOnHost(t.Context(), host, "https://10.0.14.151")
	if err != nil {
		t.Fatal(err)
	}
	if len(endpoints) != 1 || endpoints[0] != (sbrutils.BlockEndpoint{Address: "10.0.14.151", Port: 443}) {
		t.Fatalf("default port resolution = %v", endpoints)
	}
}

func TestBPNResolveAPIOnHostRejectsInvalidAddresses(t *testing.T) {
	host := &bpnGetentTestHost{}
	for _, value := range []string{"", "not a URL", "https://api.cluster.example:abc"} {
		if endpoints, err := bpnResolveAPIOnHost(t.Context(), host, value); err == nil {
			t.Fatalf("invalid address %q resolved to %v", value, endpoints)
		}
	}
}

func TestBPNResolveAPIOnEveryNodeAcceptsOneSuccess(t *testing.T) {
	hosts := []bpnNodeHost{
		{name: "worker-a", host: &bpnGetentTestHost{err: fmt.Errorf("SSH failed")}},
		{name: "worker-b", host: &bpnGetentTestHost{output: "10.0.14.10 STREAM api-int.cluster.example\n"}},
	}
	endpoints, err := bpnResolveAPIOnEveryNode(t.Context(), hosts, "https://api-int.cluster.example:6443")
	if err != nil {
		t.Fatal(err)
	}
	want := []sbrutils.BlockEndpoint{{Address: "10.0.14.10", Port: 6443}}
	if len(endpoints) != 1 || endpoints[0] != want[0] {
		t.Fatalf("union endpoints = %v, want %v", endpoints, want)
	}
}

func TestBPNResolveAPIOnEveryNodeFailsWhenEveryNodeFails(t *testing.T) {
	hosts := []bpnNodeHost{
		{name: "worker-a", host: &bpnGetentTestHost{err: fmt.Errorf("SSH failed")}},
		{name: "worker-b", host: &bpnGetentTestHost{output: "\n"}},
	}
	_, err := bpnResolveAPIOnEveryNode(t.Context(), hosts, "https://api-int.cluster.example:6443")
	if err == nil {
		t.Fatal("a resolution without any Node address must fail")
	}
	for _, wanted := range []string{"worker-a", "worker-b", "api-int.cluster.example"} {
		if !strings.Contains(err.Error(), wanted) {
			t.Fatalf("the failure must name %s: %v", wanted, err)
		}
	}
}

func bpnDiscoveryObjectMeta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: "default"}
}

// bpnUseDiscoveryAPI builds the fakes that drive apiEndpoints without a cluster.
// The runner resolver returns no record for the internal API name, the same way
// the build-cluster resolver does. The Node hosts answer the getent lookups.
// The remaining addresses are literal, so the resolver needs no DNS.
func bpnUseDiscoveryAPI(t *testing.T) *bpnFixture {
	t.Helper()
	service := &corev1.Service{
		ObjectMeta: bpnDiscoveryObjectMeta("kubernetes"),
		Spec: corev1.ServiceSpec{
			ClusterIPs: []string{"10.96.0.1"}, Ports: []corev1.ServicePort{{Port: 443}, {Port: 6443}},
		},
	}
	backends := &corev1.Endpoints{ //nolint:staticcheck // apiEndpoints reads the kubernetes Endpoints object.
		ObjectMeta: bpnDiscoveryObjectMeta("kubernetes"),
		Subsets: []corev1.EndpointSubset{{ //nolint:staticcheck // The Endpoints object carries the backend subsets.
			Addresses: []corev1.EndpointAddress{{IP: "10.0.0.3"}},
			Ports:     []corev1.EndpointPort{{Port: 6443}},
		}},
	}
	infrastructure := &unstructured.Unstructured{}
	infrastructure.SetAPIVersion("config.openshift.io/v1")
	infrastructure.SetKind("Infrastructure")
	infrastructure.SetName("cluster")
	if err := unstructured.SetNestedField(infrastructure.Object,
		"https://10.0.0.2:6443", "status", "apiServerURL"); err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(infrastructure.Object,
		"https://api-int.cluster.example:6443", "status", "apiServerInternalURI"); err != nil {
		t.Fatal(err)
	}
	originalClient := APIClient
	APIClient = &clients.Settings{
		Config:          &rest.Config{Host: "https://10.0.0.1:6443"},
		Client:          clientfake.NewClientBuilder().WithObjects(infrastructure.DeepCopy()).Build(),
		CoreV1Interface: clientgofake.NewSimpleClientset(service, backends).CoreV1(),
	}
	t.Cleanup(func() { APIClient = originalClient })

	return &bpnFixture{
		ctx: t.Context(),
		runnerAPIResolver: func(ctx context.Context, value string) ([]sbrutils.BlockEndpoint, error) {
			if strings.Contains(value, "api-int") {
				return nil, &net.DNSError{
					Err: "no such host", Name: "api-int.cluster.example", IsNotFound: true,
				}
			}

			return bpnResolveAPI(ctx, value)
		},
		nodeAPIHosts: []bpnNodeHost{
			{
				name: "worker-a",
				host: &bpnGetentTestHost{
					output: "10.0.14.10 STREAM api-int.cluster.example\n10.0.14.10 DGRAM api-int.cluster.example\n",
				},
			},
			{
				name: "worker-b",
				host: &bpnGetentTestHost{
					output: "10.0.14.10 STREAM api-int.cluster.example\nfd01::10 STREAM api-int.cluster.example\n",
				},
			},
		},
	}
}

func TestBPNAPIEndpointsFallBackToTheNodes(t *testing.T) {
	fixture := bpnUseDiscoveryAPI(t)
	endpoints, err := fixture.apiEndpoints(t.Context())
	if err != nil {
		t.Fatalf("the discovery must complete when the runner reports no record for the internal name: %v", err)
	}
	want := []sbrutils.BlockEndpoint{
		{Address: "10.0.0.1", Port: 6443},
		{Address: "10.96.0.1", Port: 443},
		{Address: "10.96.0.1", Port: 6443},
		{Address: "10.0.0.3", Port: 6443},
		{Address: "10.0.0.2", Port: 6443},
		{Address: "10.0.14.10", Port: 6443},
		{Address: "fd01::10", Port: 6443},
	}
	if len(endpoints) != len(want) {
		t.Fatalf("discovered endpoints = %v, want %v", endpoints, want)
	}
	for index, endpoint := range endpoints {
		if endpoint != want[index] {
			t.Fatalf("discovered endpoints = %v, want %v", endpoints, want)
		}
	}
}

func TestBPNDiscoveredEndpointsEnterEveryNodeFaultSet(t *testing.T) {
	fixture := bpnUseDiscoveryAPI(t)
	common, err := fixture.apiEndpoints(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	perNode := [][]sbrutils.BlockEndpoint{
		{{Address: "10.0.14.10", Port: 6443}, {Address: "10.128.2.61", Port: 6443}},
		{{Address: "10.0.33.44", Port: 6443}},
	}
	for index, hostAPI := range perNode {
		endpoints := bpnNodeFaultAPIEndpoints(common, hostAPI)
		want := append(append([]sbrutils.BlockEndpoint{}, common...), hostAPI[len(hostAPI)-1])
		if len(endpoints) != len(want) {
			t.Fatalf("Node %d fault endpoints = %v, want %v", index, endpoints, want)
		}
		for position, endpoint := range endpoints {
			if endpoint != want[position] {
				t.Fatalf("Node %d fault endpoints = %v, want %v", index, endpoints, want)
			}
		}
	}
}

func TestBPNResolveAPIOnEveryNodeUnionsSuccessfulLookups(t *testing.T) {
	hosts := []bpnNodeHost{
		{
			name: "worker-a",
			host: &bpnGetentTestHost{output: "10.0.14.10 STREAM api-int\n10.0.14.10 DGRAM api-int\n"},
		},
		{
			name: "worker-b",
			host: &bpnGetentTestHost{output: "10.0.14.10 STREAM api-int\n10.0.14.11 STREAM api-int\n"},
		},
		{
			name: "worker-c",
			host: &bpnGetentTestHost{output: "fd01::10 STREAM api-int\nfd01::10 DGRAM api-int\n"},
		},
	}
	endpoints, err := bpnResolveAPIOnEveryNode(t.Context(), hosts, "https://api-int.cluster.example:6443")
	if err != nil {
		t.Fatal(err)
	}
	want := []sbrutils.BlockEndpoint{
		{Address: "10.0.14.10", Port: 6443},
		{Address: "10.0.14.11", Port: 6443},
		{Address: "fd01::10", Port: 6443},
	}
	if len(endpoints) != len(want) {
		t.Fatalf("union endpoints = %v, want %v", endpoints, want)
	}
	for index, endpoint := range endpoints {
		if endpoint != want[index] {
			t.Fatalf("union endpoints = %v, want %v", endpoints, want)
		}
	}
}

// bpnCRISandboxList decodes one sandbox item into the listing shape that the
// crictl pods output uses.
func bpnCRISandboxList(item string) []bpnCRISandbox {
	var list struct {
		Items []bpnCRISandbox `json:"items"`
	}
	if err := json.Unmarshal([]byte(`{"items":[`+item+`]}`), &list); err != nil {
		return nil
	}

	return list.Items
}

// bpnCRIHost answers each host command with the first canned entry whose pattern
// the command contains. An entry can carry an error instead of a response.
type bpnCRIHost struct {
	responses []struct {
		pattern  string
		response string
		err      error
	}
	commands []string
}

func (host *bpnCRIHost) Run(_ context.Context, _ time.Duration, command string) (string, error) {
	host.commands = append(host.commands, command)
	for _, response := range host.responses {
		if strings.Contains(command, response.pattern) {
			if response.err != nil {
				return "", response.err
			}

			return response.response, nil
		}
	}

	return "", fmt.Errorf("unexpected host command %q", command)
}

func (host *bpnCRIHost) add(pattern, response string, err error) {
	host.responses = append(host.responses, struct {
		pattern  string
		response string
		err      error
	}{pattern, response, err})
}

// bpnCRISandboxWithCNI builds a sandbox listing item whose CNI result annotation
// names the /var/run/netns/cni-1 network namespace.
func bpnCRISandboxWithCNI() []bpnCRISandbox {
	return bpnCRISandboxList(`{"id":"sandbox-1","state":"SANDBOX_READY",` +
		`"metadata":{"uid":"pod-uid-1"},` +
		`"annotations":{"io.kubernetes.cri-o.CNIResult":` +
		`"{\"interfaces\":[{\"name\":\"eth0\",\"sandbox\":\"/var/run/netns/cni-1\"}]}"}}`)
}

const bpnInspectpRuntimePath = `{"info":{"runtimeSpec":{"linux":{"namespaces":[` +
	`{"type":"pid"},` +
	`{"type":"network","path":"/var/run/netns/runtime-1"}]}}}}`

func bpnTestPod() *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "sbr-agent-test", UID: "pod-uid-1"}}
}

func TestBPNPodNetnsPIDPrefersTheInspectPID(t *testing.T) {
	host := &bpnCRIHost{}
	host.add("crictl inspectp", `{"info":{"pid":12345,`+
		`"runtimeSpec":{"linux":{"namespaces":[`+
		`{"type":"network","path":"/var/run/netns/runtime-1"}]}}}}`, nil)
	pid, err := bpnPodNetnsPID(t.Context(), host, bpnCRISandboxWithCNI(),
		"sandbox-1", bpnTestPod())
	if err != nil {
		t.Fatal(err)
	}
	if pid != 12345 {
		t.Fatalf("the inspectp info.pid field must come first: %d", pid)
	}
	if len(host.commands) != 1 {
		t.Fatalf("a usable info.pid must not run a namespace lookup: %v", host.commands)
	}
}

func TestBPNPodNetnsPIDFallsThroughToTheRuntimeSpecPath(t *testing.T) {
	host := &bpnCRIHost{}
	host.add("crictl inspectp", bpnInspectpRuntimePath, nil)
	host.add("/var/run/netns/runtime-1", "10792\n", nil)
	pid, err := bpnPodNetnsPID(t.Context(), host, bpnCRISandboxList(
		`{"id":"sandbox-1","state":"SANDBOX_READY","metadata":{"uid":"pod-uid-1"}}`),
		"sandbox-1", bpnTestPod())
	if err != nil {
		t.Fatal(err)
	}
	if pid != 10792 {
		t.Fatalf("a missing info.pid must resolve through the runtime spec path: %d", pid)
	}
}

func TestBPNPodNetnsPIDFallsThroughOnAnInspectpError(t *testing.T) {
	host := &bpnCRIHost{}
	host.add("crictl inspectp", "", fmt.Errorf("SSH failed"))
	host.add("/var/run/netns/cni-1", "10793\n", nil)
	pid, err := bpnPodNetnsPID(t.Context(), host, bpnCRISandboxWithCNI(),
		"sandbox-1", bpnTestPod())
	if err != nil {
		t.Fatal(err)
	}
	if pid != 10793 {
		t.Fatalf("an inspectp error must fall through to the CNI result annotation: %d", pid)
	}
}

func TestBPNPodNetnsPIDFallsThroughOnAnInspectpDecodeError(t *testing.T) {
	host := &bpnCRIHost{}
	host.add("crictl inspectp", "not json", nil)
	host.add("/var/run/netns/cni-1", "10794\n", nil)
	pid, err := bpnPodNetnsPID(t.Context(), host, bpnCRISandboxWithCNI(),
		"sandbox-1", bpnTestPod())
	if err != nil {
		t.Fatal(err)
	}
	if pid != 10794 {
		t.Fatalf("an inspectp decode error must fall through to the CNI result annotation: %d", pid)
	}
}

func TestBPNPodNetnsPIDFallsThroughOnAFailedRuntimePath(t *testing.T) {
	host := &bpnCRIHost{}
	host.add("crictl inspectp", bpnInspectpRuntimePath, nil)
	host.add("/var/run/netns/runtime-1", "", fmt.Errorf("no live process"))
	host.add("/var/run/netns/cni-1", "10795\n", nil)
	pid, err := bpnPodNetnsPID(t.Context(), host, bpnCRISandboxWithCNI(),
		"sandbox-1", bpnTestPod())
	if err != nil {
		t.Fatal(err)
	}
	if pid != 10795 {
		t.Fatalf("a failed runtime path lookup must fall through to the CNI result annotation: %d", pid)
	}
}

func TestBPNPodNetnsPIDNamesEveryAttemptedSource(t *testing.T) {
	host := &bpnCRIHost{}
	host.add("crictl inspectp", `{"info":{}}`, nil)
	_, err := bpnPodNetnsPID(t.Context(), host, bpnCRISandboxList(
		`{"id":"sandbox-1","state":"SANDBOX_READY","metadata":{"uid":"pod-uid-1"}}`),
		"sandbox-1", bpnTestPod())
	if err == nil {
		t.Fatal("a sandbox without any usable source must fail the gate")
	}
	for _, wanted := range []string{
		"pod-uid-1", "the inspectp info.pid field",
		"the runtime spec network namespace", "the CNI result annotation",
	} {
		if !strings.Contains(err.Error(), wanted) {
			t.Fatalf("the gate failure must name %s: %v", wanted, err)
		}
	}
}

func TestBPNCNINetnsPathNamesTheSandboxNamespace(t *testing.T) {
	direct := bpnCRISandboxList(`{"id":"sandbox-1","state":"SANDBOX_READY",` +
		`"metadata":{"uid":"pod-uid-1"},` +
		`"annotations":{"io.kubernetes.cri-o.CNIResult":` +
		`"{\"interfaces\":[{\"name\":\"eth0\",\"sandbox\":\"/var/run/netns/cni-1\"}]}"}}`)
	if path := bpnCNINetnsPath(direct, "sandbox-1"); path != "/var/run/netns/cni-1" {
		t.Fatalf("the CNI result annotation must name the netns path, got %q", path)
	}
	wrapped := bpnCRISandboxList(`{"id":"sandbox-1","state":"SANDBOX_READY",` +
		`"metadata":{"uid":"pod-uid-1"},` +
		`"annotations":{"io.kubernetes.cri-o.CNIResult":` +
		`"{\"result\":{\"interfaces\":[{\"name\":\"eth0\",\"sandbox\":\"/var/run/netns/cni-2\"}]}}"}}`)
	if path := bpnCNINetnsPath(wrapped, "sandbox-1"); path != "/var/run/netns/cni-2" {
		t.Fatalf("a wrapped CNI result must name the netns path, got %q", path)
	}
	if path := bpnCNINetnsPath(wrapped, "other-sandbox"); path != "" {
		t.Fatalf("another sandbox must not answer the lookup, got %q", path)
	}
}

func TestBPNNetnsPIDResolvesThroughTheHost(t *testing.T) {
	host := &bpnGetentTestHost{output: "10792\n"}
	pid, err := bpnNetnsPID(t.Context(), host, "/var/run/netns/netns-1")
	if err != nil {
		t.Fatal(err)
	}
	if pid != 10792 {
		t.Fatalf("the netns scan must return the lowest live process PID, got %d", pid)
	}
	if len(host.commands) != 1 {
		t.Fatalf("the netns scan must run one command, got %v", host.commands)
	}
	command := host.commands[0]
	for _, wanted := range []string{"stat -Lc %i", "readlink", "sort -n", "/var/run/netns/netns-1"} {
		if !strings.Contains(command, wanted) {
			t.Fatalf("the netns scan must run the %s lookup, got %q", wanted, command)
		}
	}
	host = &bpnGetentTestHost{output: "\n"}
	if _, err := bpnNetnsPID(t.Context(), host, "/var/run/netns/netns-1"); err == nil ||
		!strings.Contains(err.Error(), "holds no live process") {
		t.Fatalf("an empty netns must fail the scan: %v", err)
	}
	host = &bpnGetentTestHost{err: fmt.Errorf("SSH failed")}
	if _, err := bpnNetnsPID(t.Context(), host, "/var/run/netns/netns-1"); err == nil ||
		!strings.Contains(err.Error(), "/var/run/netns/netns-1") {
		t.Fatalf("a failed scan must name the netns path: %v", err)
	}
}
