package tests

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrutils"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/clients"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestBPNWorkloadDigestRequiresSHA256Hex(t *testing.T) {
	invalid := []string{"sha256:" + strings.Repeat("g", 64), "sha256:" + strings.Repeat("A", 64), "sha256:abc"}
	for _, value := range invalid {
		if bpnValidImageDigest(value) {
			t.Errorf("invalid image digest was accepted: %s", value)
		}
	}
	if !bpnValidImageDigest("sha256:" + strings.Repeat("a", 64)) {
		t.Fatal("valid image digest was rejected")
	}
}

func TestBPNConfigurationRetirementKeepsDeletionPending(t *testing.T) {
	config := buildSBRC("test-config", nil)
	config.SetUID("config-uid")
	config.SetFinalizers([]string{"test.example/retirement"})
	err := unstructured.SetNestedStringSlice(config.Object, []string{"worker-a"},
		"status", "retirement", "outstandingChecks")
	if err != nil {
		t.Fatal(err)
	}
	originalClient := APIClient
	APIClient = &clients.Settings{Client: clientfake.NewClientBuilder().WithObjects(config.DeepCopy()).Build()}
	t.Cleanup(func() { APIClient = originalClient })
	fixture := &bpnFixture{config: config}
	err = fixture.deleteFixture(t.Context(), config)
	if err == nil || !strings.Contains(err.Error(), "config-uid") || !strings.Contains(err.Error(), "worker-a") {
		t.Fatalf("normal deletion must report the pending configuration and outstanding check: %v", err)
	}
}

type bpnJournalCleanupHost struct {
	restored bool
}

func (host *bpnJournalCleanupHost) Run(_ context.Context, _ time.Duration, command string) (string, error) {
	if strings.Contains(command, "sudo chattr -i") {
		host.restored = true
	}

	return "-------------- /var/lib/medik8s/state", nil
}

type bpnRefusedCancellationClient struct{ client.Client }

func (bpnRefusedCancellationClient) Get(_ context.Context, _ client.ObjectKey, object client.Object,
	_ ...client.GetOption,
) error {
	object.SetUID("pending-request")

	return nil
}

func (bpnRefusedCancellationClient) Delete(_ context.Context, _ client.Object, _ ...client.DeleteOption) error {
	return apierrors.NewForbidden(schema.GroupResource{Resource: "storagebasedremediations"}, "worker-a",
		fmt.Errorf("deletion refused"))
}

func TestBPNJournalCleanupKeepsWritesBlockedWhenCancellationFails(t *testing.T) {
	originalClient := APIClient
	APIClient = &clients.Settings{Client: bpnRefusedCancellationClient{}}
	t.Cleanup(func() { APIClient = originalClient })
	host := &bpnJournalCleanupHost{}
	fault, err := sbrutils.NewBlockJournalFault(host, "cleanup-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = fault.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = fault.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	request := &unstructured.Unstructured{}
	request.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "storage-based-remediation.medik8s.io",
		Version: "v1alpha1", Kind: "StorageBasedRemediation",
	})
	request.SetName("worker-a")
	request.SetNamespace("operator")
	request.SetUID("pending-request")
	fixture := &bpnFixture{
		requests:      []*unstructured.Unstructured{request},
		journalFaults: []*bpnOwnedJournalFault{{BlockJournalFault: fault, releaseRequestsBeforeRestore: true}},
	}
	var failures []error
	fixture.restoreCleanupFaults(func(_ string, operation func() error) {
		if operationErr := operation(); operationErr != nil {
			failures = append(failures, operationErr)
		}
	})
	if host.restored {
		t.Fatal("cleanup restored journal writes while a request could still execute")
	}
	if len(failures) == 0 {
		t.Fatal("cleanup must report failed cancellation")
	}
}

type bpnCleanupCore struct {
	typedcorev1.CoreV1Interface
	nodes typedcorev1.NodeInterface
}

func (core bpnCleanupCore) Nodes() typedcorev1.NodeInterface {
	return core.nodes
}

type bpnCleanupNodes struct {
	typedcorev1.NodeInterface
	get func(context.Context) (*corev1.Node, error)
}

func (nodes bpnCleanupNodes) Get(ctx context.Context, _ string, _ metav1.GetOptions) (*corev1.Node, error) {
	return nodes.get(ctx)
}

type bpnReleasedRequestClient struct {
	client.Client
	get func(context.Context) error
}

func (requestClient bpnReleasedRequestClient) Get(ctx context.Context, _ client.ObjectKey, _ client.Object,
	_ ...client.GetOption,
) error {
	if err := requestClient.get(ctx); err != nil {
		return err
	}

	return apierrors.NewNotFound(schema.GroupResource{Resource: "storagebasedremediations"}, "worker-a")
}

func bpnNewPendingSBR() *unstructured.Unstructured {
	request := &unstructured.Unstructured{}
	request.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "storage-based-remediation.medik8s.io",
		Version: "v1alpha1", Kind: "StorageBasedRemediation",
	})
	request.SetName("worker-a")
	request.SetNamespace("operator")
	request.SetUID("pending-request")

	return request
}

func TestBPNRequestReleaseSharesOneDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	expectedDeadline, _ := ctx.Deadline()
	var deletionDeadline, restrictionDeadline time.Time
	requestClient := bpnReleasedRequestClient{get: func(call context.Context) error {
		deletionDeadline, _ = call.Deadline()
		timer := time.NewTimer(30 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-call.Done():
			return call.Err()
		case <-timer.C:
			return nil
		}
	}}
	nodes := bpnCleanupNodes{get: func(call context.Context) (*corev1.Node, error) {
		restrictionDeadline, _ = call.Deadline()
		<-call.Done()

		return nil, call.Err()
	}}
	originalClient := APIClient
	APIClient = &clients.Settings{Client: requestClient, CoreV1Interface: bpnCleanupCore{nodes: nodes}}
	t.Cleanup(func() { APIClient = originalClient })
	fixture := &bpnFixture{nodes: []*bpnNode{{initial: &corev1.Node{}}}}
	if err := fixture.deleteSBRAndWaitForBaselineRestrictionsWithin(
		ctx, bpnNewPendingSBR()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("release error = %v, want the shared deadline", err)
	}
	if !deletionDeadline.Equal(expectedDeadline) || !restrictionDeadline.Equal(expectedDeadline) {
		t.Fatalf("deletion deadline %s and restriction deadline %s must equal %s",
			deletionDeadline, restrictionDeadline, expectedDeadline)
	}
}

func TestBPNJournalCleanupRestoresWritesAfterRelease(t *testing.T) {
	host := &bpnJournalCleanupHost{}
	checkedRequest, checkedRestrictions := false, false
	requestClient := bpnReleasedRequestClient{get: func(context.Context) error {
		if host.restored {
			t.Fatal("journal writes returned before request deletion")
		}
		checkedRequest = true

		return nil
	}}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-a", UID: "node-a"}}
	nodes := bpnCleanupNodes{get: func(context.Context) (*corev1.Node, error) {
		if !checkedRequest || host.restored {
			t.Fatal("restriction checks must follow deletion and precede journal restoration")
		}
		checkedRestrictions = true

		return node, nil
	}}
	originalClient := APIClient
	APIClient = &clients.Settings{Client: requestClient, CoreV1Interface: bpnCleanupCore{nodes: nodes}}
	t.Cleanup(func() { APIClient = originalClient })
	fault, err := sbrutils.NewBlockJournalFault(host, "cleanup-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = fault.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = fault.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	fixture := &bpnFixture{
		nodes:         []*bpnNode{{initial: node}},
		requests:      []*unstructured.Unstructured{bpnNewPendingSBR()},
		journalFaults: []*bpnOwnedJournalFault{{BlockJournalFault: fault, releaseRequestsBeforeRestore: true}},
	}
	if !fixture.restoreCleanupFaults(func(_ string, operation func() error) {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}) || !host.restored || !checkedRestrictions {
		t.Fatal("cleanup must restore journal writes after deletion and restriction release")
	}
}

func TestBPNRestorationRejectsEarlierPeerReboot(t *testing.T) {
	baseline := time.Now().Add(-time.Minute)
	for _, sampleOffset := range []time.Duration{time.Second, 59 * time.Second} {
		fixture := &bpnFixture{baseline: baseline}
		for index := range 5 {
			fixture.nodes = append(fixture.nodes, &bpnNode{
				initial: &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("worker-%d", index)}}, boot: "expected",
			})
		}
		fixture.nodes[0].rebootObservedAt = baseline.Add(30 * time.Second)
		fixture.samples = []bpnBootSample{{At: baseline.Add(sampleOffset), Node: "worker-4", ID: "unexpected"}}
		if err := fixture.finalRestoredObservation(); err == nil || !strings.Contains(err.Error(), "worker-4 rebooted") {
			t.Fatalf("peer reboot before final observation must fail: %v", err)
		}
		for _, node := range fixture.nodes {
			if node.boot != "expected" {
				t.Fatal("restoration must preserve expected boot IDs")
			}
		}
	}
}

func TestBPNRestorationAllowsOnlyConfirmedTargetReboot(t *testing.T) {
	baseline := time.Now().Add(-time.Minute)
	fixture := &bpnFixture{baseline: baseline}
	for index := range 3 {
		fixture.nodes = append(fixture.nodes, &bpnNode{
			initial: &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("worker-%d", index)}}, boot: "expected",
		})
	}
	fixture.nodes[0].boot = "confirmed"
	fixture.nodes[0].rebootObservedAt = baseline.Add(30 * time.Second)
	fixture.samples = []bpnBootSample{
		{At: baseline, Node: "worker-0", ID: "original"},
		{At: fixture.nodes[0].rebootObservedAt, Node: "worker-0", ID: "confirmed"},
	}
	if err := fixture.checkRestorationBoots(); err != nil {
		t.Fatal(err)
	}
	fixture.samples = append(fixture.samples, bpnBootSample{
		At: fixture.nodes[0].rebootObservedAt.Add(time.Second), Node: "worker-0", ID: "another-reboot",
	})
	if err := fixture.checkRestorationBoots(); err == nil {
		t.Fatal("a second target reboot must fail restoration")
	}
}

func TestBPNRestorationAllowsAdditionalTargetBootsOnlyAfterFirstObservedChange(t *testing.T) {
	baseline := time.Now().Add(-time.Minute)
	for _, changes := range []int{0, 1, 2} {
		t.Run(fmt.Sprintf("%d changes", changes), func(t *testing.T) {
			fixture := &bpnFixture{baseline: baseline, allowAdditionalTargetBoots: true}
			for index := range 3 {
				fixture.nodes = append(fixture.nodes, &bpnNode{
					initial: &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("worker-%d", index)}},
					boot:    "original",
				})
			}
			if fixture.additionalTargetBootsAllowed(0) {
				t.Fatal("zero verified changes must not permit additional boots")
			}
			for change := range changes {
				observedAt := baseline.Add(time.Duration(change+1) * time.Second)
				fixture.samples = append(fixture.samples, bpnBootSample{
					At: observedAt, Node: "worker-0", ID: fmt.Sprintf("changed-%d", change),
				})
				if change == 0 {
					fixture.nodes[0].boot = "changed-0"
					fixture.nodes[0].rebootObservedAt = observedAt
				}
			}
			if err := fixture.checkRestorationBoots(); err != nil {
				t.Fatalf("restoration rejected %d target changes: %v", changes, err)
			}
			if err := fixture.checkRecordedBootIDsUnchanged(baseline); err != nil {
				t.Fatalf("the baseline comparison rejected %d target changes: %v", changes, err)
			}
			fixture.samples = append(fixture.samples, bpnBootSample{
				At: baseline.Add(3 * time.Second), Node: "worker-1", ID: "peer-reboot",
			})
			if err := fixture.checkRestorationBoots(); err == nil {
				t.Fatal("a peer reboot must fail restoration")
			}
		})
	}
}

func TestBPNTaintCheckPreservesUnrelatedTaints(t *testing.T) {
	baseline := []corev1.Taint{
		{Key: "administrator.example/retain", Value: "original", Effect: corev1.TaintEffectNoSchedule},
		{Key: "node.kubernetes.io/out-of-service", Value: "nodeshutdown", Effect: corev1.TaintEffectNoExecute},
	}
	if !bpnSameTaints([]corev1.Taint{baseline[1], baseline[0]}, baseline) {
		t.Fatal("taint order must not change the comparison")
	}
	changed := append([]corev1.Taint(nil), baseline...)
	changed[0].Value = "changed"
	if bpnSameTaints(changed, baseline) {
		t.Fatal("an unrelated taint change must fail restoration")
	}
	if bpnSameTaints(baseline[1:], baseline) {
		t.Fatal("a removed original taint must fail restoration")
	}
}

func TestBPNAdministratorCleanupPreservesExistingFixtureTaint(t *testing.T) {
	fixture := bpnAdministratorTaints()[0]
	initial := &corev1.Node{Spec: corev1.NodeSpec{Taints: []corev1.Taint{fixture}}}
	if bpnOwnedAdministratorTaint(fixture, initial) {
		t.Fatal("cleanup must not remove a taint that existed before the test")
	}
	if !bpnOwnedAdministratorTaint(fixture, &corev1.Node{}) {
		t.Fatal("cleanup must identify the fixture added by this test")
	}
}

type bpnPhaseNodes struct {
	typedcorev1.NodeInterface
	nodes     map[string]*corev1.Node
	deadlines []time.Time
	checked   []string
}

func (nodes *bpnPhaseNodes) Get(ctx context.Context, name string, _ metav1.GetOptions) (*corev1.Node, error) {
	deadline, _ := ctx.Deadline()
	nodes.deadlines = append(nodes.deadlines, deadline)
	nodes.checked = append(nodes.checked, name)

	return nodes.nodes[name].DeepCopy(), nil
}

func (nodes *bpnPhaseNodes) Update(ctx context.Context, node *corev1.Node,
	_ metav1.UpdateOptions,
) (*corev1.Node, error) {
	deadline, _ := ctx.Deadline()
	nodes.deadlines = append(nodes.deadlines, deadline)
	nodes.nodes[node.Name] = node.DeepCopy()

	return node.DeepCopy(), nil
}

func bpnUseFakeAPIWithTestLabeledNodes(t *testing.T) (*bpnFixture, *bpnPhaseNodes) {
	t.Helper()
	fixture := &bpnFixture{name: "owned"}
	nodes := &bpnPhaseNodes{nodes: map[string]*corev1.Node{}}
	for index := range 3 {
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
			Name: fmt.Sprintf("worker-%d", index), UID: types.UID(fmt.Sprintf("uid-%d", index)),
		}}
		fixture.nodes = append(fixture.nodes, &bpnNode{initial: node.DeepCopy()})
		node.Labels = map[string]string{"tests.medik8s.io/block-per-node": fixture.name}
		nodes.nodes[node.Name] = node
	}
	originalClient := APIClient
	APIClient = &clients.Settings{CoreV1Interface: bpnCleanupCore{nodes: nodes}}
	t.Cleanup(func() { APIClient = originalClient })

	return fixture, nodes
}

func TestBPNNodeCleanupChecksAllNodesWithinOneDeadline(t *testing.T) {
	fixture, nodes := bpnUseFakeAPIWithTestLabeledNodes(t)
	nodes.nodes["worker-0"].UID = "replacement"
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	err := bpnCleanupPollWithin(ctx, fixture.checkAllNodesReadyAndBootIDsMatch)
	if !bpnIsPermanent(err) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("changed identity must stop this phase promptly: %v", err)
	}
	if len(nodes.checked) != 3 {
		t.Fatalf("all three Nodes must be checked: %v", nodes.checked)
	}
	for _, observed := range nodes.deadlines {
		if !observed.Equal(deadline) {
			t.Fatalf("Node checks must share deadline %s, observed %s", deadline, observed)
		}
	}
	for _, name := range []string{"worker-0", "worker-1", "worker-2"} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("cleanup must retain each Node failure: %v", err)
		}
	}
}

func TestBPNLabelsRestoreOtherNodesAfterPermanentFailure(t *testing.T) {
	fixture, nodes := bpnUseFakeAPIWithTestLabeledNodes(t)
	const key = "tests.medik8s.io/block-per-node"
	nodes.nodes["worker-0"].UID = "replacement"
	fixture.nodes[2].initial.Labels = map[string]string{key: "original"}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	err := fixture.restoreWorkerLabels(ctx)
	if !bpnIsPermanent(err) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("permanent label failure must remain a failure: %v", err)
	}
	if nodes.nodes["worker-0"].Labels[key] != fixture.name {
		t.Fatal("cleanup must not modify a replacement Node")
	}
	if _, present := nodes.nodes["worker-1"].Labels[key]; present {
		t.Fatal("cleanup must still remove the second Node's owned label")
	}
	if nodes.nodes["worker-2"].Labels[key] != "original" {
		t.Fatal("cleanup must still restore the third Node's original label")
	}
	for _, observed := range nodes.deadlines {
		if !observed.Equal(deadline) {
			t.Fatalf("label checks and updates must share deadline %s, observed %s", deadline, observed)
		}
	}
}

func TestBPNCleanupPollRetriesTransientErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	transient := errors.New("API temporarily unavailable")
	err := bpnCleanupPollWithin(ctx, func(context.Context) error { return transient })
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, transient) || bpnIsPermanent(err) {
		t.Fatalf("a transient error must retain the retry deadline: %v", err)
	}
}

func bpnNewCleanupFixtures() (template, config *unstructured.Unstructured) {
	template = bpnNewPendingSBR()
	template.SetName("template")
	template.SetUID(types.UID("template"))
	template.SetKind("StorageBasedRemediationTemplate")
	config = bpnNewPendingSBR()
	config.SetName("config")
	config.SetUID(types.UID("config"))
	config.SetKind("StorageBasedRemediationConfig")

	return template, config
}

func TestBPNFixtureDeletionRetriesTheNHCDeletionDenial(t *testing.T) {
	request := bpnNewBoundSBR(t)
	nhc := bpnNewCleanupNHC(request)
	template, config := bpnNewCleanupFixtures()
	// The request is already gone. The NHC record outlives it for one reconcile
	// interval, so the first deletion attempt still meets the denial.
	cluster := bpnNewReleaseCluster(nhc, nil)
	bpnUseReleaseAPI(t, cluster, template, config)
	fixture := &bpnFixture{ctx: t.Context(), nhc: nhc, template: template, config: config}
	if err := fixture.deleteFixtures(nil); err != nil {
		t.Fatalf("the NHC deletion retry must finish the fixture deletions: %v", err)
	}
	cluster.mu.Lock()
	deletions := append([]string(nil), cluster.deletions...)
	nhcDeleted := cluster.nhc == nil
	cluster.mu.Unlock()
	want := []string{
		"NodeHealthCheck",
		"NodeHealthCheck",
		"StorageBasedRemediationTemplate",
		"StorageBasedRemediationConfig",
	}
	if !nhcDeleted || len(deletions) != len(want) {
		t.Fatalf("the NHC deletion must be denied once and retried, got %v", deletions)
	}
	for index, kind := range want {
		if deletions[index] != kind {
			t.Fatalf("the NHC deletion must be denied once and retried, got %v", deletions)
		}
	}
}

func TestBPNHCRecordPersistsWhileRequestLives(t *testing.T) {
	request := bpnNewBoundSBR(t)
	nhc := bpnNewCleanupNHC(request)
	cluster := bpnNewReleaseCluster(nhc, request)
	bpnUseReleaseAPI(t, cluster, nil, nil)
	if err := APIClient.Delete(t.Context(), nhc.DeepCopy()); err == nil {
		t.Fatal("the admission denial must reject the NHC deletion")
	}
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(nhc.GroupVersionKind())
	if err := APIClient.Get(t.Context(), client.ObjectKeyFromObject(nhc), current); err != nil {
		t.Fatal(err)
	}
	if !bpnNHCRecordsRemediation(current) {
		t.Fatal("the record must persist while the remediation request lives")
	}
}

func TestBPNFixtureDeletionKeepsDependenciesWhenNHCDeletionFails(t *testing.T) {
	request := bpnNewBoundSBR(t)
	nhc := bpnNewCleanupNHC(request)
	template, config := bpnNewCleanupFixtures()
	cluster := bpnNewReleaseCluster(nhc, request)
	// The stored NHC has a different UID, so the deletion aborts on the identity
	// check instead of spending its whole budget.
	stored := nhc.DeepCopy()
	stored.SetUID(types.UID("replacement-nhc"))
	cluster.mu.Lock()
	cluster.nhc = stored
	cluster.mu.Unlock()
	bpnUseReleaseAPI(t, cluster, template, config)
	fixture := &bpnFixture{ctx: t.Context(), nhc: nhc, template: template, config: config}
	err := fixture.deleteFixtures(nil)
	if err == nil || !strings.Contains(err.Error(), nhc.GetName()) {
		t.Fatalf("a failed NHC deletion must report the NHC: %v", err)
	}
	cluster.mu.Lock()
	deletions := append([]string(nil), cluster.deletions...)
	nhcKept := cluster.nhc != nil
	cluster.mu.Unlock()
	if len(deletions) != 0 {
		t.Fatalf("a failed NHC deletion must stop the fixture deletions, got %v", deletions)
	}
	if !nhcKept {
		t.Fatal("a failed NHC deletion must keep the NHC")
	}
	for _, object := range []*unstructured.Unstructured{template, config} {
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(object.GroupVersionKind())
		if err := APIClient.Get(t.Context(), client.ObjectKeyFromObject(object), current); err != nil {
			t.Fatalf("the NHC dependencies must stay in place while the NHC remains: %v", err)
		}
	}
	cluster.mu.Lock()
	cluster.nhc.SetUID(nhc.GetUID())
	bpnModelNHCClearsRecordedRemediation(cluster.nhc)
	cluster.mu.Unlock()
	if err := fixture.deleteFixtures(nil); err != nil {
		t.Fatalf("the fixture deletions must finish once the NHC identity returns: %v", err)
	}
	cluster.mu.Lock()
	nhcDeleted := cluster.nhc == nil
	cluster.mu.Unlock()
	if !nhcDeleted {
		t.Fatal("the NHC deletion must succeed once its identity returns and its record clears")
	}
}

func TestBPNFixtureDeletionBudgets(t *testing.T) {
	nhc := bpnNewPendingSBR()
	nhc.SetKind("NodeHealthCheck")
	template, config := bpnNewCleanupFixtures()
	fixture := &bpnFixture{nhc: nhc, template: template, config: config}
	sequence := fixture.fixtureDeletions()
	want := []bpnFixtureDeletion{
		{object: nhc, budget: sbrparams.BPNRelease, remainingDependOnIt: true},
		{object: template, budget: sbrparams.BPNRelease},
		{object: config, budget: sbrparams.BPNAgentReady},
	}
	if len(sequence) != len(want) {
		t.Fatalf("the deletion sequence = %v, want %v", sequence, want)
	}
	for index, deletion := range sequence {
		if deletion.object != want[index].object || deletion.budget != want[index].budget ||
			deletion.remainingDependOnIt != want[index].remainingDependOnIt {
			t.Fatalf("the deletion sequence = %v, want %v", sequence, want)
		}
	}
}

func TestBPNFixturePhaseWaitsForOwnedOperands(t *testing.T) {
	claim := bpnNewObjectWithOwnerUID("PersistentVolumeClaim", "probe", "claim", "config")
	fixture, api := bpnUseFakeAPIWithOwnedOperands(t, claim)
	fixture.config = bpnNewPendingSBR()
	fixture.config.SetName("config")
	fixture.config.SetUID("config")
	owners := map[types.UID]bool{"config": true, "claim": true}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := bpnCleanupPollWithin(ctx, func(call context.Context) error {
		return fixture.checkNoOwnedSBRConfigOperands(call, owners)
	})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "probe") {
		t.Fatalf("the operand phase must wait for its owned claim: %v", err)
	}
	if err := api.Resource(corev1.SchemeGroupVersion.WithResource("persistentvolumeclaims")).
		Namespace(claim.GetNamespace()).Delete(t.Context(), claim.GetName(), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.checkNoOwnedSBRConfigOperands(t.Context(), owners); err != nil {
		t.Fatalf("a deleted claim must satisfy the operand phase: %v", err)
	}
}

func TestBPNRecoveryRequiresReadyAgentOnEachWorker(t *testing.T) {
	agent := bpnNewReadyOperandPod(sbrparams.AgentContainerName)
	running := map[string]bool{"current-" + sbrparams.AgentContainerName: true}
	for _, test := range []struct {
		name   string
		change func(*corev1.Pod)
	}{
		{name: "missing agent", change: func(pod *corev1.Pod) { pod.Spec.Containers = nil }},
		{name: "unready agent", change: func(pod *corev1.Pod) { pod.Status.ContainerStatuses[0].Ready = false }},
		{name: "unready Pod", change: func(pod *corev1.Pod) {
			pod.Status.Conditions[0].Status = corev1.ConditionFalse
		}},
		{name: "stopped agent", change: func(pod *corev1.Pod) { pod.Status.ContainerStatuses[0].State.Running = nil }},
		{name: "terminating agent", change: func(pod *corev1.Pod) {
			now := metav1.Now()
			pod.DeletionTimestamp = &now
		}},
		{name: "stale agent container", change: func(pod *corev1.Pod) {
			pod.Status.ContainerStatuses[0].ContainerID = "cri-o://prior-agent"
		}},
		{name: "different configuration", change: func(pod *corev1.Pod) { pod.Labels["sbrconfig"] = "other" }},
		{name: "different worker", change: func(pod *corev1.Pod) { pod.Spec.NodeName = "worker-0" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			pod := agent.DeepCopy()
			test.change(pod)
			if err := bpnCheckNodeOperands([]corev1.Pod{*pod}, "owned", "worker-4", running, false); err == nil {
				t.Fatal("invalid agent state passed recovery")
			}
		})
	}
	if err := bpnCheckNodeOperands([]corev1.Pod{agent}, "owned", "worker-4", running, false); err != nil {
		t.Fatalf("the Ready agent must pass without a reporter: %v", err)
	}
}

func bpnNewReadyOperandPod(containerName string) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: containerName, Namespace: medik8sparams.OperatorNs, Labels: map[string]string{"sbrconfig": "owned"},
		},
		Spec: corev1.PodSpec{NodeName: "worker-4", Containers: []corev1.Container{{Name: containerName}}},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: containerName, ContainerID: "cri-o://current-" + containerName, Ready: true,
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}},
		},
	}
}

func TestBPNRecoveryChecksFifthWorkersNodeState(t *testing.T) {
	fixture, nodes := bpnUseFakeAPIWithTestLabeledNodes(t)
	for index := range 5 {
		name := fmt.Sprintf("worker-%d", index)
		node := bpnNewReadyLinuxWorker(name)
		node.UID = types.UID(name)
		node.Status.NodeInfo.BootID = name + "-boot"
		node.Status.Conditions = append(node.Status.Conditions,
			corev1.NodeCondition{Type: sbrparams.SBRStorageUnhealthyCondition, Status: corev1.ConditionFalse})
		nodes.nodes[name] = &node
		expected := &bpnNode{initial: node.DeepCopy(), boot: node.Status.NodeInfo.BootID}
		if index < len(fixture.nodes) {
			fixture.nodes[index] = expected
		} else {
			fixture.nodes = append(fixture.nodes, expected)
		}
	}
	fixture.adminAdded = true
	target := nodes.nodes["worker-0"]
	target.Spec.Unschedulable = true
	target.Spec.Taints = bpnAdministratorTaints()
	check := func() error { return fixture.checkWorkerRecoveryInAPI(t.Context(), corev1.ConditionFalse) }
	if err := check(); err != nil {
		t.Fatalf("recovery must preserve administrator restrictions: %v", err)
	}
	fifth := nodes.nodes["worker-4"]
	for _, test := range []struct {
		name   string
		change func(*corev1.Node)
	}{
		{name: "not ready", change: func(node *corev1.Node) { node.Status.Conditions[0].Status = corev1.ConditionFalse }},
		{name: "unhealthy storage", change: func(node *corev1.Node) {
			node.Status.Conditions[1].Status = corev1.ConditionTrue
		}},
		{name: "still cordoned", change: func(node *corev1.Node) { node.Spec.Unschedulable = true }},
		{name: "retained OutOfService", change: func(node *corev1.Node) { node.Spec.Taints = bpnAdministratorTaints()[:1] }},
		{name: "different boot ID", change: func(node *corev1.Node) { node.Status.NodeInfo.BootID = "unexpected" }},
		{name: "different UID", change: func(node *corev1.Node) { node.UID = "replacement" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			nodes.nodes[fifth.Name] = fifth.DeepCopy()
			test.change(nodes.nodes[fifth.Name])
			if err := check(); err == nil || !strings.Contains(err.Error(), fifth.Name) {
				t.Fatalf("recovery must report fifth worker failure, got %v", err)
			}
		})
	}
	nodes.nodes[fifth.Name] = fifth
	target.Status.Conditions[1].Status = corev1.ConditionTrue
	if err := fixture.checkWorkerRecoveryInAPI(t.Context(), corev1.ConditionTrue); err != nil {
		t.Fatalf("partial recovery must allow the intentional target storage failure: %v", err)
	}
	target.Spec.Taints = target.Spec.Taints[:1]
	if err := fixture.checkWorkerRecoveryInAPI(t.Context(), corev1.ConditionTrue); err == nil {
		t.Fatal("recovery must reject removal of administrator restrictions")
	}
}

func TestBPNRecoveryComparesCurrentTargetHostAndNodeBoots(t *testing.T) {
	fixture, nodes := bpnUseFakeAPIWithTestLabeledNodes(t)
	fixture.allowAdditionalTargetBoots = true
	fixture.nodes[0].boot = "first-reboot"
	fixture.nodes[0].rebootObservedAt = time.Now()
	fixture.nodes[1].boot = "peer-original"
	target := nodes.nodes[fixture.nodes[0].initial.Name]
	peer := nodes.nodes[fixture.nodes[1].initial.Name]
	target.Status.NodeInfo.BootID = "second-reboot"
	peer.Status.NodeInfo.BootID = "peer-original"
	for _, test := range []struct {
		name  string
		index int
		boot  string
		valid bool
	}{
		{name: "second target reboot", boot: "second-reboot", valid: true},
		{name: "stale target host", boot: "first-reboot"},
		{name: "unreported target reboot", boot: "third-reboot"},
		{name: "missing target host boot"},
		{name: "unchanged peer", index: 1, boot: "peer-original", valid: true},
		{name: "peer reboot", index: 1, boot: "peer-reboot"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := fixture.checkCurrentHostBoot(t.Context(), test.index, test.boot)
			if (err == nil) != test.valid {
				t.Fatalf("current host comparison returned %v, expected valid=%t", err, test.valid)
			}
		})
	}
	fixture.nodes[0].rebootObservedAt = time.Time{}
	if err := fixture.checkCurrentHostBoot(t.Context(), 0, "second-reboot"); err == nil {
		t.Fatal("the target cannot change its expected boot before the first verified reboot")
	}
}

func TestBPNRecoveryRejectsAPISuccessAfterDeadline(t *testing.T) {
	node := bpnNewReadyLinuxWorker("worker-a")
	node.Status.NodeInfo.BootID = "expected"
	node.Status.Conditions = append(node.Status.Conditions,
		corev1.NodeCondition{Type: sbrparams.SBRStorageUnhealthyCondition, Status: corev1.ConditionFalse})
	fixture := &bpnFixture{nodes: []*bpnNode{{initial: node.DeepCopy(), boot: "expected"}}}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	deadline, _ := ctx.Deadline()
	nodes := bpnCleanupNodes{get: func(call context.Context) (*corev1.Node, error) {
		if observed, _ := call.Deadline(); !observed.Equal(deadline) {
			t.Errorf("node call deadline = %s, want %s", observed, deadline)
		}
		<-call.Done()

		return node.DeepCopy(), nil
	}}
	originalClient := APIClient
	APIClient = &clients.Settings{CoreV1Interface: bpnCleanupCore{nodes: nodes}}
	t.Cleanup(func() { APIClient = originalClient })
	if err := fixture.checkWorkerRecoveryWithinPoll(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("recovery accepted late API success: %v", err)
	}
}

func TestBPNPartialRecoveryAcceptsRunningTargetAgentWithUnhealthyStorage(t *testing.T) {
	agent := bpnNewReadyOperandPod(sbrparams.AgentContainerName)
	agent.Status.Conditions[0].Status = corev1.ConditionFalse
	agent.Status.ContainerStatuses[0].Ready = false
	running := map[string]bool{
		agent.Status.ContainerStatuses[0].ContainerID[len("cri-o://"):]: true,
	}
	pods := []corev1.Pod{agent}
	if err := bpnCheckNodeOperands(pods, "owned", "worker-4", running, true); err != nil {
		t.Fatalf("running target agent must pass partial recovery: %v", err)
	}
	if err := bpnCheckNodeOperands(pods, "owned", "worker-4", running, false); err == nil {
		t.Fatal("unready target agent must fail full recovery")
	}
	for _, id := range []string{"cri-o://prior-agent", ""} {
		pods[0].Status.ContainerStatuses[0].ContainerID = id
		if err := bpnCheckNodeOperands(pods, "owned", "worker-4", running, true); err == nil {
			t.Fatalf("partial recovery accepted a target agent with ID %q", id)
		}
	}
}

func TestBPNRecoveryRequiresNoCurrentRequestsOnSelectedWorkers(t *testing.T) {
	request := bpnNewPendingSBR()
	request.SetName("worker-4")
	request.SetNamespace("another-namespace")
	unselected := bpnNewPendingSBR()
	unselected.SetName("unselected-worker")
	resource := request.GroupVersionKind().GroupVersion().WithResource("storagebasedremediations")
	api := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{resource: "StorageBasedRemediationList"}, request, unselected)
	originalClient := APIClient
	APIClient = &clients.Settings{Interface: api}
	t.Cleanup(func() { APIClient = originalClient })
	fixture := &bpnFixture{}
	for index := range 5 {
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("worker-%d", index)}}
		fixture.nodes = append(fixture.nodes, &bpnNode{initial: node})
	}
	err := fixture.checkNoCurrentWorkerRequests(t.Context())
	if err == nil || !strings.Contains(err.Error(), request.GetName()) {
		t.Fatalf("recovery must report the remaining request on the fifth worker: %v", err)
	}
	if err := api.Resource(resource).Namespace(request.GetNamespace()).Delete(t.Context(),
		request.GetName(), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.checkNoCurrentWorkerRequests(t.Context()); err != nil {
		t.Fatalf("request for an unselected worker must not block recovery: %v", err)
	}
}

// bpnNewCleanupNHC returns the NHC as it looks while the remediation request
// exists: the status records the remediation and the phase is Remediating.
func bpnNewCleanupNHC(request *unstructured.Unstructured) *unstructured.Unstructured {
	nhc := buildNHC("owned")
	nhc.SetUID(types.UID("owned"))
	_ = unstructured.SetNestedSlice(nhc.Object, []interface{}{
		map[string]interface{}{
			"name": request.GetName(),
			"remediations": []interface{}{
				map[string]interface{}{
					"resource": map[string]interface{}{
						"kind": request.GetKind(), "name": request.GetName(),
						"namespace": request.GetNamespace(), "uid": string(request.GetUID()),
					},
					"started": "2026-12-23T06:00:13Z",
				},
			},
		},
	}, "status", "unhealthyNodes")
	_ = unstructured.SetNestedField(nhc.Object, "Remediating", "status", "phase")

	return nhc
}

// bpnPauseCleanupNHC returns the NHC as the forced release leaves it: the test
// pause request is set and the phase is Paused.
func bpnPauseCleanupNHC(nhc *unstructured.Unstructured) *unstructured.Unstructured {
	_ = unstructured.SetNestedStringSlice(nhc.Object, []string{bpnNHCPauseRequest}, "spec", "pauseRequests")
	_ = unstructured.SetNestedField(nhc.Object, "Paused", "status", "phase")

	return nhc
}

// bpnModelNHCPhase sets the NHC status phase the way the NHC controller derives it.
func bpnModelNHCPhase(nhc *unstructured.Unstructured) {
	phase := "Enabled"
	pauseRequests, _, _ := unstructured.NestedStringSlice(nhc.Object, "spec", "pauseRequests")
	if len(pauseRequests) > 0 {
		phase = "Paused"
	} else if bpnNHCRecordsRemediation(nhc) {
		phase = "Remediating"
	}
	_ = unstructured.SetNestedField(nhc.Object, phase, "status", "phase")
}

// bpnModelNHCClearsRecordedRemediation removes the unhealthy Node entries that
// record a remediation, the way the NHC controller does for a healthy Node.
func bpnModelNHCClearsRecordedRemediation(nhc *unstructured.Unstructured) {
	nodes, found, err := unstructured.NestedSlice(nhc.Object, "status", "unhealthyNodes")
	if err != nil || !found {
		return
	}
	remaining := make([]interface{}, 0, len(nodes))
	for _, entry := range nodes {
		if node, isMap := entry.(map[string]interface{}); isMap {
			remediations, _, remErr := unstructured.NestedSlice(node, "remediations")
			if remErr == nil && len(remediations) > 0 {
				continue
			}
		}
		remaining = append(remaining, entry)
	}
	if len(remaining) == len(nodes) {
		return
	}
	if len(remaining) == 0 {
		unstructured.RemoveNestedField(nhc.Object, "status", "unhealthyNodes")

		return
	}
	_ = unstructured.SetNestedSlice(nhc.Object, remaining, "status", "unhealthyNodes")
}

// bpnRestrictedNodeUID is the UID of the Node that carries the SBR restrictions
// in the modeled cluster.
const bpnRestrictedNodeUID = "node-a"

// bpnReleaseCluster models the cluster state that the cleanup release path acts
// on: one Node that carries the SBR restrictions, the NHC that recorded the
// remediation, and the remediation request itself.
type bpnReleaseCluster struct {
	mu                           sync.Mutex
	node, nodeBaseline           *corev1.Node
	request, nhc                 *unstructured.Unstructured
	requestGetsBeforeNHCDeletion int
	requestDeleteErr             error
	nhcReconcileDue              bool
	deletions                    []string
}

func bpnNewReleaseCluster(nhc, request *unstructured.Unstructured) *bpnReleaseCluster {
	baseline := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-a", UID: bpnRestrictedNodeUID}}
	current := baseline.DeepCopy()
	current.Spec.Unschedulable = true
	current.Spec.Taints = []corev1.Taint{
		{Key: "node.kubernetes.io/out-of-service", Value: "nodeshutdown", Effect: corev1.TaintEffectNoExecute},
	}

	return &bpnReleaseCluster{node: current, nodeBaseline: baseline, nhc: nhc, request: request}
}

func (cluster *bpnReleaseCluster) releaseNodeRestrictions() {
	cluster.node.Spec.Unschedulable = cluster.nodeBaseline.Spec.Unschedulable
	cluster.node.Spec.Taints = cluster.nodeBaseline.Spec.Taints
}

// releaseRequestRestrictions models the release rule of the SBR operator. The
// operator mutates a Node only when the request saved that Node's UID. A request
// without a saved Node UID releases nothing, even when its deletion succeeds.
func (cluster *bpnReleaseCluster) releaseRequestRestrictions(request *unstructured.Unstructured) {
	nodeUID, _, _ := unstructured.NestedString(request.Object, "status", "nodeUID")
	if types.UID(nodeUID) != cluster.nodeBaseline.UID {
		return
	}
	cluster.releaseNodeRestrictions()
}

// bpnNewBoundSBR returns a remediation request the way the operator stores it
// while it holds the restrictions: the request carries the SBR finalizer and the
// UID of the Node it is bound to.
func bpnNewBoundSBR(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	request := bpnNewPendingSBR()
	if err := unstructured.SetNestedField(request.Object, bpnRestrictedNodeUID, "status", "nodeUID"); err != nil {
		t.Fatal(err)
	}
	request.SetFinalizers([]string{sbrparams.SBRRemediationFinalizer})

	return request
}

// bpnHasSBRFinalizer reports whether the request carries the finalizer of the SBR
// operator. The finalizer holds a deleting request until the operator releases
// the restrictions and removes it.
func bpnHasSBRFinalizer(request *unstructured.Unstructured) bool {
	for _, finalizer := range request.GetFinalizers() {
		if finalizer == sbrparams.SBRRemediationFinalizer {
			return true
		}
	}

	return false
}

// bpnReleaseStateClient serves the NHC and the remediation request from the
// modeled cluster state. It applies the NHC admission rule: deletion is rejected
// while the NHC status records a remediation. Deletion of the request releases
// the Node restrictions, the way the SBR operator releases them.
type bpnReleaseStateClient struct {
	client.Client
	cluster *bpnReleaseCluster
}

func (stateClient *bpnReleaseStateClient) serve(object client.Object, stored *unstructured.Unstructured,
	resource, name string,
) error {
	if stored == nil {
		return apierrors.NewNotFound(schema.GroupResource{Resource: resource}, name)
	}
	target, ok := object.(*unstructured.Unstructured)
	if !ok {
		return fmt.Errorf("unexpected object type %T", object)
	}
	stored.DeepCopyInto(target)

	return nil
}

func (stateClient *bpnReleaseStateClient) Get(ctx context.Context, key client.ObjectKey,
	object client.Object, options ...client.GetOption,
) error {
	cluster := stateClient.cluster
	cluster.mu.Lock()
	defer cluster.mu.Unlock()
	switch object.GetObjectKind().GroupVersionKind().Kind {
	case "NodeHealthCheck":
		if cluster.nhc != nil && cluster.nhcReconcileDue {
			pauseRequests, _, _ := unstructured.NestedStringSlice(cluster.nhc.Object, "spec", "pauseRequests")
			if len(pauseRequests) == 0 && cluster.request == nil {
				// The controller cleared the record on the reconcile that followed
				// the denied deletion, because no request remained.
				bpnModelNHCClearsRecordedRemediation(cluster.nhc)
				bpnModelNHCPhase(cluster.nhc)
				cluster.nhcReconcileDue = false
			}
		}

		return stateClient.serve(object, cluster.nhc, "nodehealthchecks", key.Name)
	case "StorageBasedRemediation":
		if cluster.request != nil && cluster.request.GetDeletionTimestamp() != nil {
			// The operator released the restrictions and removed its finalizer on
			// the reconcile that followed the deletion request.
			released := cluster.request
			cluster.request = nil
			cluster.releaseRequestRestrictions(released)

			return apierrors.NewNotFound(schema.GroupResource{Resource: "storagebasedremediations"}, key.Name)
		}

		return stateClient.serve(object, cluster.request, "storagebasedremediations", key.Name)
	}

	return stateClient.Client.Get(ctx, key, object, options...)
}

func (stateClient *bpnReleaseStateClient) Delete(ctx context.Context, object client.Object,
	options ...client.DeleteOption,
) error {
	cluster := stateClient.cluster
	cluster.mu.Lock()
	defer cluster.mu.Unlock()
	kind := object.GetObjectKind().GroupVersionKind().Kind
	cluster.deletions = append(cluster.deletions, kind)
	switch kind {
	case "NodeHealthCheck":
		if cluster.nhc == nil {
			return apierrors.NewNotFound(schema.GroupResource{Resource: "nodehealthchecks"}, object.GetName())
		}
		if bpnNHCRecordsRemediation(cluster.nhc) {
			// The denial persists until a later reconcile clears the record.
			cluster.nhcReconcileDue = true

			return apierrors.NewForbidden(schema.GroupResource{Resource: "nodehealthchecks"},
				object.GetName(), fmt.Errorf("deletion prohibited due to running remediation"))
		}
		cluster.nhc = nil

		return nil
	case "StorageBasedRemediation":
		if cluster.requestDeleteErr != nil {
			return cluster.requestDeleteErr
		}
		if cluster.request == nil {
			return apierrors.NewNotFound(schema.GroupResource{Resource: "storagebasedremediations"}, object.GetName())
		}
		if cluster.request.GetDeletionTimestamp() != nil {
			return nil
		}
		if !bpnHasSBRFinalizer(cluster.request) {
			// A request without the finalizer goes away at once. The release rule
			// still decides the Node mutation.
			released := cluster.request
			cluster.request = nil
			cluster.releaseRequestRestrictions(released)

			return nil
		}
		// The deletion request stays recorded, and the SBR finalizer holds the
		// request until the operator releases the restrictions.
		deletionAt := metav1.Now()
		cluster.request.SetDeletionTimestamp(&deletionAt)

		return nil
	}

	return stateClient.Client.Delete(ctx, object, options...)
}

// bpnNewReleaseDynamicClient models the NHC controller and the request lifecycle
// on the dynamic API. The NHC phase follows its pause requests and its recorded
// remediation. A running NHC clears its record once the request is gone. The
// request disappears after a set number of reads, which models the deletion by
// NHC after its healthy delay.
func bpnNewReleaseDynamicClient(cluster *bpnReleaseCluster) *dynamicfake.FakeDynamicClient {
	nhcResource := schema.GroupVersionResource{
		Group: sbrparams.NHCAPIGroup, Version: sbrparams.NHCAPIVersion, Resource: "nodehealthchecks",
	}
	sbrResource := schema.GroupVersionResource{
		Group: sbrparams.CRDGroup, Version: sbrparams.CRDVersion, Resource: "storagebasedremediations",
	}
	listKinds := map[schema.GroupVersionResource]string{
		nhcResource: "NodeHealthCheckList", sbrResource: "StorageBasedRemediationList",
	}
	api := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	api.PrependReactor("get", "nodehealthchecks", func(action k8stesting.Action) (bool, runtime.Object, error) {
		cluster.mu.Lock()
		defer cluster.mu.Unlock()
		get, ok := action.(k8stesting.GetAction)
		if !ok {
			return true, nil, fmt.Errorf("unexpected NHC action type %T", action)
		}
		if cluster.nhc == nil {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "nodehealthchecks"}, get.GetName())
		}
		current := cluster.nhc.DeepCopy()
		pauseRequests, _, _ := unstructured.NestedStringSlice(current.Object, "spec", "pauseRequests")
		if len(pauseRequests) == 0 && cluster.request == nil {
			bpnModelNHCClearsRecordedRemediation(current)
			bpnModelNHCPhase(current)
			cluster.nhc = current.DeepCopy()
		}

		return true, current, nil
	})
	api.PrependReactor("update", "nodehealthchecks", func(action k8stesting.Action) (bool, runtime.Object, error) {
		cluster.mu.Lock()
		defer cluster.mu.Unlock()
		update, ok := action.(k8stesting.UpdateAction)
		if !ok {
			return true, nil, fmt.Errorf("unexpected NHC action type %T", action)
		}
		object, ok := update.GetObject().(*unstructured.Unstructured)
		if !ok {
			return true, nil, fmt.Errorf("unexpected NHC object type %T", update.GetObject())
		}
		cluster.nhc = object.DeepCopy()
		bpnModelNHCPhase(cluster.nhc)

		return true, cluster.nhc.DeepCopy(), nil
	})
	api.PrependReactor("get", "storagebasedremediations", func(action k8stesting.Action) (bool, runtime.Object, error) {
		cluster.mu.Lock()
		defer cluster.mu.Unlock()
		get, ok := action.(k8stesting.GetAction)
		if !ok {
			return true, nil, fmt.Errorf("unexpected request action type %T", action)
		}
		if cluster.request == nil {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "storagebasedremediations"},
				get.GetName())
		}
		if cluster.request.GetDeletionTimestamp() != nil {
			// The operator released the restrictions and removed its finalizer on
			// the reconcile that followed the deletion request.
			released := cluster.request
			cluster.request = nil
			cluster.releaseRequestRestrictions(released)

			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "storagebasedremediations"},
				get.GetName())
		}
		if cluster.requestGetsBeforeNHCDeletion > 0 {
			cluster.requestGetsBeforeNHCDeletion--

			return true, cluster.request.DeepCopy(), nil
		}
		// NHC issued the deletion.
		if !bpnHasSBRFinalizer(cluster.request) {
			released := cluster.request
			cluster.request = nil
			cluster.releaseRequestRestrictions(released)

			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "storagebasedremediations"},
				get.GetName())
		}
		// The SBR finalizer holds the request until the operator releases the
		// restrictions.
		deletionAt := metav1.Now()
		cluster.request.SetDeletionTimestamp(&deletionAt)

		return true, cluster.request.DeepCopy(), nil
	})

	return api
}

func bpnUseReleaseAPI(t *testing.T, cluster *bpnReleaseCluster, template, config *unstructured.Unstructured) {
	t.Helper()
	builder := clientfake.NewClientBuilder()
	for _, object := range []*unstructured.Unstructured{template, config} {
		if object != nil {
			builder = builder.WithObjects(object.DeepCopy())
		}
	}
	api := bpnNewReleaseDynamicClient(cluster)
	originalClient := APIClient
	APIClient = &clients.Settings{
		Client: &bpnReleaseStateClient{Client: builder.Build(), cluster: cluster}, Interface: api,
		CoreV1Interface: bpnCleanupCore{nodes: bpnCleanupNodes{get: func(context.Context) (*corev1.Node, error) {
			cluster.mu.Lock()
			defer cluster.mu.Unlock()

			return cluster.node.DeepCopy(), nil
		}}},
	}
	t.Cleanup(func() { APIClient = originalClient })
}

func bpnNewReleaseFixture(t *testing.T, cluster *bpnReleaseCluster, nhc, request *unstructured.Unstructured,
) *bpnFixture {
	t.Helper()

	return &bpnFixture{
		ctx: t.Context(), prepared: true, nhc: nhc,
		nhcRequests:     map[types.UID]bool{request.GetUID(): true},
		requests:        []*unstructured.Unstructured{request},
		nodes:           []*bpnNode{{initial: cluster.nodeBaseline.DeepCopy()}},
		nhcHealthyDelay: sbrparams.BPNNHCHealthyDelay,
	}
}

func bpnCollectReleaseFailures(fixture *bpnFixture, storageRestored bool) (bool, []string) {
	var failures []string
	released := fixture.releaseCleanupRequests(func(label string, operation func() error) {
		if err := operation(); err != nil {
			failures = append(failures, label+": "+err.Error())
		}
	}, storageRestored)

	return released, failures
}

func TestBPNNHCOwnsActiveRequest(t *testing.T) {
	request := bpnNewPendingSBR()
	paused := bpnPauseCleanupNHC(bpnNewCleanupNHC(request))
	fixture := &bpnFixture{
		nhc: bpnNewCleanupNHC(request), nhcRequests: map[types.UID]bool{request.GetUID(): true},
	}
	if !fixture.nhcOwnsActiveRequest(request) {
		t.Fatal("an unpaused NHC that owns the request must allow the natural release")
	}
	fixture.nhc = paused
	if fixture.nhcOwnsActiveRequest(request) {
		t.Fatal("a paused NHC must not allow the natural release")
	}
	fixture.nhc = nil
	if fixture.nhcOwnsActiveRequest(request) {
		t.Fatal("a missing NHC must not allow the natural release")
	}
	delete(fixture.nhcRequests, request.GetUID())
	fixture.nhc = bpnNewCleanupNHC(request)
	if fixture.nhcOwnsActiveRequest(request) {
		t.Fatal("a request the NHC does not own must not allow the natural release")
	}
}

func TestBPNReleaseForcesNHCOwnedRequestWhenStorageLags(t *testing.T) {
	request := bpnNewBoundSBR(t)
	nhc := bpnNewCleanupNHC(request)
	cluster := bpnNewReleaseCluster(nhc, request)
	bpnUseReleaseAPI(t, cluster, nil, nil)
	fixture := bpnNewReleaseFixture(t, cluster, nhc, request)
	released, failures := bpnCollectReleaseFailures(fixture, false)
	if !released || len(failures) > 0 {
		t.Fatalf("the forced release must succeed: released=%t failures=%v", released, failures)
	}
	pauseRequests, _, err := unstructured.NestedStringSlice(fixture.nhc.Object, "spec", "pauseRequests")
	if err != nil || len(pauseRequests) != 1 || pauseRequests[0] != bpnNHCPauseRequest {
		t.Fatalf("the forced release must pause NHC, got %v (%v)", pauseRequests, err)
	}
	cluster.mu.Lock()
	stillRestricted := cluster.node.Spec.Unschedulable || len(cluster.node.Spec.Taints) > 0
	requestGone := cluster.request == nil
	nhcRecordsRemediation := bpnNHCRecordsRemediation(cluster.nhc)
	cluster.mu.Unlock()
	if stillRestricted || !requestGone {
		t.Fatalf("the forced release must remove the request and the restrictions: "+
			"stillRestricted=%t requestGone=%t", stillRestricted, requestGone)
	}
	if !nhcRecordsRemediation {
		t.Fatal("a paused NHC must keep its recorded remediation")
	}
	if _, complete := fixture.released[request.GetUID()]; !complete {
		t.Fatal("the forced release must delete the request")
	}
}

func TestBPNReleaseKeepsNaturalDeletionWhenStorageRestored(t *testing.T) {
	request := bpnNewBoundSBR(t)
	nhc := bpnNewCleanupNHC(request)
	cluster := bpnNewReleaseCluster(nhc, request)
	cluster.requestGetsBeforeNHCDeletion = 1
	bpnUseReleaseAPI(t, cluster, nil, nil)
	fixture := bpnNewReleaseFixture(t, cluster, nhc, request)
	released, failures := bpnCollectReleaseFailures(fixture, true)
	if !released || len(failures) > 0 {
		t.Fatalf("the natural release must succeed: released=%t failures=%v", released, failures)
	}
	pauseRequests, _, err := unstructured.NestedStringSlice(fixture.nhc.Object, "spec", "pauseRequests")
	if err != nil || len(pauseRequests) > 0 {
		t.Fatalf("the natural release must not pause NHC, got %v (%v)", pauseRequests, err)
	}
	cluster.mu.Lock()
	stillRestricted := cluster.node.Spec.Unschedulable || len(cluster.node.Spec.Taints) > 0
	requestGone := cluster.request == nil
	cluster.mu.Unlock()
	if stillRestricted || !requestGone {
		t.Fatalf("the natural release must remove the request and the restrictions: "+
			"stillRestricted=%t requestGone=%t", stillRestricted, requestGone)
	}
	if _, complete := fixture.released[request.GetUID()]; !complete {
		t.Fatal("the natural release must record the deleted request")
	}
}

func TestBPNForcedReleaseRecoversNaturalDeletionFailure(t *testing.T) {
	request := bpnNewBoundSBR(t)
	nhc := bpnNewCleanupNHC(request)
	cluster := bpnNewReleaseCluster(nhc, request)
	// NHC does not delete the request within the cleanup budget.
	cluster.requestGetsBeforeNHCDeletion = 1000
	bpnUseReleaseAPI(t, cluster, nil, nil)
	fixture := bpnNewReleaseFixture(t, cluster, nhc, request)
	// The natural wait budget is the healthy delay plus the release budget.
	// Shrink that budget below one poll interval, so the wait fails on its
	// deadline at once. The request stays live and bound to worker-a.
	fixture.nhcHealthyDelay = 100*time.Millisecond - sbrparams.BPNRelease
	released, failures := bpnCollectReleaseFailures(fixture, true)
	if !released {
		t.Fatalf("the forced release must recover the natural deletion failure: failures=%v", failures)
	}
	if len(failures) != 1 || !strings.Contains(failures[0], "normal CR deletion") {
		t.Fatalf("the first release error must stay in the diagnostics: %v", failures)
	}
	cluster.mu.Lock()
	requestGone := cluster.request == nil
	stillRestricted := cluster.node.Spec.Unschedulable || len(cluster.node.Spec.Taints) > 0
	cluster.mu.Unlock()
	if !requestGone || stillRestricted {
		t.Fatalf("the recovered release must remove the live request and the restrictions: "+
			"requestGone=%t stillRestricted=%t", requestGone, stillRestricted)
	}
}

func TestBPNReleaseDeletesForeignRequestWithoutForcing(t *testing.T) {
	request := bpnNewBoundSBR(t)
	nhc := bpnNewCleanupNHC(request)
	cluster := bpnNewReleaseCluster(nhc, request)
	bpnUseReleaseAPI(t, cluster, nil, nil)
	fixture := bpnNewReleaseFixture(t, cluster, nhc, request)
	delete(fixture.nhcRequests, request.GetUID())
	released, failures := bpnCollectReleaseFailures(fixture, false)
	if !released || len(failures) > 0 {
		t.Fatalf("a present request without an NHC owner must release directly: "+
			"released=%t failures=%v", released, failures)
	}
	pauseRequests, _, err := unstructured.NestedStringSlice(fixture.nhc.Object, "spec", "pauseRequests")
	if err != nil || len(pauseRequests) > 0 {
		t.Fatalf("a request without an NHC owner must not pause NHC, got %v (%v)", pauseRequests, err)
	}
	cluster.mu.Lock()
	requestGone := cluster.request == nil
	stillRestricted := cluster.node.Spec.Unschedulable || len(cluster.node.Spec.Taints) > 0
	cluster.mu.Unlock()
	if !requestGone || stillRestricted {
		t.Fatalf("the direct deletion must remove the present request and the restrictions: "+
			"requestGone=%t stillRestricted=%t", requestGone, stillRestricted)
	}
}

func TestBPNReleasePreservesRestrictionsForUnboundRequest(t *testing.T) {
	// The request saved no Node UID and carries no finalizer. The operator can
	// delete it, but it mutates no Node, so the restrictions stay.
	request := bpnNewPendingSBR()
	nhc := bpnNewCleanupNHC(request)
	cluster := bpnNewReleaseCluster(nhc, request)
	bpnUseReleaseAPI(t, cluster, nil, nil)
	fixture := bpnNewReleaseFixture(t, cluster, nhc, request)
	ctx, cancel := context.WithTimeout(t.Context(), sbrparams.BPNRelease)
	defer cancel()
	if err := fixture.deleteSBRByUIDAndWait(ctx, request); err != nil {
		t.Fatal(err)
	}
	cluster.mu.Lock()
	requestGone := cluster.request == nil
	stillRestricted := cluster.node.Spec.Unschedulable || len(cluster.node.Spec.Taints) > 0
	cluster.mu.Unlock()
	if !requestGone {
		t.Fatal("the deletion must remove the request")
	}
	if !stillRestricted {
		t.Fatal("a request without a saved Node UID must preserve the restrictions")
	}
}

func TestBPNForcedReleaseReportsDeletionFailure(t *testing.T) {
	request := bpnNewBoundSBR(t)
	nhc := bpnNewCleanupNHC(request)
	cluster := bpnNewReleaseCluster(nhc, request)
	cluster.requestDeleteErr = apierrors.NewForbidden(schema.GroupResource{Resource: "storagebasedremediations"},
		request.GetName(), fmt.Errorf("denied"))
	bpnUseReleaseAPI(t, cluster, nil, nil)
	fixture := bpnNewReleaseFixture(t, cluster, nhc, request)
	err := fixture.forceRemoveCleanupRequest(request)
	if err == nil || !strings.Contains(err.Error(), string(request.GetUID())) {
		t.Fatalf("a failed forced deletion must report the request: %v", err)
	}
	pauseRequests, _, pauseErr := unstructured.NestedStringSlice(fixture.nhc.Object, "spec", "pauseRequests")
	if pauseErr != nil || len(pauseRequests) != 1 || pauseRequests[0] != bpnNHCPauseRequest {
		t.Fatalf("a failed forced deletion must still pause NHC, got %v (%v)", pauseRequests, pauseErr)
	}
	cluster.mu.Lock()
	requestKept := cluster.request != nil
	stillRestricted := cluster.node.Spec.Unschedulable || len(cluster.node.Spec.Taints) > 0
	cluster.mu.Unlock()
	if !requestKept || !stillRestricted {
		t.Fatalf("a failed deletion must keep the request and the restrictions: "+
			"requestKept=%t stillRestricted=%t", requestKept, stillRestricted)
	}
}

func TestBPNResumeLetsNHCClearItsRecordedRemediation(t *testing.T) {
	request := bpnNewBoundSBR(t)
	nhc := bpnPauseCleanupNHC(bpnNewCleanupNHC(request))
	cluster := bpnNewReleaseCluster(nhc, nil)
	bpnUseReleaseAPI(t, cluster, nil, nil)
	fixture := bpnNewReleaseFixture(t, cluster, nhc, request)
	if !fixture.nhcPaused() {
		t.Fatal("the NHC must carry the pause request before the resume")
	}
	if err := fixture.resumeCleanupNHC(); err != nil {
		t.Fatal(err)
	}
	pauseRequests, _, err := unstructured.NestedStringSlice(fixture.nhc.Object, "spec", "pauseRequests")
	if err != nil || len(pauseRequests) > 0 {
		t.Fatalf("the resume must remove the pause request, got %v (%v)", pauseRequests, err)
	}
	phase, _, err := unstructured.NestedString(fixture.nhc.Object, "status", "phase")
	if err != nil || phase != "Enabled" {
		t.Fatalf("the resumed NHC must reach the Enabled phase, got %v (%v)", phase, err)
	}
	cluster.mu.Lock()
	recordsRemediation := bpnNHCRecordsRemediation(cluster.nhc)
	cluster.mu.Unlock()
	if recordsRemediation {
		t.Fatal("the resumed NHC must clear its recorded remediation")
	}
}

func TestBPNActiveNHCClearsItsRecordBeforeRemoval(t *testing.T) {
	request := bpnNewBoundSBR(t)
	nhc := bpnNewCleanupNHC(request)
	cluster := bpnNewReleaseCluster(nhc, nil)
	bpnUseReleaseAPI(t, cluster, nil, nil)
	fixture := bpnNewReleaseFixture(t, cluster, nhc, request)
	var failures []string
	if !fixture.nhcReadyForRemoval(func(label string, operation func() error) {
		if err := operation(); err != nil {
			failures = append(failures, label+": "+err.Error())
		}
	}) {
		t.Fatalf("an active NHC must clear its recorded remediation before the removal: %v", failures)
	}
	if len(failures) > 0 {
		t.Fatalf("the record wait of an active NHC must succeed: %v", failures)
	}
	if bpnNHCRecordsRemediation(fixture.nhc) {
		t.Fatal("the record wait must observe the cleared record")
	}
}

func TestBPNResumeReportsAnExternalPauseRequest(t *testing.T) {
	request := bpnNewBoundSBR(t)
	nhc := bpnPauseCleanupNHC(bpnNewCleanupNHC(request))
	if err := unstructured.SetNestedStringSlice(nhc.Object, []string{"external-actor"},
		"spec", "pauseRequests"); err != nil {
		t.Fatal(err)
	}
	cluster := bpnNewReleaseCluster(nhc, nil)
	bpnUseReleaseAPI(t, cluster, nil, nil)
	fixture := bpnNewReleaseFixture(t, cluster, nhc, request)
	var failures []string
	if fixture.nhcReadyForRemoval(func(label string, operation func() error) {
		if err := operation(); err != nil {
			failures = append(failures, label+": "+err.Error())
		}
	}) {
		t.Fatal("a foreign pause request must stop the fixture removal")
	}
	if len(failures) != 1 || !strings.Contains(failures[0], "external pause request") {
		t.Fatalf("the resume must report the external pause request: %v", failures)
	}
}
