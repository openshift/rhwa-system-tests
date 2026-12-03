//go:build bpnprobe

package tests

import (
	"github.com/medik8s/system-tests/tests/internal/labels"
	. "github.com/onsi/ginkgo/v2"
	"github.com/rh-ecosystem-edge/eco-goinfra/pkg/reportxml"
)

var _ = Describe("SBR BlockPerNode probe checks", Serial,
	Label(labels.OperatorSBR, labels.TierResiliency, labels.TierPreview, labels.FeatureBlockPerNode,
		labels.BPNProbe, labels.StabilityCandidate, labels.ComponentRemediation,
		labels.DisruptionDestructive, labels.PlatformAny, labels.FrequencyWeekly), func() {
		It("Probe 02 API loss with healthy storage", reportxml.ID("RHWA-2092-PROBE-02"), FlakeAttempts(1), func() {
			test := newBPNFixture("RHWA-2092-02")
			test.probeOnly = true
			test.runBPNProbe(test.runBPN02)
		})
		It("Probe 05 One isolated worker", reportxml.ID("RHWA-2092-PROBE-05"), FlakeAttempts(1), func() {
			test := newBPNFixture("RHWA-2092-05")
			test.probeOnly = true
			test.runBPNProbe(test.runBPN05)
		})
		It("Probe 08 Planned agent replacement", reportxml.ID("RHWA-2092-PROBE-08"), FlakeAttempts(1), func() {
			test := newBPNFixture("RHWA-2092-08")
			test.probeOnly = true
			test.runBPNProbe(test.runBPN08)
		})
		It("Probe 09 Kubelet stops", reportxml.ID("RHWA-2092-PROBE-09"), FlakeAttempts(1), func() {
			test := newBPNFixture("RHWA-2092-09")
			test.probeOnly = true
			test.runBPNProbe(test.runBPN09)
		})
		It("Probe 11 Worker partition", reportxml.ID("RHWA-2092-PROBE-11"), FlakeAttempts(1), func() {
			test := newBPNFixture("RHWA-2092-11")
			test.probeOnly = true
			test.runBPNProbe(test.runBPN11)
		})
		It("Probe 20 Watcher read errors", reportxml.ID("RHWA-2092-PROBE-20"), FlakeAttempts(1), func() {
			test := newBPNFixture("RHWA-2092-20")
			test.probeOnly = true
			test.runBPNProbe(test.runBPN20)
		})
	})

func (test *bpnFixture) runBPNProbe(observe func()) {
	GinkgoHelper()
	observe()
	AddReportEntry("bpn-probe-observation", map[string]string{
		"case":        test.name,
		"observation": "The selected probe assertions passed.",
		"teardown":    "Deferred teardown has not completed.",
	})
}
