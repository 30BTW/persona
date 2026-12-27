package main

type resource struct {
	GID          string    `json:"gid"`
	Name         string    `json:"name"`
	ResourceType string    `json:"resource_type"`
	Archived     bool      `json:"archived"`
	Workspace    *resource `json:"workspace"`
}

type project struct {
	GID       string    `json:"gid"`
	Name      string    `json:"name"`
	Archived  bool      `json:"archived"`
	Workspace *resource `json:"workspace"`
}

type workspace struct {
	GID            string `json:"gid"`
	Name           string `json:"name"`
	IsOrganization bool   `json:"is_organization"`
}

type task struct {
	GID             string     `json:"gid"`
	Name            string     `json:"name"`
	Notes           string     `json:"notes"`
	Completed       bool       `json:"completed"`
	CompletedAt     string     `json:"completed_at"`
	DueOn           string     `json:"due_on"`
	DueAt           string     `json:"due_at"`
	StartOn         string     `json:"start_on"`
	PermalinkURL    string     `json:"permalink_url"`
	ResourceSubtype string     `json:"resource_subtype"`
	Assignee        *resource  `json:"assignee"`
	Projects        []resource `json:"projects"`
	Workspace       *resource  `json:"workspace"`
}

type nextPage = struct {
	Offset string `json:"offset"`
	URI    string `json:"uri"`
}

type page[T any] struct {
	Data     []T       `json:"data"`
	NextPage *nextPage `json:"next_page"`
}

type textResult struct {
	Text string `json:"text"`
}

type toolsResult struct {
	Tools []tool `json:"tools"`
}

type actionMeta struct {
	Name    string `json:"name"`
	Visible string `json:"visible"`
}

type actionDescription struct {
	Action  actionMeta `json:"action"`
	Summary string     `json:"summary"`
}

type createTaskBody struct {
	Workspace string   `json:"workspace"`
	Assignee  string   `json:"assignee"`
	Name      string   `json:"name"`
	Notes     string   `json:"notes,omitempty"`
	DueOn     string   `json:"due_on,omitempty"`
	Projects  []string `json:"projects,omitempty"`
}

type createTaskRequest struct {
	Data createTaskBody `json:"data"`
}

type completeTaskBody struct {
	Completed bool `json:"completed"`
}

type completeTaskRequest struct {
	Data completeTaskBody `json:"data"`
}
