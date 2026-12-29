package record

import "cmp"

// TaskPlace is the workspace a start's record names for its task: the one its tab opened in (id, label), completed by the
// one recorded before when that is the same task's on the same host. An adopted shell sits in the user's workspace and does
// not move the task there: the task keeps its recorded one, else has none and only the label.
func TaskPlace(id, label, previousID, previousLabel string, adopted, same bool) (workspaceID, workspaceLabel string) {
	switch {
	case adopted && same:
		return previousID, previousLabel
	case adopted:
		return "", label
	case same:
		return cmp.Or(id, previousID), cmp.Or(label, previousLabel)
	}
	return id, label
}
