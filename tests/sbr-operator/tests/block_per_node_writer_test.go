package tests

import (
	"strings"
	"testing"
	"time"

	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
)

func TestBPNWriterResetRequiresTwoNewSamples(t *testing.T) {
	now := time.Unix(100, 0)
	writer := &bpnWriterProgress{writes: 10, advanced: true, lastAdvance: now, lastSample: now}
	fixture := &bpnFixture{writers: map[int]*bpnWriterProgress{0: writer}}
	fixture.resetWriterProgress()
	if err := writer.record(20, now.Add(time.Second)); err == nil {
		t.Fatal("the first read after reset must establish a baseline")
	}
	if err := writer.record(20, now.Add(2*time.Second)); err == nil {
		t.Fatal("an unchanged new baseline must not prove progress")
	}
	if err := writer.record(21, now.Add(3*time.Second)); err != nil {
		t.Fatalf("a new write after the baseline must prove progress: %v", err)
	}
}

func TestBPNWriterRejectsStaleInterval(t *testing.T) {
	now := time.Unix(100, 0)
	bound := sbrparams.BPNIOTimeout + sbrparams.BPNEvaluationInterval
	writer := &bpnWriterProgress{writes: 10, advanced: true, lastAdvance: now, lastSample: now}
	if err := writer.record(11, now.Add(bound+time.Second)); err == nil {
		t.Fatal("a later write must not conceal a gap in the observations")
	}
	writer = &bpnWriterProgress{writes: 10, advanced: true, lastAdvance: now, lastSample: now.Add(bound)}
	if err := writer.record(10, now.Add(bound+time.Second)); err == nil {
		t.Fatal("recent reads must not conceal a stopped writer")
	}
}

func TestBPNWriterGapDoesNotPoisonLaterObservations(t *testing.T) {
	now := time.Unix(100, 0)
	bound := sbrparams.BPNIOTimeout + sbrparams.BPNEvaluationInterval
	writer := &bpnWriterProgress{writes: 10, advanced: true, lastAdvance: now, lastSample: now}
	stalled := now.Add(bound + time.Second)
	if err := writer.record(11, stalled); err == nil {
		t.Fatal("a slow poll cycle must report the missed observation bound")
	}
	if err := writer.record(11, stalled.Add(sbrparams.BPNPoll)); err == nil {
		t.Fatal("a write observed before the recovery must not count as fresh progress")
	}
	if err := writer.record(12, stalled.Add(2*sbrparams.BPNPoll)); err != nil {
		t.Fatalf("an increase after the late read must prove progress: %v", err)
	}
	lowered := &bpnWriterProgress{writes: 10, advanced: true, lastAdvance: now, lastSample: now}
	if err := lowered.record(5, stalled); err == nil {
		t.Fatal("a slow poll cycle must report the missed observation bound")
	}
	err := lowered.record(6, stalled.Add(sbrparams.BPNPoll))
	if err == nil || !strings.Contains(err.Error(), "decreased") {
		t.Fatalf("a count below the saved baseline must fail the decrease check: %v", err)
	}
	if err := lowered.record(11, stalled.Add(2*sbrparams.BPNPoll)); err != nil {
		t.Fatalf("a count above the saved baseline must still prove progress: %v", err)
	}
}
