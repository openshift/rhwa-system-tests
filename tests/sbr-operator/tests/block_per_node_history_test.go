package tests

import (
	"encoding/json"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

func TestBPNJournalLedgerPreservesAbsentAndUnsupportedHistory(t *testing.T) {
	for _, raw := range []string{"BPN_JOURNAL_ABSENT", `{"schemaVersion":1,"agent":{"component":"sbr"}}`} {
		ledger, err := bpnReadJournalLedger(raw)
		if err != nil || ledger.SchemaVersion != 0 {
			t.Fatalf("a fresh journal must permit preparation: ledger=%+v err=%v", ledger, err)
		}
	}
	for _, raw := range []string{
		"", "null", "{", `{"schemaVersion":2}`, `{"schemaVersion":1,"agent":{"component":"snr"}}`,
		`{"schemaVersion":1,"agent":{"extra":{"sbr/resetBudget":"{\"schemaVersion\":2}"}}}`,
	} {
		if _, err := bpnReadJournalLedger(raw); err == nil {
			t.Fatalf("unsupported journal must remain unknown: %s", raw)
		}
	}
}

func TestBPNAutonomousChargeRequiresOriginalAttemptIdentity(t *testing.T) {
	ledgerJSON := `{
		"schemaVersion":1,
		"currentEpoch":{"id":"outage","autonomousCharged":true},
		"attempts":[{
			"id":"attempt","epochID":"outage","kind":"Autonomous","nodeUID":"node",
			"configUID":"config","bootID":"original-boot","counted":true
		}]
	}`
	entry, err := json.Marshal(map[string]interface{}{"schemaVersion": 1, "agent": map[string]interface{}{
		"component": "sbr", "extra": map[string]string{"sbr/resetBudget": ledgerJSON},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := bpnReadJournalLedger(string(entry))
	if err != nil || bpnCheckAutonomousCharge(ledger, "node", "config", "original-boot") != nil {
		t.Fatalf("the matching persisted charge must pass: %v", err)
	}
	for _, field := range []string{"epoch", "kind", "node", "config", "boot", "counted", "charged"} {
		t.Run(field, func(t *testing.T) {
			changed, parseErr := bpnReadJournalLedger(string(entry))
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			switch field {
			case "epoch":
				changed.Attempts[0].EpochID = "earlier-outage"
			case "kind":
				changed.Attempts[0].Kind = "Requested"
			case "node":
				changed.Attempts[0].NodeUID = "other-node"
			case "config":
				changed.Attempts[0].ConfigUID = "other-config"
			case "boot":
				changed.Attempts[0].BootID = "later-boot"
			case "counted":
				changed.Attempts[0].Counted = false
			case "charged":
				changed.CurrentEpoch.AutonomousCharged = false
			}
			if bpnCheckAutonomousCharge(changed, "node", "config", "original-boot") == nil {
				t.Fatal("another attempt must not establish a retained autonomous charge")
			}
		})
	}
}

func TestBPNNegativeRestrictionCheckRejectsPeerTaintBeforeBootServiceException(t *testing.T) {
	initial := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "target"}}
	current := initial.DeepCopy()
	current.Spec.Taints = []corev1.Taint{{
		Key: "sbr.medik8s.io/peer-cordon", Value: "unauthorized", Effect: corev1.TaintEffectNoSchedule,
	}}
	if bpnCheckObservedRestrictions(initial, current, true) == nil {
		t.Fatal("a peer taint must fail even when a boot-service cordon is allowed")
	}
	initial.Spec.Taints = append([]corev1.Taint(nil), current.Spec.Taints...)
	if err := bpnCheckObservedRestrictions(initial, current, false); err != nil {
		t.Fatal(err)
	}
	current.Spec.Taints[0].Value = "different-request"
	if bpnCheckObservedRestrictions(initial, current, false) == nil {
		t.Fatal("a changed peer CR UID must fail")
	}
}

func TestBPNReleasedOwnerAllowsAbsentAndUnrelatedOwners(t *testing.T) {
	for _, value := range []string{"", `{}`, `{"cordonOwnerUID":"other","oosOwnerUID":"other"}`} {
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
			Name: "target", Annotations: map[string]string{bpnOwnerAnnotation: value},
		}}
		if err := bpnCheckReleasedOwner(node, types.UID("deleted")); err != nil {
			t.Fatalf("unrelated ownership must survive: %v", err)
		}
	}
	for _, value := range []string{`{"cordonOwnerUID":"deleted"}`, `{"oosOwnerUID":"deleted"}`, "null", "{"} {
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
			Name: "target", Annotations: map[string]string{bpnOwnerAnnotation: value},
		}}
		if bpnCheckReleasedOwner(node, types.UID("deleted")) == nil {
			t.Fatalf("deleted or unreadable ownership must fail release: %s", value)
		}
	}
}

func TestBPNUnauthorizedRequestRejectsAcceptanceAndOOSConfirmation(t *testing.T) {
	for _, field := range []string{"accepted", "confirmation"} {
		request := &unstructured.Unstructured{Object: map[string]interface{}{
			"metadata": map[string]interface{}{"uid": "unauthorized"},
		}}
		if err := bpnCheckUnauthorizedRequest(request); err != nil {
			t.Fatal(err)
		}
		if field == "accepted" {
			_ = unstructured.SetNestedSlice(request.Object, []interface{}{
				map[string]interface{}{"type": "Accepted", "status": "True"},
			}, "status", "conditions")
		} else {
			_ = unstructured.SetNestedField(request.Object, "2026-12-02T12:00:00Z", "status", "oosConfirmedAt")
		}
		if bpnCheckUnauthorizedRequest(request) == nil {
			t.Fatalf("unauthorized %s must fail", field)
		}
	}
}
