package roleadmissionparams

import (
	"github.com/medik8s/system-tests/tests/internal/medik8sparams"
	"github.com/openshift-kni/k8sreporter"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
)

var (
	// Labels represents the range of labels that can be used for test cases selection.
	Labels = []string{medik8sparams.Label, Label}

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
