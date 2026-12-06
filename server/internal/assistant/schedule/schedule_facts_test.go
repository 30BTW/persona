package schedule

import (
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

// A routine an owner edited keeps its facts off, even when it started from the old default: only a morning or evening routine
// that still holds an earlier default prompt, byte for byte, gets the current one with its facts on.
func TestUpgradeLeavesAnEditedRoutineWithoutFacts(t *testing.T) {
	formerM := prompts.FormerMorningRoutines()
	tasks := []Task{
		{ID: "morning", Repeat: RepeatDaily, Prompt: formerM[len(formerM)-1] + "\n另外提醒我喝水。"},
		{ID: "evening", Repeat: RepeatDaily, Prompt: "我自己写的晚报"},
	}
	if UpgradeDefaultRoutines(tasks) {
		t.Fatal("an edited prompt was upgraded")
	}
	if tasks[0].Facts || tasks[1].Facts {
		t.Fatalf("facts were turned on for an edited routine: %+v", tasks)
	}
}
