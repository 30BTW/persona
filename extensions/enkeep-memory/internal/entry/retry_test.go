package entry

import "testing"

func TestRetryInstruction(t *testing.T) {
	for _, s := range []string{"Re-run the command verbatim.", "Use the same arguments again.", "原样重试即可", "同じ引数で再実行", "Retry"} {
		if !RetryInstruction(s) {
			t.Errorf("missed %q", s)
		}
	}
	for _, s := range []string{"Set the missing field before retrying.", "Do not retry the same request.", "不要原样重试"} {
		if RetryInstruction(s) {
			t.Errorf("blocked %q", s)
		}
	}
}
