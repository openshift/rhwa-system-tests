package tests

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/medik8s/system-tests/tests/sbr-operator/internal/sbrparams"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/types"
)

type bpnJournalLedger struct {
	SchemaVersion int `json:"schemaVersion"`
	CurrentEpoch  *struct {
		ID                string `json:"id"`
		AutonomousCharged bool   `json:"autonomousCharged"`
	} `json:"currentEpoch"`
	Attempts []struct {
		ID        string    `json:"id"`
		EpochID   string    `json:"epochID"`
		Kind      string    `json:"kind"`
		NodeUID   types.UID `json:"nodeUID"`
		ConfigUID types.UID `json:"configUID"`
		BootID    string    `json:"bootID"`
		Counted   bool      `json:"counted"`
	} `json:"attempts"`
}

func bpnReadJournalLedger(raw string) (bpnJournalLedger, error) {
	if strings.TrimSpace(raw) == "BPN_JOURNAL_ABSENT" {
		return bpnJournalLedger{}, nil
	}
	var document struct {
		SchemaVersion int `json:"schemaVersion"`
		Agent         struct {
			Component string            `json:"component"`
			Extra     map[string]string `json:"extra"`
		} `json:"agent"`
	}
	if err := json.Unmarshal([]byte(raw), &document); err != nil {
		return bpnJournalLedger{}, fmt.Errorf("read /var/lib/medik8s/state/sbr.json: %w", err)
	}
	if document.SchemaVersion != 1 || (document.Agent.Component != "" && document.Agent.Component != "sbr") {
		return bpnJournalLedger{},
			fmt.Errorf("/var/lib/medik8s/state/sbr.json has an unsupported schema or another component")
	}
	entry := document.Agent.Extra["sbr/resetBudget"]
	if entry == "" {
		return bpnJournalLedger{}, nil
	}
	var ledger bpnJournalLedger
	if err := json.Unmarshal([]byte(entry), &ledger); err != nil {
		return bpnJournalLedger{}, fmt.Errorf("read agent.extra[\"sbr/resetBudget\"]: %w", err)
	}
	if ledger.SchemaVersion != 1 {
		return bpnJournalLedger{},
			fmt.Errorf("agent.extra[\"sbr/resetBudget\"] has unsupported schema %d", ledger.SchemaVersion)
	}

	return ledger, nil
}

// The runner reads the host journal through SSH. It preserves the file and checks its owner and permissions.
func (test *bpnFixture) readTargetJournalLedger() (bpnJournalLedger, error) {
	script := `directory=/var/lib/medik8s/state
file="$directory/sbr.json"
test ! -L "$directory"
test ! -L "$file"
if test ! -e "$file"; then
  printf '%s\n' BPN_JOURNAL_ABSENT
  exit 0
fi
test "$(readlink -f "$directory")" = "$directory"
test -d "$directory"
test "$(stat -c %u "$directory")" = 0
mode=$(stat -c %a "$directory")
test "$((8#$mode & 077))" = 0
exec 3< "$file"
test "$(stat -Lc %F /proc/self/fd/3)" = 'regular file'
test "$(stat -Lc %u /proc/self/fd/3)" = 0
mode=$(stat -Lc %a /proc/self/fd/3)
test "$((8#$mode & 077))" = 0
test "$(stat -Lc %s /proc/self/fd/3)" -le 1048576
head -c 1048577 <&3`
	raw, err := test.nodes[0].host.Run(test.ctx, sbrparams.BPNHostCall, "sudo bash -euo pipefail -c "+bpnQuote(script))
	if err != nil {
		return bpnJournalLedger{},
			fmt.Errorf("INCONCLUSIVE: SSH cannot read trusted /var/lib/medik8s/state/sbr.json: %w", err)
	}
	if len(raw) > 1048576 {
		return bpnJournalLedger{},
			fmt.Errorf("INCONCLUSIVE: /var/lib/medik8s/state/sbr.json exceeds the supported read limit")
	}

	return bpnReadJournalLedger(raw)
}

func (test *bpnFixture) requireKnownHistoryAndObserveRecovery() {
	GinkgoHelper()
	_, err := test.readTargetJournalLedger()
	if err != nil {
		Skip("BLOCKED: preserve the target journal. Its earlier reboot history cannot be checked: " + err.Error())
	}
	duration := test.recoveryPeriod + sbrparams.BPNRearmSettle
	if test.baseline.IsZero() {
		test.observeAndRecordHealthyBaseline(duration)
	} else {
		test.observeHealthyWithoutRequests(duration)
	}
	ledger, err := test.readTargetJournalLedger()
	Expect(err).NotTo(HaveOccurred(), "The runner must read supported host history after sustained storage recovery")
	if ledger.CurrentEpoch != nil {
		Expect(ledger.CurrentEpoch.AutonomousCharged).To(BeFalse(),
			"The agent must clear the earlier autonomous charge after sustained storage recovery")
	}
}

func bpnCheckAutonomousCharge(ledger bpnJournalLedger, nodeUID, configUID types.UID, originalBoot string) error {
	if ledger.CurrentEpoch == nil || ledger.CurrentEpoch.ID == "" || !ledger.CurrentEpoch.AutonomousCharged {
		return fmt.Errorf("INCONCLUSIVE: the host journal does not retain a charged autonomous outage")
	}
	for _, attempt := range ledger.Attempts {
		if attempt.Kind == "Autonomous" && attempt.Counted && attempt.ID != "" &&
			attempt.EpochID == ledger.CurrentEpoch.ID && attempt.NodeUID == nodeUID &&
			attempt.ConfigUID == configUID && attempt.BootID == originalBoot {
			return nil
		}
	}

	return fmt.Errorf("the outage has no counted Autonomous attempt for Node UID %s, config UID %s, and boot ID %s",
		nodeUID, configUID, originalBoot)
}

func (test *bpnFixture) requireChargedAutonomousHistory(originalBoot string) {
	GinkgoHelper()
	ledger, err := test.readTargetJournalLedger()
	Expect(err).NotTo(HaveOccurred(), "INCONCLUSIVE: the repeat prohibition needs trusted host journal history")
	Expect(
		bpnCheckAutonomousCharge(ledger, test.nodes[0].initial.UID, test.config.GetUID(), originalBoot),
	).To(Succeed(),
		"The host journal must retain the autonomous attempt before the runner checks the repeat prohibition")
}
