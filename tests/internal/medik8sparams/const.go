package medik8sparams

import (
	"os"
	"strings"
	"time"
)

const (
	// Label represents medik8s label that can be used for test cases selection.
	Label = "medik8s"
	// OperatorNs custom namespace of medik8s operators.
	OperatorNs = "openshift-workload-availability"
	// DefaultTimeout represents the default timeout.
	DefaultTimeout = 300 * time.Second

	// DefaultWorkloadImage is used when WORKLOAD_IMAGE is not set. It is
	// suitable for local connected runs; CI and disconnected clusters can
	// still override it with a mirrored image.
	DefaultWorkloadImage = "registry.access.redhat.com/ubi9/ubi-minimal:latest"
)

// WorkloadImage is the container image used for test workload pods. Set
// WORKLOAD_IMAGE to override the connected-cluster default. In Prow CI this is
// written to SHARED_DIR/workload_image by the medik8s-lib step and exported by
// the e2e-test commands block. Disconnected clusters should set it to a
// mirrored image.
var WorkloadImage = func() string {
	if img := strings.TrimSpace(os.Getenv("WORKLOAD_IMAGE")); img != "" {
		return img
	}

	return DefaultWorkloadImage
}()
