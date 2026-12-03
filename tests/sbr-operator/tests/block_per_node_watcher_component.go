//go:build bpnwatcher

package tests

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/medik8s/system-tests/tests/internal/helpers"
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/medik8s/system-tests/tests/internal/medik8sinittools"
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrutils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

const (
	bpnWatcherRunLabel        = "sbr-watchtest.medik8s.io/run"
	bpnWatcherProducerAccount = "sbr-watchtest-producer"
)

const bpnWatcherProducerImage = "SBR_WATCHER_TEST_PRODUCER_IMAGE"

var _ = Describe("SBR BlockPerNode watcher component", Serial,
	Label(labels.OperatorSBR, labels.TierResiliency, labels.TierPreview, labels.ComponentController,
		labels.FeatureBlockPerNode, labels.BPNWatcher, labels.StabilityCandidate,
		labels.DisruptionNonDestructive, labels.PlatformAny, labels.FrequencyWeekly), func() {
		It(
			"Watcher expiry and recovery on one probe",
			reportxml.ID("RHWA-2092-WATCHER-EXPIRY-RECOVERY"),
			FlakeAttempts(1),
			func() {
				image := os.Getenv(bpnWatcherProducerImage)
				if !bpnWatcherImageDigest(image) {
					Skip(
						"BLOCKED: set " + bpnWatcherProducerImage + " to a cluster-pullable image@sha256:<64 hex digits>",
					)
				}
				fixture := &bpnWatcherComponent{image: image, fixture: &bpnFixture{
					ctx: context.Background(), caseID: "RHWA-2092-WATCHER-EXPIRY-RECOVERY",
					name: "sbr-watch-" + strings.ToLower(rand.Text()[:10]),
				}}
				DeferCleanup(fixture.cleanup)

				By("Check the isolated target, host access, storage class, and remediation policies.")
				fixture.prepare()

				By("Start external recorders. Create the configuration and controlled producer.")
				fixture.create()

				By("Check the current remote watcher and register the controlled writer.")
				fixture.bindAndRegister()
				fixture.fixture.skipOrFailOnPrerequisiteError(fixture.checkLivePolicies(),
					"existing remediation policies must exclude the target with its current fixture labels")

				By("Start probe submissions. Require a new False/HeartbeatProgressObserved event.")
				startedAt := time.Now()
				Expect(fixture.command(fixture.fixture.ctx, "start")).To(Succeed())
				fixture.waitForState("running")
				baselineEvent := fixture.waitForTransition(corev1.ConditionFalse, "HeartbeatProgressObserved", startedAt)
				baselineAt := baselineEvent.At
				initial, err := fixture.status(fixture.fixture.ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(initial.CompletedSequence).To(BeNumerically(">", 0))
				Expect(fixture.check(fixture.fixture.ctx)).To(Succeed())

				By("Pause probe submissions. Keep the same remote mapping readable through expiry.")
				fixture.pausePossible = true
				pauseDispatched := time.Now()
				Expect(fixture.command(fixture.fixture.ctx, "pause")).To(Succeed())
				paused := fixture.waitForState("paused")
				pauseAcknowledged := time.Now()
				digest, err := fixture.probe.watcher.directDigest(fixture.fixture.ctx)
				Expect(err).NotTo(HaveOccurred(), "The remote watcher mapping must read the stopped writer frame")
				stopped := func() error {
					if err := fixture.check(fixture.fixture.ctx); err != nil {
						return err
					}
					current, err := fixture.status(fixture.fixture.ctx)
					if err != nil {
						return err
					}
					if current.State != "paused" || current.Sequence != paused.Sequence ||
						current.CompletedSequence != paused.CompletedSequence {
						return fmt.Errorf(
							"the producer must remain paused with unchanged submitted and completed sequences",
						)
					}
					currentDigest, err := fixture.probe.watcher.directDigest(fixture.fixture.ctx)
					if err != nil {
						return err
					}
					if currentDigest != digest {
						return fmt.Errorf("the paused 4096-byte frame changed on the original remote mapping")
					}

					return nil
				}
				Consistently(stopped, sbrparams.BPNWatcherExpiry, sbrparams.BPNWatcherPoll).Should(Succeed())
				expiredEvent := fixture.waitForTransitionWhile(corev1.ConditionTrue, "HeartbeatTimeout", pauseAcknowledged,
					pauseDispatched.Add(sbrparams.BPNWatcherChange), stopped,
				)
				expiredAt := expiredEvent.At
				failure, err := fixture.orderForNode(expiredEvent.Object)
				Expect(err).NotTo(HaveOccurred())
				Expect(failure.FailureProducer.BootID).To(Equal(fixture.identity.BootID))
				Expect(failure.FailureProducer.Incarnation).To(Equal(fixture.identity.Incarnation))
				Expect(
					failure.FailureSequence,
				).To(Equal(paused.Sequence), "The failure boundary must identify the stopped submitted frame")
				Expect(stopped()).To(Succeed())

				By("Resume the same producer. Require a new False/Recovered event and fresh completion.")
				Expect(
					fixture.requireCurrentCondition(corev1.ConditionTrue, "HeartbeatTimeout"),
				).To(Succeed(), "The paused producer must retain the expired condition until resume")
				resumedAt := time.Now()
				Expect(fixture.command(fixture.fixture.ctx, "resume")).To(Succeed())
				fixture.waitForState("running")
				recoveredEvent := fixture.waitForTransition(corev1.ConditionFalse, "Recovered", resumedAt)
				recoveredAt := recoveredEvent.At
				recoveryOrder, err := fixture.orderForNode(recoveredEvent.Object)
				Expect(err).NotTo(HaveOccurred())
				Expect(recoveryOrder.FailureProducer).To(Equal(failure.FailureProducer))
				Expect(recoveryOrder.CompletedSequence).To(BeNumerically(">", failure.FailureSequence),
					"The recovery Node event must carry fresh completion from the registered writer")
				Expect(bpnComponentRetainedExpiry(fixture.fixture.nodes[0].recorder.Snapshot().Observations,
					fixture.probe.assignment.NodeUID, expiredAt, resumedAt)).To(Succeed(),
					"The target must retain True throughout the paused interval after expiry")
				recovered, err := fixture.status(fixture.fixture.ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(recovered.CompletedSequence).To(BeNumerically(">", failure.FailureSequence))
				Expect(fixture.check(fixture.fixture.ctx)).To(Succeed())
				fixture.fixture.waitForCompleteAPIHistory(startedAt, recoveredAt, false)
				Expect(fixture.fixture.checkNoSBRsOrRestrictionChanges(startedAt)).To(Succeed())
				AddReportEntry("bpn-watcher-component-timing", map[string]interface{}{
					"started": startedAt, "baselineEvent": baselineAt, "pauseDispatch": pauseDispatched,
					"pauseAcknowledged": pauseAcknowledged, "expiredEvent": expiredAt, "resumeDispatch": resumedAt,
					"recoveredEvent": recoveredAt, "pausedStatus": paused, "recoveredStatus": recovered, "slotSHA256": digest,
				})

				By("Delete the producer and configuration normally. Restore only the fixture Node data.")
				Expect(
					fixture.restore(),
				).To(Succeed(), "The component must restore all test resources and baseline Node data")
			},
		)
	})

type bpnWatcherComponent struct {
	fixture        *bpnFixture
	image          string
	storageClass   string
	provisioner    string
	address        string
	port           int32
	volumes        map[string]types.UID
	claims         map[string]types.UID
	daemon         *appsv1.DaemonSet
	account        *corev1.ServiceAccount
	accountCreated bool
	probe          *bpnWatcherProbe
	volume         *corev1.PersistentVolume
	identity       bpnProducerStatus
	group          string
	pausePossible  bool
	restored       bool
}

type bpnProducerStatus struct {
	BootID            string `json:"bootID"`
	Incarnation       string `json:"incarnation"`
	PID               int    `json:"pid"`
	State             string `json:"state"`
	Sequence          uint64 `json:"sequence"`
	CompletedSequence uint64 `json:"completedSequence"`
	Error             string `json:"error"`
}

type bpnComponentOrder struct {
	Writer struct {
		NodeUID     types.UID `json:"nodeUID"`
		ConfigUID   types.UID `json:"configUID"`
		AgentPodUID types.UID `json:"agentPodUID"`
		PVCUID      types.UID `json:"pvcUID"`
		BootID      string    `json:"bootID"`
		Incarnation string    `json:"incarnation"`
	} `json:"writer"`
	FailureProducer struct {
		BootID      string `json:"bootID"`
		Incarnation string `json:"incarnation"`
	} `json:"failureProducer"`
	FailureRevision   string `json:"failureRevision"`
	FailureSequence   uint64 `json:"failureSequence"`
	CompletedSequence uint64 `json:"completedSequence"`
}

func bpnWatcherImageDigest(value string) bool {
	prefix, digest, ok := strings.Cut(value, "@sha256:")

	return ok && prefix != "" && len(digest) == 64 && bpnHex(digest)
}

func (component *bpnWatcherComponent) prepare() {
	test := component.fixture
	if bpnRecoveryFailed {
		Skip("BLOCKED: an earlier case did not restore the cluster")
	}
	test.selectWorkersAndPrepareHostAccess()
	target := test.nodes[0].initial
	if _, exists := target.Labels[bpnWatcherRunLabel]; exists {
		Skip("BLOCKED: target Node already has a watcher test run label")
	}
	for _, key := range bpnComponentAnnotations() {
		if _, exists := target.Annotations[key]; exists {
			Skip("BLOCKED: target Node already has annotation " + key)
		}
	}
	if _, exists := target.Labels[bpnHeartbeatGroup]; exists {
		Skip("BLOCKED: target Node must have no SBR condition or heartbeat group")
	}
	for _, condition := range target.Status.Conditions {
		if string(condition.Type) == sbrparams.SBRStorageUnhealthyCondition {
			Skip("BLOCKED: target Node has an SBR storage condition")
		}
	}
	ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNAPICall)
	defer cancel()
	class, err := sbrutils.DiscoverRBDStorageClass(ctx, APIClient, sbrparams.SBRRBDStorageClass)
	if err != nil {
		Skip(fmt.Sprintf("BLOCKED: dynamic RBD storage: %v", err))
	}
	storageClass, err := APIClient.StorageV1Interface.StorageClasses().Get(ctx, class, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred())
	if storageClass.Provisioner == "" || storageClass.Provisioner == "kubernetes.io/no-provisioner" ||
		storageClass.ReclaimPolicy == nil || *storageClass.ReclaimPolicy != corev1.PersistentVolumeReclaimDelete {
		Skip("BLOCKED: StorageClass must dynamically provision fresh volumes with Delete reclaim policy")
	}
	component.storageClass, component.provisioner = class, storageClass.Provisioner
}

func (component *bpnWatcherComponent) create() {
	test := component.fixture
	test.startNodeSBRAndPodRecorders()
	test.startHostBootIDSampling()
	test.baseline = time.Now()
	Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
		current, err := test.getNode(ctx, 0)
		if err != nil {
			return err
		}
		if current.Labels == nil {
			current.Labels = map[string]string{}
		}
		current.Labels[bpnWatcherRunLabel] = test.name
		_, err = APIClient.CoreV1Interface.Nodes().Update(ctx, current, metav1.UpdateOptions{})

		return err
	})).To(Succeed())
	test.config = buildSBRC(test.name, map[string]interface{}{
		"nodeSelector":            map[string]interface{}{bpnWatcherRunLabel: test.name},
		"sharedStorageVolumeMode": "BlockPerNode", "sharedStorageClass": component.storageClass,
		"sbrTimeoutSeconds": int64(12), "ioTimeout": "1s", "maxConsecutiveFailures": int64(2),
		"watcherGroupSize": int64(1), "bootUnitEnabled": false,
	})
	test.config.SetLabels(map[string]string{bpnWatcherRunLabel: test.name})
	Expect(
		test.callAPIWithNodeIdentityChecks(
			func(ctx context.Context) error { return APIClient.Create(ctx, test.config) },
		),
	).To(Succeed())
	Expect(test.config.GetUID()).NotTo(BeEmpty())
	autoMount := false
	Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
		current, err := APIClient.CoreV1Interface.ServiceAccounts(medik8sparams.OperatorNs).
			Get(ctx, bpnWatcherProducerAccount, metav1.GetOptions{})
		if err == nil {
			if current.Labels[bpnWatcherRunLabel] != "" {
				return bpnPermanentError{fmt.Errorf("the dedicated producer account belongs to an unfinished run")}
			}
			component.account = current

			return nil
		}
		if !apierrors.IsNotFound(err) {
			return err
		}
		component.account = &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
			Name: bpnWatcherProducerAccount, Namespace: medik8sparams.OperatorNs,
			Labels: map[string]string{bpnWatcherRunLabel: test.name},
		}, AutomountServiceAccountToken: &autoMount}
		component.accountCreated = true
		created, err := APIClient.CoreV1Interface.ServiceAccounts(medik8sparams.OperatorNs).
			Create(ctx, component.account, metav1.CreateOptions{})
		if err == nil {
			component.account = created
		}

		return err
	})).To(Succeed(), "The dedicated producer account must be available with existing platform permissions")
	component.daemon = bpnComponentDaemon(test, component.image, component.storageClass, component.account.Name)
	Expect(test.callAPIWithNodeIdentityChecks(func(ctx context.Context) error {
		var err error
		created, err := APIClient.AppsV1Interface.DaemonSets(medik8sparams.OperatorNs).
			Create(ctx, component.daemon, metav1.CreateOptions{})
		if err == nil {
			component.daemon = created
		}

		return err
	})).To(Succeed())
}

func bpnComponentDaemon(test *bpnFixture, image, class, account string) *appsv1.DaemonSet {
	autoMount, privileged, escalation, readOnly := false, false, false, true
	user := int64(0)
	mode := corev1.PersistentVolumeBlock
	labels := map[string]string{
		bpnWatcherRunLabel: test.name,
		bpnConfigUIDLabel:  string(test.config.GetUID()),
		"sbrconfig":        test.name,
	}

	return &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{
		Name: "sbr-agent-" + test.name, Namespace: medik8sparams.OperatorNs, Labels: labels,
	}, Spec: appsv1.DaemonSetSpec{
		Selector:       &metav1.LabelSelector{MatchLabels: map[string]string{bpnWatcherRunLabel: test.name}},
		UpdateStrategy: appsv1.DaemonSetUpdateStrategy{Type: appsv1.OnDeleteDaemonSetStrategyType},
		Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{
			ServiceAccountName: account, AutomountServiceAccountToken: &autoMount,
			NodeSelector: map[string]string{corev1.LabelOSStable: "linux", bpnWatcherRunLabel: test.name},
			Containers: []corev1.Container{{
				Name: sbrparams.AgentContainerName, Image: image, Command: []string{"/producer"}, Args: []string{"serve"},
				Env: []corev1.EnvVar{
					{Name: "SBR_TEST_BOOT_ID", Value: test.nodes[0].boot},
					{Name: "SBR_PROBE_INTERVAL", Value: "2s"},
					{Name: "SBR_IO_TIMEOUT", Value: "1s"},
					{Name: "SBR_MAX_CONSECUTIVE_FAILURES", Value: "2"},
				},
				SecurityContext: &corev1.SecurityContext{
					RunAsUser: &user, RunAsGroup: &user, Privileged: &privileged,
					AllowPrivilegeEscalation: &escalation, ReadOnlyRootFilesystem: &readOnly,
					Capabilities:   &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
					SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
				},
				ReadinessProbe: &corev1.Probe{
					ProbeHandler: corev1.ProbeHandler{
						Exec: &corev1.ExecAction{Command: []string{"/producer", "status"}},
					},
					PeriodSeconds: 2,
				},
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("10m"),
						corev1.ResourceMemory: resource.MustParse("32Mi"),
					},
					Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")},
				},
				VolumeDevices: []corev1.VolumeDevice{{Name: "storage-probe", DevicePath: "/dev/sbr-probe"}},
				VolumeMounts:  []corev1.VolumeMount{{Name: "control", MountPath: "/control"}},
			}}, Volumes: []corev1.Volume{
				{Name: "control", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				{
					Name: "storage-probe",
					VolumeSource: corev1.VolumeSource{
						Ephemeral: &corev1.EphemeralVolumeSource{
							VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
								ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{bpnWatcherRunLabel: test.name}},
								Spec: corev1.PersistentVolumeClaimSpec{
									AccessModes: []corev1.PersistentVolumeAccessMode{
										corev1.ReadWriteMany,
									}, VolumeMode: &mode, StorageClassName: &class,
									Resources: corev1.VolumeResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceStorage: resource.MustParse("1Gi"),
										},
									},
								},
							},
						},
					},
				},
			},
		}},
	}}
}

func (component *bpnWatcherComponent) bindAndRegister() {
	test := component.fixture
	component.probe = test.prepareWatcherProbe()
	Expect(component.probe.writer.pod.Spec.Containers).To(HaveLen(1))
	Expect(component.probe.writer.pod.Spec.Containers[0].Image).To(Equal(component.image))
	ctx, cancel := context.WithTimeout(test.ctx, sbrparams.BPNAPICall)
	defer cancel()
	volume, err := APIClient.CoreV1Interface.PersistentVolumes().
		Get(ctx, component.probe.claim.Spec.VolumeName, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred())
	component.volume = volume
	component.address, component.port = test.watcherAPIEndpoint()
	Expect(
		bpnComponentFreshVolume(component.probe, volume, component.storageClass, component.provisioner),
	).To(Succeed())
	Expect(component.probe.writer.directRead(test.ctx)).To(Succeed())
	Expect(test.checkRemoteWatcherPaths(component.probe)).To(Succeed())
	status, err := component.status(test.ctx)
	Expect(err).NotTo(HaveOccurred())
	Expect(status.State).To(Equal("waiting"))
	Expect(status.BootID).To(Equal(test.nodes[0].boot))
	Expect(status.Incarnation).NotTo(BeEmpty())
	Expect(status.PID).To(BeNumerically(">", 0))
	component.identity = status
	ownerCtx, ownerCancel := context.WithTimeout(test.ctx, sbrparams.BPNAPICall)
	defer ownerCancel()
	ownerNode, err := test.getNode(ownerCtx, 0)
	Expect(err).NotTo(HaveOccurred())
	ownerRecord := ownerNode.Annotations[bpnConfigurationOwnerAnnotation]
	test.waitForAPICheck(sbrparams.BPNFaultReady, "Register only the current controlled writer",
		func(ctx context.Context) error { return component.registerWriter(ctx, status, ownerRecord) })

	images := component.probe.writer.pod.Status.ContainerStatuses
	Expect(images).To(HaveLen(1))
	Expect(images[0].ImageID).NotTo(BeEmpty())
	AddReportEntry(
		"bpn-watcher-producer",
		map[string]interface{}{
			"requestedImage": component.image,
			"imageID":        images[0].ImageID,
			"identity":       status,
			"assignment":     component.probe.assignment,
			"pvUID":          volume.UID,
		},
	)
}

func bpnComponentFreshVolume(probe *bpnWatcherProbe, volume *corev1.PersistentVolume, class, provisioner string) error {
	if volume.UID == "" || volume.CreationTimestamp.Before(&probe.writer.pod.CreationTimestamp) ||
		volume.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimDelete || volume.Spec.CSI == nil ||
		volume.Spec.CSI.VolumeHandle == "" || volume.Annotations["pv.kubernetes.io/provisioned-by"] != provisioner ||
		volume.Spec.StorageClassName != class || probe.claim.Spec.StorageClassName == nil ||
		*probe.claim.Spec.StorageClassName != class ||
		probe.claim.Labels[bpnWatcherRunLabel] != probe.writer.pod.Labels[bpnWatcherRunLabel] ||
		volume.Spec.ClaimRef == nil ||
		volume.Spec.ClaimRef.UID != probe.claim.UID || volume.Spec.ClaimRef.Name != probe.claim.Name ||
		volume.Spec.ClaimRef.Namespace != probe.claim.Namespace {
		return fmt.Errorf(
			"the producer requires a fresh Delete PV bound to its exact run-owned PVC",
		)
	}

	return nil
}

func (component *bpnWatcherComponent) command(ctx context.Context, command string) error {
	_, err := component.producerCommand(ctx, command)

	return err
}

func (component *bpnWatcherComponent) producerCommand(ctx context.Context, command string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, sbrparams.BPNAPICall)
	defer cancel()
	if component.probe == nil {
		return "", fmt.Errorf("the producer identity is unavailable")
	}
	pod, err := APIClient.CoreV1Interface.Pods(component.probe.writer.pod.Namespace).
		Get(ctx, component.probe.writer.pod.Name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	current := bpnProbeDevice{
		pod:        pod,
		container:  component.probe.writer.container,
		devicePath: component.probe.writer.devicePath,
	}
	if !bpnSameProbeBinding(&component.probe.writer, &current) ||
		pod.Labels[bpnWatcherRunLabel] != component.fixture.name {
		return "", fmt.Errorf("the producer Pod or container identity changed")
	}

	return component.probe.writer.host.Run(
		ctx,
		sbrparams.BPNHostCall,
		"sudo crictl exec "+bpnQuote(component.probe.writer.containerID)+" /producer "+bpnQuote(command),
	)
}

func (component *bpnWatcherComponent) status(ctx context.Context) (bpnProducerStatus, error) {
	output, err := component.producerCommand(ctx, "status")
	var status bpnProducerStatus
	if err != nil {
		return status, err
	}
	if err := json.Unmarshal([]byte(output), &status); err != nil {
		return status, err
	}
	if status.Error != "" ||
		(component.identity.Incarnation != "" && (status.BootID != component.identity.BootID ||
			status.Incarnation != component.identity.Incarnation || status.PID != component.identity.PID)) {
		return status, fmt.Errorf("the producer process identity changed or reports an error")
	}

	return status, nil
}

func (component *bpnWatcherComponent) waitForState(state string) bpnProducerStatus {
	var status bpnProducerStatus
	Eventually(func() error {
		var err error
		status, err = component.status(component.fixture.ctx)
		if err != nil {
			return err
		}
		if status.State != state {
			return fmt.Errorf("producer state %s must become %s", status.State, state)
		}

		return nil
	}, sbrparams.BPNWatcherControl, sbrparams.BPNWatcherPoll).Should(Succeed())

	return status
}

func (component *bpnWatcherComponent) orderForNode(node *corev1.Node) (bpnComponentOrder, error) {
	return bpnReadComponentOrder(node, component.probe.assignment, component.identity)
}

func bpnReadComponentOrder(node *corev1.Node, assignment bpnHeartbeatAssignment,
	identity bpnProducerStatus,
) (bpnComponentOrder, error) {
	var order bpnComponentOrder
	err := json.Unmarshal([]byte(node.Annotations[bpnStorageOrderAnnotation]), &order)
	if err == nil && (order.Writer.NodeUID != assignment.NodeUID || node.UID != assignment.NodeUID ||
		order.Writer.ConfigUID != assignment.ConfigUID ||
		order.Writer.AgentPodUID != assignment.AgentPodUID || order.Writer.PVCUID != assignment.PVCUID ||
		order.Writer.BootID != identity.BootID || order.Writer.Incarnation != identity.Incarnation) {
		return order, fmt.Errorf("the storage ordering record identifies another writer")
	}

	return order, err
}

func (component *bpnWatcherComponent) check(ctx context.Context) error {
	test := component.fixture
	if err := test.checkWatcherProbeBindings(ctx, component.probe, true); err != nil {
		return bpnPermanentError{err}
	}
	for _, original := range []*bpnProbeDevice{&component.probe.writer, &component.probe.watcher} {
		current := *original
		if err := current.resolve(ctx); err != nil {
			return err
		}
		if current.disk != original.disk || current.diskSeq != original.diskSeq || current.image != original.image ||
			current.pid != original.pid {
			return bpnPermanentError{fmt.Errorf("the original probe process or kernel RBD mapping changed")}
		}
	}
	for _, device := range []*bpnProbeDevice{&component.probe.writer, &component.probe.watcher} {
		if err := device.probeAPI(ctx, component.address, component.port); err != nil {
			return err
		}
	}
	if _, err := component.status(ctx); err != nil {
		return err
	}
	node, err := test.getNode(ctx, 0)
	if err != nil {
		return err
	}
	if _, err := component.orderForNode(node); err != nil {
		return err
	}
	if err := test.checkRecordedBootIDsUnchanged(test.baseline); err != nil {
		return err
	}

	return test.checkNoSBRsOrRestrictionChanges(test.baseline)
}

func (component *bpnWatcherComponent) waitForTransition(
	status corev1.ConditionStatus,
	reason string,
	from time.Time,
) helpers.RecorderObservation[*corev1.Node] {
	return component.waitForTransitionWhile(
		status,
		reason,
		from,
		from.Add(sbrparams.BPNWatcherChange),
		func() error { return component.check(component.fixture.ctx) },
	)
}

func (component *bpnWatcherComponent) waitForTransitionWhile(
	status corev1.ConditionStatus,
	reason string,
	from, deadline time.Time,
	check func() error,
) helpers.RecorderObservation[*corev1.Node] {
	var observed helpers.RecorderObservation[*corev1.Node]
	Eventually(func() error {
		if err := check(); err != nil {
			return bpnRetryResult(err)
		}
		var err error
		observed, err = bpnWatcherTransitionEvent(
			component.fixture.nodes[0].recorder.Snapshot().Observations,
			component.probe.assignment,
			status,
			reason,
			from,
			deadline,
		)

		return bpnRetryResult(err)
	}, bpnReplayWait(deadline), sbrparams.BPNWatcherPoll).Should(Succeed(),
		"The watcher must publish a new %s/%s event before its original deadline", status, reason)

	return observed
}

func (device *bpnProbeDevice) directDigest(ctx context.Context) (string, error) {
	script := device.diskVariables() + `test "$(cat "$disk/diskseq")" = "$diskseq"
dev="/dev/$(basename "$(readlink -f "$disk")")"
test -b "$dev"
timeout 1 dd if="$dev" bs=4096 count=1 iflag=direct,fullblock status=none | sha256sum`
	output, err := device.host.Run(ctx, sbrparams.BPNHostCall, "sudo bash -euo pipefail -c "+bpnQuote(script))
	if err != nil {
		return "", err
	}
	fields := strings.Fields(output)
	if len(fields) != 2 || len(fields[0]) != 64 || !bpnHex(fields[0]) {
		return "", fmt.Errorf("the remote read must return one SHA256 digest")
	}

	return fields[0], nil
}

func (component *bpnWatcherComponent) requireCurrentCondition(status corev1.ConditionStatus, reason string) error {
	ctx, cancel := context.WithTimeout(component.fixture.ctx, sbrparams.BPNAPICall)
	defer cancel()
	node, err := component.fixture.getNode(ctx, 0)
	if err != nil {
		return err
	}
	for _, condition := range node.Status.Conditions {
		if string(condition.Type) == sbrparams.SBRStorageUnhealthyCondition && condition.Status == status &&
			condition.Reason == reason {
			return nil
		}
	}

	return fmt.Errorf("node %s must retain %s/%s before resume", node.Name, status, reason)
}

func bpnComponentRetainedExpiry(samples []helpers.RecorderObservation[*corev1.Node], nodeUID types.UID,
	from, through time.Time,
) error {
	for _, sample := range samples {
		if sample.Object == nil || sample.UID != nodeUID || sample.At.Before(from) || sample.At.After(through) {
			continue
		}
		if bpnStorageUnhealthyStatus(sample.Object) != corev1.ConditionTrue {
			return bpnPermanentError{fmt.Errorf("the paused target lost its expired storage condition before resume")}
		}
	}

	return nil
}

func (component *bpnWatcherComponent) registerWriter(ctx context.Context, status bpnProducerStatus,
	ownerRecord string,
) error {
	test := component.fixture

	if err := test.checkWatcherProbeBindings(ctx, component.probe, true); err != nil {
		return err
	}
	currentStatus, err := component.status(ctx)
	if err != nil {
		return err
	}
	if currentStatus != component.identity {
		return bpnPermanentError{fmt.Errorf("the waiting producer changed before registration")}
	}
	configs, err := APIClient.Resource(schema.GroupVersionResource{
		Group: sbrparams.CRDGroup, Version: sbrparams.CRDVersion, Resource: "storagebasedremediationconfigs",
	}).
		List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	if len(configs.Items) != 1 || configs.Items[0].GetUID() != test.config.GetUID() {
		return bpnPermanentError{fmt.Errorf("registration requires exactly the current test configuration")}
	}
	node, err := test.getNode(ctx, 0)
	if err != nil {
		return err
	}
	if err := bpnAssignmentMatches(node, component.probe.assignment); err != nil {
		return bpnPermanentError{err}
	}
	if node.Annotations[bpnConfigurationOwnerAnnotation] != ownerRecord {
		return bpnPermanentError{fmt.Errorf("configuration ownership generation changed before registration")}
	}
	owner := map[string]interface{}{}
	if err := json.Unmarshal([]byte(node.Annotations[bpnConfigurationOwnerAnnotation]), &owner); err != nil {
		return err
	}
	if owner["nodeUID"] != string(node.UID) || owner["configUID"] != string(test.config.GetUID()) ||
		owner["phase"] != "Active" ||
		owner["version"] != float64(2) ||
		owner["ownershipGeneration"] == "" {
		return fmt.Errorf("the target requires the active current configuration owner")
	}
	if node.Annotations[bpnStorageOrderAnnotation] != "" {
		return bpnPermanentError{fmt.Errorf("another storage writer is already registered")}
	}
	component.group = node.Annotations[bpnHeartbeatGroup]
	zero := "00000000-0000-0000-0000-000000000000"
	order := map[string]interface{}{
		"writer": map[string]interface{}{
			"nodeUID": node.UID, "configUID": test.config.GetUID(), "agentPodUID": component.probe.writer.pod.UID,
			"pvcUID": component.probe.claim.UID, "bootID": status.BootID, "incarnation": status.Incarnation,
		}, "failureRevision": rand.Text(), "failureProducer": map[string]string{"bootID": zero, "incarnation": zero},
		"failureSequence": 0, "completedSequence": 0,
	}
	encoded, err := json.Marshal(order)
	if err != nil {
		return err
	}
	patch, err := json.Marshal(map[string]interface{}{"metadata": map[string]interface{}{
		"uid": node.UID, "resourceVersion": node.ResourceVersion,
		"annotations": map[string]string{bpnStorageOrderAnnotation: string(encoded)},
	}})
	if err != nil {
		return err
	}
	_, err = APIClient.CoreV1Interface.Nodes().
		Patch(ctx, node.Name, types.MergePatchType, patch, metav1.PatchOptions{}, "status")

	return err
}

func (component *bpnWatcherComponent) checkLivePolicies() error {
	ctx, cancel := context.WithTimeout(component.fixture.ctx, sbrparams.BPNAPICall)
	defer cancel()
	live := &bpnFixture{}
	for index := range component.fixture.nodes {
		node, err := component.fixture.getNode(ctx, index)
		if err != nil {
			return err
		}
		live.nodes = append(live.nodes, &bpnNode{initial: node})
	}
	for _, policy := range []schema.GroupVersionResource{
		{Group: "remediation.medik8s.io", Version: "v1alpha1", Resource: "nodehealthchecks"},
		{Group: "self-node-remediation.medik8s.io", Version: "v1alpha1", Resource: "selfnoderemediationconfigs"},
	} {
		objects, err := APIClient.Resource(policy).List(ctx, metav1.ListOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		for _, object := range objects.Items {
			if live.policySelectsWorkers(&object) {
				return bpnPermanentError{fmt.Errorf("existing %s %s selects a worker after fixture labels changed",
					policy.Resource, object.GetName())}
			}
		}
	}

	return nil
}
