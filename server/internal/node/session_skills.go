package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/prompts"
)

// sessionSkillCatalog derives the execution environment from the target, never from client paths or launchers.
// A catalog read does not join, resume or start a conversation.
// paneSkills is the terminal source that answers the skill catalog of one live pane. Only Claude Code implements it.
type paneSkills interface {
	skillsInPane(ctx context.Context, owner, id string, a host.Agent) (assistantskills.Catalog, error)
}

func (n *Node) sessionSkillCatalog(ctx context.Context, owner, id string) (assistantskills.Catalog, error) {
	unavailable := func() (assistantskills.Catalog, error) {
		return assistantskills.Catalog{}, skillSelectionError(assistantskills.ErrReference)
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(id, ""); owner == "" || id == "" || n.isAssistantSession(id) || n.runtimeAssistant(id) || isGuest {
		return unavailable()
	}
	if c, t, err := n.codexOwnerCtx(ctx, id); err == nil {
		return codexCLI{plainCLI{n}}.threadSkills(ctx, owner, id, c, t)
	}
	a, live := n.agent(id)
	if !live {
		return unavailable()
	}
	source, ok := n.cli(a.Agent).(paneSkills)
	if !ok {
		return unavailable()
	}
	return source.skillsInPane(ctx, owner, id, a)
}

// threadSkills reads the skill catalog of a Codex app-server thread, keeping the connection and thread as the
// execution boundary. A service failure never falls back to another CLI.
func (c codexCLI) threadSkills(ctx context.Context, owner, id string, remote *codexRemote, t remoteThread) (assistantskills.Catalog, error) {
	unavailable := func() (assistantskills.Catalog, error) {
		return assistantskills.Catalog{}, skillSelectionError(assistantskills.ErrReference)
	}
	if !filepath.IsAbs(t.cwd) {
		return unavailable()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var out localext.CodexSkillList
	if err := remote.wire.Call(ctx, "skills/list", map[string]any{"cwds": []string{t.cwd}, "forceReload": true}, &out); err != nil {
		return unavailable()
	}
	entries, complete, err := localext.CodexSkillEntries(t.cwd, c.n.home, out)
	if err != nil {
		return unavailable()
	}
	// The exact connection (and its actual CODEX_HOME) is the execution boundary. Never probe another launcher.
	scope, _ := json.Marshal([]string{owner, c.n.machineID, id, t.cwd, remote.spec.Home, remote.generation})
	return assistantskills.Catalog{Version: 1, Complete: complete, Skills: assistantskills.Bind(string(scope), entries)}, nil
}

// skillsInPane builds the catalog from the live Claude pane's recorded launcher and cwd.
func (c claudeCLI) skillsInPane(ctx context.Context, owner, id string, a host.Agent) (assistantskills.Catalog, error) {
	n := c.n
	unavailable := func() (assistantskills.Catalog, error) {
		return assistantskills.Catalog{}, skillSelectionError(assistantskills.ErrReference)
	}
	if !filepath.IsAbs(a.Cwd) || n.pendingSwitch(id) != nil {
		return unavailable()
	}
	h, _, err := n.paneHost(a.PaneID)
	if err != nil || h.Kind() != host.Herdr && h.Kind() != host.HerdrCore && h.Kind() != host.Orca {
		return unavailable() // an external runtime needs its own catalog and delivery contract
	}
	st, _ := n.state.Get(id)
	launcher := st.Launcher()
	if launcher == "" {
		launcher = n.inferLauncher(id)
	}
	if launcher == "" {
		return unavailable()
	}
	return n.skillCatalog(ctx, skillCatalogRequest{Owner: owner, Machine: n.machineID, SessionID: id,
		Cwd: a.Cwd, Launcher: launcher, Scope: id})
}

func (n *Node) sessionSelectedSkills(ctx context.Context, id, text string) ([]assistantskills.Entry, error) {
	refs, err := assistantskills.References(text)
	if err != nil {
		return nil, skillSelectionError(err)
	}
	if len(refs) == 0 {
		return nil, nil
	}
	owner, _ := ctx.Value(skillOwnerKey{}).(string)
	catalog, err := n.sessionSkillCatalog(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	selected, err := assistantskills.Resolve(text, catalog.Skills)
	if err != nil {
		return nil, skillSelectionError(err)
	}
	return selected, nil
}

func selectedSkillInstructions(entries []assistantskills.Entry) string {
	skills := make([]prompts.AssistantSelectedSkill, len(entries))
	for i, e := range entries {
		skills[i] = prompts.AssistantSelectedSkill{Name: e.Name, Path: e.Path, Ref: e.ID}
	}
	return prompts.RenderAssistantSelectedSkills(skills)
}
