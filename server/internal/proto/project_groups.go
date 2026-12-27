package proto

// WorkspaceProjectID identifies a project, independently of the workspace from which its group is managed.
type WorkspaceProjectID string

// ProjectGroupOperation names a single action on the host's project catalog.
type ProjectGroupOperation string

const (
	ProjectGroupList    ProjectGroupOperation = "list"
	ProjectGroupCreate  ProjectGroupOperation = "create"
	ProjectGroupRename  ProjectGroupOperation = "rename"
	ProjectGroupDelete  ProjectGroupOperation = "delete"
	ProjectGroupMove    ProjectGroupOperation = "move"
	ProjectGroupUngroup ProjectGroupOperation = "ungroup"
)

// ProjectGroupsRequest anchors the operation to a listed workspace on the selected host.
// Writes identify the catalog the user saw. Removing membership has its own operation so a
// missing destination can never turn a move into an ungroup.
type ProjectGroupsRequest struct {
	Kind        PaneHostKind          `json:"kind"`
	WorkspaceID PaneWorkspaceID       `json:"workspace_id"`
	Op          ProjectGroupOperation `json:"op"`
	Revision    string                `json:"revision,omitempty"`
	GroupID     ProjectGroupID        `json:"group_id,omitempty"`
	ParentID    ProjectGroupID        `json:"parent_id,omitempty"`
	ProjectID   WorkspaceProjectID    `json:"project_id,omitempty"`
	Name        string                `json:"name,omitempty"`
	Confirm     bool                  `json:"confirm,omitempty"`
}

// WorkspaceProjectGroup includes empty groups. Path is a display breadcrumb, never a selector.
type WorkspaceProjectGroup struct {
	ID           ProjectGroupID `json:"id"`
	Name         string         `json:"name"`
	Path         string         `json:"path"`
	ParentID     ProjectGroupID `json:"parent_id,omitempty"`
	CanDelete    bool           `json:"can_delete"`
	ProjectCount int            `json:"project_count"`
}

// WorkspaceProject describes a project that can be moved in the native host catalog.
type WorkspaceProject struct {
	ID      WorkspaceProjectID `json:"id"`
	Name    string             `json:"name"`
	Path    string             `json:"path"`
	GroupID ProjectGroupID     `json:"group_id,omitempty"`
}

// ProjectGroupsResult is a fresh inventory in host order, including after a write.
type ProjectGroupsResult struct {
	Revision       string                  `json:"revision"`
	Groups         []WorkspaceProjectGroup `json:"groups"`
	Projects       []WorkspaceProject      `json:"projects"`
	ChangedGroupID ProjectGroupID          `json:"changed_group_id,omitempty"`
}
