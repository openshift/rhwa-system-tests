package sbrutils

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type blockTestHost struct {
	commands []string
	timeouts []time.Duration
	run      func(string) (string, error)
}

func (host *blockTestHost) Run(_ context.Context, timeout time.Duration, command string) (string, error) {
	host.commands = append(host.commands, command)
	host.timeouts = append(host.timeouts, timeout)
	if host.run != nil {
		return host.run(command)
	}

	return "", nil
}

func blockTestNetwork() BlockNetwork {
	return BlockNetwork{
		API:        []BlockEndpoint{{Address: "192.0.2.1", Port: 6443}, {Address: "2001:db8::1", Port: 6443}},
		Storage:    []BlockEndpoint{{Address: "192.0.2.2", Port: 8123}, {Address: "2001:db8::2", Port: 8124}},
		Peers:      []string{"192.0.2.3", "2001:db8::3"},
		Management: []string{"192.0.2.4"},
	}
}

func TestBlockRestoreRejectsFirewallQueryErrors(t *testing.T) {
	fault, err := NewBlockNetworkFault(&blockTestHost{}, blockTestNetwork(), BlockStorageLoss, "query-error", false)
	if err != nil {
		t.Fatal(err)
	}

	for _, script := range []string{fault.applyScript(), fault.removeScript()} {
		command := exec.CommandContext(t.Context(), "sh", "-c",
			"iptables() { return 4; }\nip6tables() { return 4; }\n"+script)
		if output, err := command.CombinedOutput(); err == nil {
			t.Fatalf("a firewall query error must prevent success: %s", output)
		}
	}
}

func TestBlockRestorePreservesUnrelatedFirewallRules(t *testing.T) {
	fault, err := NewBlockNetworkFault(&blockTestHost{}, blockTestNetwork(), BlockStorageLoss, "unrelated", false)
	if err != nil {
		t.Fatal(err)
	}

	prelude := `iptables() {
shift 2
if [ "$1" != -S ]; then echo UNEXPECTED_MUTATION; return 99; fi
printf '%s\n' '-N EXISTING' '-A OUTPUT -j EXISTING'
}

ip6tables() { iptables "$@"; }
`
	command := exec.CommandContext(t.Context(), "sh", "-c", prelude+fault.removeScript())
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("absence of owned rules must preserve unrelated rules: %v, %s", err, output)
	}
}

func TestBlockFaultRestorationIsIdempotentAndActivationStartsNewCycle(t *testing.T) {
	host := &blockTestHost{}
	fault, err := NewBlockNetworkFault(host, blockTestNetwork(), BlockStorageLoss, "reuse", false)
	if err != nil {
		t.Fatal(err)
	}

	fault.prepared = true
	if err := fault.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := fault.Confirm(t.Context()); err != nil {
		t.Fatal(err)
	}

	firstActivation := fault.Evidence().ActiveAt
	if firstActivation.IsZero() {
		t.Fatal("confirmation must record its actual activation time")
	}

	if err := fault.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}

	commands := len(host.commands)
	if err := fault.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}

	if len(host.commands) != commands {
		t.Fatal("a second restoration must not mutate host state")
	}

	if err := fault.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}

	evidence := fault.Evidence()
	if !evidence.ActiveAt.IsZero() || !evidence.RestoredAt.IsZero() || !evidence.DispatchedAt.After(firstActivation) {
		t.Fatalf("a new fault cycle must not reuse prior confirmation times: %+v", evidence)
	}
}

func TestBlockFaultBootUnitOrdering(t *testing.T) {
	const bootUnit = "sbr-pre-kubelet@worker-0.service"
	const defaultOrdering = "crio.service kubelet.service"
	for _, scenario := range []struct {
		name, unit, ordering string
		wantError            bool
	}{
		{name: "default", ordering: defaultOrdering},
		{name: "boot-unit", unit: bootUnit, ordering: bootUnit + " " + defaultOrdering},
		{name: "missing-boot-unit", unit: bootUnit, ordering: defaultOrdering + " extra-" + bootUnit, wantError: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			host := &blockTestHost{run: func(command string) (string, error) {
				if strings.Contains(command, "/dev/tcp/") {
					return "1 192.0.2.1 6443 true true\n1 2001:db8::1 6443 true true\n", nil
				}

				return "", nil
			}}
			fault, err := NewBlockNetworkFault(host, blockTestNetwork(), BlockAPILoss, "boot-order", true)
			if err != nil {
				t.Fatal(err)
			}

			if err := fault.SetBootUnitOrdering(scenario.unit); err != nil {
				t.Fatal(err)
			}

			if err := fault.Prepare(t.Context()); err != nil {
				t.Fatal(err)
			}

			unitPath := filepath.Join(t.TempDir(), fault.Evidence().Unit)
			host.run = func(command string) (string, error) {
				command = strings.ReplaceAll(command, "/etc/systemd/system/"+fault.Evidence().Unit, unitPath)
				command = strings.ReplaceAll(command, "/var/lib/"+fault.Evidence().Unit, unitPath)
				output, err := exec.CommandContext(t.Context(), "sh", "-c", `ordering=$1
sudo() { shift 2; eval "$1"; }
systemctl() { if [ "$1" = show ]; then printf '%s\n' "$ordering"; fi; }
`+command, "sh", scenario.ordering).CombinedOutput()

				return string(output), err
			}
			if err := fault.Activate(t.Context()); (err != nil) != scenario.wantError {
				t.Fatalf("activation error = %v, want error %t", err, scenario.wantError)
			}

			if fault.Evidence().PersistentOrderingConfirmed == scenario.wantError {
				t.Fatalf("confirmation = %t, want %t", fault.Evidence().PersistentOrderingConfirmed, !scenario.wantError)
			}

			wantBefore := "Before=" + defaultOrdering
			if scenario.unit != "" {
				wantBefore += " " + scenario.unit
			}

			if !strings.Contains(host.commands[len(host.commands)-1], wantBefore+"\n") {
				t.Fatalf("fault service must declare %q", wantBefore)
			}
		})
	}
}

func TestBlockTransportProbeBatch(t *testing.T) {
	const prelude = `
sudo() { shift 2; eval "$1"; }
test() { [ "$2" = /proc/1/ns/net ]; }
nsenter() {
    shift 9
    case "$2" in
        192.0.2.1) return 0 ;;
        2001:db8::1) return 124 ;;
        *) return 127 ;;
    esac
}
`
	api := blockTestNetwork().API
	for _, scenario := range []struct {
		name       string
		failingPID int
		available  bool
		want       string
	}{
		{name: "all probes pass", failingPID: 1},
		{
			name: "one probe fails", failingPID: 1, available: true,
			want: "transport to 2001:db8::1:6443 in network namespace 1 must have available=true: actual=false",
		},
		{
			name: "missing namespace", failingPID: 42,
			want: "transport to 2001:db8::1:6443 in network namespace 42 must have available=false: actual=missing-namespace",
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			host := &blockTestHost{run: func(command string) (string, error) {
				output, err := exec.CommandContext(t.Context(), "sh", "-c", prelude+command).CombinedOutput()

				return string(output), err
			}}
			fault := &BlockNetworkFault{host: host}
			probes := []blockTransportProbe{
				{pid: 1, endpoint: api[0], available: true},
				{pid: scenario.failingPID, endpoint: api[1], available: scenario.available},
			}
			passed, err := fault.probeTransports(t.Context(), probes)
			if scenario.want == "" {
				if err != nil || len(passed) != 2 {
					t.Fatalf("all probes must pass, got %v, %v", passed, err)
				}
			} else if err == nil || err.Error() != scenario.want || len(passed) != 1 || passed[0] != probes[0] {
				t.Fatalf("only the first probe must pass, got %v, %v", passed, err)
			}

			if len(host.commands) != 1 || host.timeouts[0] != blockProbeBatchCall {
				t.Fatalf("the batch must use one host call with timeout %s, got %v", blockProbeBatchCall, host.timeouts)
			}

			command := host.commands[0]
			if strings.Count(command, " &\n") != len(probes) || !strings.Contains(command, "\nwait\n") ||
				!strings.Contains(command, `nsenter --target "$pid" --net -- timeout 3 bash -c`) ||
				!strings.Contains(command, `exec 3<>"/dev/tcp/$1/$2"`) {
				t.Fatalf("each TCP probe must run in the background before the script waits: %q", command)
			}
		})
	}
}

func TestBlockProbeAPIReportsEveryFailingPair(t *testing.T) {
	host := &blockTestHost{run: func(string) (string, error) {
		return "42 2001:db8::1 6443 true false\n42 192.0.2.1 6443 true true\n" +
			"1 2001:db8::1 6443 true true\n1 192.0.2.1 6443 true exit-127\n", nil
	}}
	network := blockTestNetwork()
	network.NamespacePIDs = []int{42}
	fault, err := NewBlockNetworkFault(host, network, BlockStorageLoss, "probe-api", false)
	if err != nil {
		t.Fatal(err)
	}

	err = fault.ProbeAPI(t.Context())
	want := "transport to 192.0.2.1:6443 in network namespace 1 must have available=true: actual=exit-127\n" +
		"transport to 2001:db8::1:6443 in network namespace 42 must have available=true: actual=false"
	if err == nil || err.Error() != want {
		t.Fatalf("the batch must report both failed pairs in probe order, got %v", err)
	}

	if len(host.commands) != 1 || strings.Count(host.commands[0], " &\n") != 4 {
		t.Fatalf("one host call must probe both endpoints from both namespaces, got %v", host.commands)
	}
}

func TestBlockFaultRejectsInvalidBootUnitOrdering(t *testing.T) {
	host := &blockTestHost{}
	fault, err := NewBlockNetworkFault(host, blockTestNetwork(), BlockStorageLoss, "unsafe-order", true)
	if err != nil {
		t.Fatal(err)
	}

	for _, unit := range []string{
		"sbr-boot.timer", "sbr-boot@.service", "sbr boot.service", "sbr-boot.service\nAfter=network.service",
		"crio.service", "kubelet.service", strings.Repeat("s", 248) + ".service",
		"sbr-boot$(touch file).service", "/etc/systemd/system/sbr-boot.service", fault.Evidence().Unit,
	} {
		if err := fault.SetBootUnitOrdering(unit); err == nil {
			t.Errorf("accepted invalid boot service name %q", unit)
		}
	}

	if len(host.commands) != 0 {
		t.Fatal("validating the boot service name must not modify the host")
	}
}

func TestBlockStorageHandlePermitsIndependentAPIFault(t *testing.T) {
	host := &blockTestHost{run: func(command string) (string, error) {
		if strings.Contains(command, "/dev/tcp/") {
			return "", errors.New("a separate API fault remains active")
		}

		return "", nil
	}}
	fault, err := NewBlockNetworkFault(host, blockTestNetwork(), BlockStorageLoss, "independent", false)
	if err != nil {
		t.Fatal(err)
	}

	fault.prepared = true
	if err := fault.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := fault.Confirm(t.Context()); err != nil {
		t.Fatalf("a storage handle must check its own fault while API loss continues: %v", err)
	}

	if err := fault.Restore(t.Context()); err != nil {
		t.Fatalf("storage restoration must permit a separate active API fault: %v", err)
	}
}

func TestBlockPartitionPreservesStorageInBothDirections(t *testing.T) {
	fault, err := NewBlockNetworkFault(&blockTestHost{}, blockTestNetwork(),
		BlockSingletonIsolation, "storage-exception", false)
	if err != nil {
		t.Fatal(err)
	}

	for _, tool := range []string{"iptables", "ip6tables"} {
		rules := fault.rules(tool)
		for _, endpoint := range fault.network.Storage {
			if blockFamily(endpoint.Address) != tool {
				continue
			}

			outgoing, incoming, rejected := -1, -1, len(rules)
			for ruleIndex, rule := range rules {
				if strings.Contains(rule, "-d "+endpoint.Address+" --dport") && strings.HasSuffix(rule, "-j RETURN") {
					outgoing = ruleIndex
				}

				if strings.Contains(rule, "-s "+endpoint.Address+" --sport") && strings.HasSuffix(rule, "-j RETURN") {
					incoming = ruleIndex
				}

				if strings.HasSuffix(rule, "-j REJECT") && ruleIndex < rejected {
					rejected = ruleIndex
				}
			}

			if outgoing < 0 || incoming < 0 || outgoing >= rejected || incoming >= rejected {
				t.Fatalf("partition must preserve storage requests and responses before rejecting cluster traffic: %v", rules)
			}
		}
	}
}

func TestBlockLatencyRequiresCurrentEndpointFilters(t *testing.T) {
	host := &blockTestHost{run: func(command string) (string, error) {
		if strings.Contains(command, "qdisc show") {
			return `[{"kind":"netem","handle":"7991:","packets":42,"options":{"delay":{"delay":20,"jitter":0}}}]`, nil
		}

		if strings.Contains(command, "filter show") {
			return `[]`, nil
		}

		return "", nil
	}}
	fault, err := NewBlockNetworkFault(host, blockTestNetwork(), BlockStorageLatency, "latency", false)
	if err != nil {
		t.Fatal(err)
	}

	fault.prepared = true
	fault.device = "test0"
	if err := fault.Confirm(t.Context()); err == nil {
		t.Fatal("historical latency packets must not replace current endpoint filters")
	}

	if !fault.Evidence().ActiveAt.IsZero() {
		t.Fatal("an unconfirmed latency fault must not have an activation time")
	}
}

func TestBlockJournalRestoresAfterLostActivationAcknowledgement(t *testing.T) {
	host := &blockTestHost{run: func(command string) (string, error) {
		if command == "sudo chattr +i /var/lib/medik8s/state" {
			return "", errors.New("SSH acknowledgement lost")
		}

		if strings.Contains(command, "command -v chattr") {
			return "---------------------- /var/lib/medik8s/state", nil
		}

		return "", nil
	}}
	fault, err := NewBlockJournalFault(host, "lost-ack")
	if err != nil {
		t.Fatal(err)
	}

	if err := fault.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := fault.Activate(t.Context()); err == nil {
		t.Fatal("activation must report its lost acknowledgement")
	}

	if err := fault.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}

	for _, command := range host.commands {
		if command == "sudo chattr -i /var/lib/medik8s/state" {
			return
		}
	}

	t.Fatal("cleanup must restore a possibly applied immutable flag")
}

func TestParseCephEndpointsPreservesAdvertisedPortsAndIPv6(t *testing.T) {
	monitors := []byte(`{"mons":[{"public_addrs":{"addrvec":[` +
		`{"addr":"192.0.2.2:4330/0"},{"addr":"[2001:db8::2]:4331/0"}]}}]}`)
	osds := []byte(`{"osds":[{"public_addrs":{"addrvec":[{"addr":"192.0.2.2:8123/0"},{"addr":"[2001:db8::2]:8124/0"}]}}]}`)
	endpoints, err := ParseCephEndpoints(monitors, osds)
	if err != nil {
		t.Fatal(err)
	}

	if len(endpoints) != 4 || endpoints[0].Port != 4330 || endpoints[3].Port != 8124 {
		t.Fatalf("use every advertised endpoint without a fixed port range: %v", endpoints)
	}
}

func TestDiscoverRBDStorageClassRequiresUnambiguousSelection(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := storagev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "rbd-a"}, Provisioner: "rook-ceph.rbd.csi.ceph.com"},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "rbd-b"}, Provisioner: "rook-ceph.rbd.csi.ceph.com"},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "nfs"}, Provisioner: "nfs.example.com"},
	).Build()
	_, err := DiscoverRBDStorageClass(t.Context(), k8sClient, "")
	var prerequisite *BlockPrerequisiteError
	if !errors.As(err, &prerequisite) {
		t.Fatalf("ambiguous classes must report a prerequisite: %v", err)
	}

	selected, err := DiscoverRBDStorageClass(t.Context(), k8sClient, "rbd-b")
	if err != nil || selected != "rbd-b" {
		t.Fatalf("select the existing explicit RBD class: %s, %v", selected, err)
	}

	if _, err := DiscoverRBDStorageClass(t.Context(), k8sClient, "nfs"); !errors.As(err, &prerequisite) {
		t.Fatalf("an override cannot select a different provisioner: %v", err)
	}
}
