package claude

import (
	"cmp"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/proto"
)

// LauncherPinsOtherProfile reports whether launcher statically pins a CLAUDE_CONFIG_DIR
// different from profile, via either a managed launcher's providerEnv or a discovered
// shell launcher's ConfigDir.
func LauncherPinsOtherProfile(
	launcher, profile, home, managedConfigDir string,
	hasManaged, hasManagedConfigDir bool,
	launchers []proto.Launcher,
	samePath func(string, string) bool,
) bool {
	if launcher == "" || launcher == "claude" || profile == "" {
		return false
	}
	if hasManaged {
		if hasManagedConfigDir {
			return !samePath(proto.ExpandHome(managedConfigDir, home), profile)
		}
		return false
	}
	for _, l := range launchers {
		if l.Name != launcher || l.ConfigDir == "" {
			continue
		}
		if l.Agent != "" && l.Agent != "claude" {
			continue
		}
		return !samePath(proto.ExpandHome(l.ConfigDir, home), profile)
	}
	return false
}

// TranscriptResumeProfile returns the non-default CLAUDE_CONFIG_DIR holding a Claude
// transcript when the session is not an assistant session and launcher does not pin a
// conflicting profile. Default ~/.claude stays empty so Claude keeps its unset-directory
// behavior (~/.claude.json vs ~/.claude/.claude.json).
func TranscriptResumeProfile(
	path, home, launcher string,
	isAssistant bool,
	pinsOther func(launcher, profile string) bool,
	samePath func(string, string) bool,
) string {
	if path == "" || isAssistant {
		return ""
	}
	profile := TranscriptProfile(path)
	if !filepath.IsAbs(profile) || samePath(profile, filepath.Join(home, ".claude")) {
		return ""
	}
	if pinsOther != nil && pinsOther(launcher, profile) {
		return ""
	}
	return profile
}

// ResolveResume resolves the working directory and non-default CLAUDE_CONFIG_DIR for
// resuming a Claude session. When the session has a Claude transcript, its original
// project working directory (TranscriptCwd) takes precedence over a later drifted cwd,
// and a non-default profile directory is filled when currentConfigDir is empty.
func ResolveResume(
	claudePath, fallbackPath, home, launcher, recordedCwd, currentConfigDir string,
	isAssistant bool,
	readMeta func(string) (startCwd, lastCwd, title string, ok bool),
	pinsOther func(launcher, profile string) bool,
	projectName func(string) string,
	samePath func(string, string) bool,
) (cwd, configDir string) {
	cwd, configDir = recordedCwd, currentConfigDir
	if claudePath != "" {
		var projectCwd, fallbackCwd string
		if readMeta != nil {
			if start, last, _, ok := readMeta(claudePath); ok {
				projectCwd = TranscriptCwd(claudePath, []string{recordedCwd, start, last}, projectName)
				fallbackCwd = last
			}
		}
		if projectCwd != "" {
			cwd = projectCwd
		} else if cwd == "" {
			cwd = fallbackCwd
		}
		if configDir == "" {
			configDir = TranscriptResumeProfile(claudePath, home, launcher, isAssistant, pinsOther, samePath)
		}
		return cwd, configDir
	}
	if cwd == "" && fallbackPath != "" && readMeta != nil {
		if _, last, _, ok := readMeta(fallbackPath); ok {
			cwd = last
		}
	}
	return cwd, configDir
}

// DriftResumeInfo resolves a non-default CLAUDE_CONFIG_DIR and a cd target directory
// (when the pane's current cwd has drifted away from the transcript's project directory)
// for herdr resume_argv backfill and live-drift re-reporting.
func DriftResumeInfo(
	claudePath, home, launcher, recordedCwd, paneCwd string,
	isAssistant bool,
	readMeta func(string) (startCwd, lastCwd, title string, ok bool),
	pinsOther func(launcher, profile string) bool,
	projectName func(string) string,
	samePath func(string, string) bool,
) (configDir, resumeCwd string) {
	if claudePath == "" {
		return "", ""
	}
	var projectCwd string
	if readMeta != nil {
		if start, last, _, ok := readMeta(claudePath); ok {
			projectCwd = TranscriptCwd(claudePath, []string{recordedCwd, start, last}, projectName)
		}
	}
	configDir = TranscriptResumeProfile(claudePath, home, launcher, isAssistant, pinsOther, samePath)
	if projectCwd != "" {
		if cur := cmp.Or(paneCwd, recordedCwd); cur != "" && !samePath(cur, projectCwd) {
			resumeCwd = projectCwd
		}
	}
	return configDir, resumeCwd
}

// KeepConfigDirOnSwitch and MergeResumeWorkspace live in package agentexec so
// fillResume keeps session.start decoupled from agentexec/claude.
