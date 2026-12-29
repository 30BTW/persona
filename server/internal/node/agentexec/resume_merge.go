package agentexec

import "cmp"

// KeepConfigDirOnSwitch retains prevConfigDir across a launcher change in
// fillResume unless the requested launcher statically pins a conflicting profile.
func KeepConfigDirOnSwitch(
	outLauncher, prevLauncher, askedConfigDir, prevConfigDir string,
	pinsOther func(launcher, profile string) bool,
) string {
	if outLauncher == prevLauncher {
		return prevConfigDir
	}
	if askedConfigDir == "" && prevConfigDir != "" && (pinsOther == nil || !pinsOther(outLauncher, prevConfigDir)) {
		return prevConfigDir
	}
	return askedConfigDir
}

// MergeResumeWorkspace chooses the authoritative workspace id/label during
// fillResume: when the resumed task matches the node's recorded task, the node's
// workspace wins.
func MergeResumeWorkspace(outTaskID, prevTaskID, askedWSID, prevWSID, askedWSLabel, prevWSLabel string) (wsID, wsLabel string) {
	if prevTaskID != "" && outTaskID == prevTaskID {
		return cmp.Or(prevWSID, askedWSID), cmp.Or(prevWSLabel, askedWSLabel)
	}
	return cmp.Or(askedWSID, prevWSID), cmp.Or(askedWSLabel, prevWSLabel)
}
