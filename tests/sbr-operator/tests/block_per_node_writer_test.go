package tests

import (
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
