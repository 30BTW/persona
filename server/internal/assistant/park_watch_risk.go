package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// classifyParkWatchCommand delegates to autonomy.ClassifyParkWatchCommand.
func classifyParkWatchCommand(command string) (string, string) {
	return autonomy.ClassifyParkWatchCommand(command)
}

func parkWatchWords(s string) ([][]string, string) {
	return autonomy.ParkWatchWords(s)
}

func parkWatchMatch(pattern, value string) bool {
	return autonomy.ParkWatchMatch(pattern, value)
}

// privateParkWatchRisk admits only exact argv entries in the operator's existing
// manager configuration. Missing, invalid or unreadable policy grants nothing.
func (s *Service) privateParkWatchRisk(command string) (string, string) {
	risk, reason := classifyParkWatchCommand(command)
	if risk != "high" || s.repositoryConfig == "" {
		return risk, reason
	}
	raw, err := managerconf.ReadFile(s.repositoryConfig)
	if err != nil {
		return risk, reason
	}
	return parkWatchConfiguredRisk(command, raw)
}

func parkWatchConfiguredRisk(command string, raw []byte) (string, string) {
	return autonomy.ParkWatchConfiguredRisk(command, raw)
}

// Reclassify at admission and execution so removing a private entry revokes
// automatic approval, including jobs restored after a restart.
func (s *Service) parkWatchApprovedRisk(w *parkWatch) {
	w.Risk, _ = s.privateParkWatchRisk(w.Command)
}
