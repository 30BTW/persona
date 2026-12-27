package main

import (
	"context"
	"errors"
	"slices"
	"time"
)

// The to-do sync reads and writes only what it needs: an issue's identity, title, state and
// team. Descriptions and comments are never read here.
const syncIssueFields = `id identifier title url createdAt updatedAt trashed state { id name type } team { id key name } project { id }`

type syncIssue struct {
	ID         string                         `json:"id"`
	Identifier string                         `json:"identifier"`
	Title      string                         `json:"title"`
	URL        string                         `json:"url"`
	CreatedAt  string                         `json:"createdAt"`
	UpdatedAt  string                         `json:"updatedAt"`
	Trashed    bool                           `json:"trashed"`
	State      state                          `json:"state"`
	Team       struct{ ID, Key, Name string } `json:"team"`
	Project    *struct{ ID string }           `json:"project"`
}

func (it syncIssue) projectID() string {
	if it.Project == nil {
		return ""
	}
	return it.Project.ID
}

const (
	syncPageSize = 50
	syncMaxPages = 20
)

const syncIssuesQuery = `query SyncIssues($filter: IssueFilter, $after: String) {
  organization { id }
  issues(first: 50, after: $after, filter: $filter, includeArchived: true, orderBy: createdAt) {
    nodes { ` + syncIssueFields + ` }
    pageInfo { hasNextPage endCursor }
  }
}`

// syncIssues reads every issue the filter matches and the workspace it was read from.
func (c *client) syncIssues(ctx context.Context, filter map[string]any) ([]syncIssue, string, error) {
	var all []syncIssue
	var org, cursor string
	seen := map[string]bool{}
	for page := 0; page < syncMaxPages; page++ {
		var out struct {
			Organization struct{ ID string }   `json:"organization"`
			Issues       connection[syncIssue] `json:"issues"`
		}
		if err := c.call(ctx, syncIssuesQuery, map[string]any{"filter": filter, "after": nullable(cursor)}, &out); err != nil {
			return nil, "", err
		}
		if out.Organization.ID == "" {
			return nil, "", errors.New("Linear did not name its workspace")
		}
		if org != "" && org != out.Organization.ID {
			return nil, "", errSyncWorkspace
		}
		org = out.Organization.ID
		all = append(all, out.Issues.Nodes...)
		if !out.Issues.PageInfo.HasNextPage {
			return all, org, nil
		}
		next := out.Issues.PageInfo.EndCursor
		if next == "" || seen[next] {
			return nil, "", errors.New("Linear returned an invalid issue pagination cursor")
		}
		seen[next] = true
		cursor = next
	}
	return nil, "", errors.New("Linear returned too many issue pages for the to-do sync")
}

// syncByID reads linked issues in bounded batches; an issue that is gone is simply absent.
func (c *client) syncByID(ctx context.Context, ids []string) (map[string]syncIssue, string, error) {
	out := map[string]syncIssue{}
	org := ""
	for len(ids) > 0 {
		n := min(len(ids), syncPageSize)
		items, o, err := c.syncIssues(ctx, map[string]any{"id": map[string]any{"in": ids[:n]}})
		if err != nil {
			return nil, "", err
		}
		if org != "" && o != org {
			return nil, "", errSyncWorkspace
		}
		org = o
		for _, it := range items {
			out[it.ID] = it
		}
		ids = ids[n:]
	}
	return out, org, nil
}

// syncNew reads the top-level issues the key's owner created in a team since a moment.
func (c *client) syncNew(ctx context.Context, teamID string, since time.Time) ([]syncIssue, string, error) {
	return c.syncIssues(ctx, map[string]any{
		"team":      map[string]any{"id": map[string]any{"eq": teamID}},
		"creator":   map[string]any{"isMe": map[string]any{"eq": true}},
		"parent":    map[string]any{"null": true},
		"createdAt": map[string]any{"gte": since.UTC().Format(time.RFC3339)},
	})
}

const syncOrgQuery = `query SyncOrg { organization { id } }`

func (c *client) organization(ctx context.Context) (string, error) {
	var out struct {
		Organization struct{ ID string } `json:"organization"`
	}
	err := c.call(ctx, syncOrgQuery, nil, &out)
	if err == nil && out.Organization.ID == "" {
		err = errors.New("Linear did not name its workspace")
	}
	return out.Organization.ID, err
}

const syncIssueQuery = `query SyncIssue($id: String!) { issue(id: $id) { ` + syncIssueFields + ` } }`

// syncIssue reads one issue; errNotFound when Linear has none by that ID, or only a deleted one.
func (c *client) syncIssue(ctx context.Context, id string) (syncIssue, error) {
	var out struct {
		Issue *syncIssue `json:"issue"`
	}
	if err := c.call(ctx, syncIssueQuery, map[string]any{"id": id}, &out); err != nil {
		return syncIssue{}, err
	}
	if out.Issue == nil || out.Issue.ID == "" || out.Issue.Trashed {
		return syncIssue{}, errNotFound
	}
	return *out.Issue, nil
}

const syncCreateMutation = `mutation SyncCreate($input: IssueCreateInput!) { issueCreate(input: $input) { success issue { ` + syncIssueFields + ` } } }`

// syncCreate creates an issue under an ID this extension chose, so a lost answer can be looked
// up and the same request can never make a second issue.
func (c *client) syncCreate(ctx context.Context, id, teamID, projectID, title, description string) (syncIssue, error) {
	var out struct {
		Create struct {
			Success bool      `json:"success"`
			Issue   syncIssue `json:"issue"`
		} `json:"issueCreate"`
	}
	input := map[string]any{"id": id, "teamId": teamID, "title": title, "description": description}
	if projectID != "" {
		input["projectId"] = projectID
	}
	if err := c.call(ctx, syncCreateMutation, map[string]any{"input": input}, &out); err != nil {
		return syncIssue{}, err
	}
	if !out.Create.Success {
		return syncIssue{}, errRejected
	}
	if out.Create.Issue.ID != id {
		return syncIssue{}, errors.New("Linear answered with another issue")
	}
	return out.Create.Issue, nil
}

const syncUpdateMutation = `mutation SyncUpdate($id: String!, $input: IssueUpdateInput!) { issueUpdate(id: $id, input: $input) { success issue { ` + syncIssueFields + ` } } }`

func (c *client) syncUpdate(ctx context.Context, id string, input map[string]any) (syncIssue, error) {
	var out struct {
		Update struct {
			Success bool      `json:"success"`
			Issue   syncIssue `json:"issue"`
		} `json:"issueUpdate"`
	}
	if err := c.call(ctx, syncUpdateMutation, map[string]any{"id": id, "input": input}, &out); err != nil {
		return syncIssue{}, err
	}
	if !out.Update.Success {
		return syncIssue{}, errRejected
	}
	if out.Update.Issue.ID != id {
		return syncIssue{}, errors.New("Linear answered with another issue")
	}
	return out.Update.Issue, nil
}

const syncAttachMutation = `mutation SyncAttach($input: AttachmentCreateInput!) { attachmentCreate(input: $input) { success } }`

// syncAttach links an issue back to its to-do. Linear keeps one attachment per URL on an
// issue, so repeating it changes nothing.
func (c *client) syncAttach(ctx context.Context, issueID, url string) error {
	var out struct {
		Create struct {
			Success bool `json:"success"`
		} `json:"attachmentCreate"`
	}
	input := map[string]any{"issueId": issueID, "url": url, "title": "Persona"}
	if err := c.call(ctx, syncAttachMutation, map[string]any{"input": input}, &out); err != nil {
		return err
	}
	if !out.Create.Success {
		return errRejected
	}
	return nil
}

const syncRenamesQuery = `query SyncRenames($id: String!) { issue(id: $id) { history(first: 50) { nodes { createdAt toTitle actor { isMe } } } } }`

// renamedByMe reports whether the key's owner gave an issue the title it has. An older rename,
// one by an integration, or none on record counts as someone else's.
func (c *client) renamedByMe(ctx context.Context, id, title string) (bool, error) {
	var out struct {
		Issue *struct {
			History connection[struct {
				CreatedAt string `json:"createdAt"`
				ToTitle   string `json:"toTitle"`
				Actor     *struct {
					IsMe bool `json:"isMe"`
				} `json:"actor"`
			}] `json:"history"`
		} `json:"issue"`
	}
	if err := c.call(ctx, syncRenamesQuery, map[string]any{"id": id}, &out); err != nil || out.Issue == nil {
		return false, err
	}
	var lastTime time.Time
	lastRaw, mine := "", false
	for _, h := range out.Issue.History.Nodes {
		if h.ToTitle == "" {
			continue
		}
		newer := false
		if ts, err := time.Parse(time.RFC3339Nano, h.CreatedAt); err == nil {
			newer = lastRaw == "" || ts.After(lastTime)
			if newer {
				lastTime, lastRaw = ts, h.CreatedAt
			}
		} else if h.CreatedAt > lastRaw {
			newer = true
			lastRaw = h.CreatedAt
		}
		if newer {
			mine = h.Actor != nil && h.Actor.IsMe && syncTitle(h.ToTitle) == title
		}
	}
	return mine, nil
}

const projectNameMost = 80 // Linear's limit on a project's name

type syncProject struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	ArchivedAt string            `json:"archivedAt"`
	Trashed    bool              `json:"trashed"`
	Teams      connection[named] `json:"teams"`
}

func (p syncProject) closed() bool { return p.Trashed || p.ArchivedAt != "" }

func (p syncProject) in(teamID string) bool {
	return slices.ContainsFunc(p.Teams.Nodes, func(t named) bool { return t.ID == teamID })
}

const syncProjectsQuery = `query SyncProjects($filter: ProjectFilter, $after: String) {
  organization { id }
  projects(first: 50, after: $after, filter: $filter, includeArchived: true) {
    nodes { id name archivedAt trashed teams(first: 50) { nodes { id } } }
    pageInfo { hasNextPage endCursor }
  }
}`

// syncProjects reads projects by ID; one that is gone or out of sight is absent.
func (c *client) syncProjects(ctx context.Context, ids []string) (map[string]syncProject, string, error) {
	found, org := map[string]syncProject{}, ""
	for len(ids) > 0 {
		n := min(len(ids), syncPageSize)
		var out struct {
			Organization struct{ ID string }     `json:"organization"`
			Projects     connection[syncProject] `json:"projects"`
		}
		if err := c.call(ctx, syncProjectsQuery, map[string]any{"filter": map[string]any{"id": map[string]any{"in": ids[:n]}}, "after": nil}, &out); err != nil {
			return nil, "", err
		}
		if out.Organization.ID == "" {
			return nil, "", errors.New("Linear did not name its workspace")
		}
		if org != "" && org != out.Organization.ID {
			return nil, "", errSyncWorkspace
		}
		if out.Projects.PageInfo.HasNextPage {
			return nil, "", errors.New("Linear returned more projects than were asked for")
		}
		for _, p := range out.Projects.Nodes {
			found[p.ID] = p
		}
		org, ids = out.Organization.ID, ids[n:]
	}
	return found, org, nil
}

// createProject makes a project under an ID chosen here, as syncCreate does an issue.
func (c *client) createProject(ctx context.Context, id, name, teamID string) error {
	made, err := c.projectCreate(ctx, map[string]any{"id": id, "name": name, "teamIds": []string{teamID}})
	if err == nil && made["id"] != id {
		err = errors.New("Linear answered with another project")
	}
	return err
}

func (c *client) renameProject(ctx context.Context, id, name string) error {
	_, err := c.projectUpdate(ctx, id, map[string]any{"name": name})
	return err
}

// openProjects are the team's projects a binding can take, newest first.
func (c *client) openProjects(ctx context.Context, teamID string) ([]syncProject, error) {
	var out struct {
		Projects connection[syncProject] `json:"projects"`
	}
	filter := map[string]any{"accessibleTeams": map[string]any{"some": map[string]any{"id": map[string]any{"eq": teamID}}}}
	err := c.call(ctx, syncProjectsQuery, map[string]any{"filter": filter, "after": nil}, &out)
	return slices.DeleteFunc(out.Projects.Nodes, syncProject.closed), err
}
