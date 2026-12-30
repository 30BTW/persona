package nodeupdate

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/update"
)

// The slowest Commit with a Signer: the upload's first check, then the certificate copy and the ad-hoc copy, each
// signed, verified and checked for as long as their limits allow, followed by the copied backup's pre-warm (or drifted
// rollback check) and the rollback watchdog's startup readiness wait, with every checked process taking its extra
// second to exit. CommitWait has to cover it, or the hub's deploy and relay take the slow answer for a lost one
// (#12670, #50427).
func TestCommitWaitCoversTheCertificateToAdHocFallback(t *testing.T) {
	const exit = time.Second // cmd.WaitDelay of each check and each codesign run
	check := checkLimits.FirstRun + exit
	signedCopy := update.MacSignLimit + 2*exit + check // codesign --sign, codesign --verify, node-update-check
	backupPrewarm := defaultBackupPrewarmTimeout + exit
	backupCheck := max(check, backupPrewarm) // drifted rollbackVersion uses checkLimits.FirstRun; non-drifted uses pre-warm
	watchdogReady := defaultWatchdogReadyTimeout
	slowestNonDrifted := check + 2*signedCopy + backupPrewarm + watchdogReady
	slowestDrifted := check + 2*signedCopy + backupCheck + watchdogReady
	if CommitWait() <= slowestNonDrifted {
		t.Fatalf("CommitWait is %s; the slowest signed non-drifted commit takes %s", CommitWait(), slowestNonDrifted)
	}
	if CommitWait() <= slowestDrifted {
		t.Fatalf("CommitWait is %s; the slowest signed drifted commit takes %s", CommitWait(), slowestDrifted)
	}
}
