package roleadmissionparams

import (
	"os"

	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/openshift-kni/k8sreporter"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
)

const (
	// envTrue mirrors medik8sparams' boolean env-var convention: a flag is
	// enabled by setting the variable to exactly "true".
	envTrue = "true"

	// SkipSBREnvVar omits SBR entirely from the boundary specs when set to
	// "true": no SBR deployment readiness check and no
	// StorageBasedRemediationConfig / sbr-agent setup in BeforeAll, and no
	// SBR leg in the operator cycle. It exists so the suite can run against
	// older RHWA versions where SBR is not installed. The default (unset)
	// keeps the current four-operator behaviour. The reporter still lists
	// the SBR CRD: a missing CRD only produces a "Failed to fetch" line in
	// the dump (k8sreporter tolerates it).
	SkipSBREnvVar = "ROLE_ADMISSION_SKIP_SBR"
)

var (
	// SkipSBR is set when SkipSBREnvVar is exactly "true". See SkipSBREnvVar.
	SkipSBR = os.Getenv(SkipSBREnvVar) == envTrue

	// Labels represents the range of labels that can be used for test cases selection.
	Labels = []string{medik8sparams.Label, Label}

	// RWXCompatibleProvisioners lists CSI provisioners known to support
	// ReadWriteMany, mirrored from the SBR operator's own e2e helpers
	// (test/e2e/e2e_ginkgo_helpers_test.go) -- keep them in sync. The default
	// StorageBasedRemediationConfig the specs create points
	// spec.sharedStorageClass at a StorageClass using one of these: SBR's fs
	// mode requires shared storage, and without it the config controller
	// fails with "no shared storage configured" before ever rolling the
	// sbr-agent DaemonSet.
	RWXCompatibleProvisioners = []string{
		"efs.csi.aws.com",
		"file.csi.azure.com",
		"filestore.csi.storage.gke.io",
		"nfs.csi.k8s.io",
		"cluster.local/nfs-subdir-external-provisioner",
		"k8s-sigs.io/nfs-subdir-external-provisioner",
		"cephfs.csi.ceph.com",
		"openshift-storage.cephfs.csi.ceph.com",
		"gluster.org/glusterfs",
		"nfs-provisioner",
		"csi-nfsplugin",
	}

	operatorNs = medik8sparams.OperatorNs

	// ReporterNamespacesToDump tells the reporter from where to collect logs.
	ReporterNamespacesToDump = map[string]string{
		medik8sparams.OperatorNs: medik8sparams.OperatorNs,
		"openshift-machine-api":  "openshift-machine-api",
	}

	// ReporterCRDsToDump tells the reporter what CRs to dump: the remediation
	// CRs of every operator the boundary specs exercise.
	ReporterCRDsToDump = []k8sreporter.CRData{
		{Cr: &corev1.PodList{}},
		{Cr: medik8sparams.NewUnstructuredList(
			FARCRDGroup, BoundaryCRDVersion, "FenceAgentsRemediationList")},
		{Cr: medik8sparams.NewUnstructuredList(
			SNRCRDGroup, BoundaryCRDVersion, "SelfNodeRemediationList")},
		{Cr: medik8sparams.NewUnstructuredList(
			SBRCRDGroup, BoundaryCRDVersion, "StorageBasedRemediationList")},
		{Cr: medik8sparams.NewUnstructuredList(
			MDRCRDGroup, BoundaryCRDVersion, "MachineDeletionRemediationList")},
		{Cr: &coordinationv1.LeaseList{}, Namespace: &operatorNs},
	}
)
