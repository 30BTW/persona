package local

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/rpc"
)

type dirtyRefusalData struct {
	Delivered string `json:"delivered"`
	Dirty     int    `json:"dirty"`
}

type unmergedRefusalData struct {
	Delivered  string `json:"delivered"`
	MainBranch string `json:"main_branch"`
	Unmerged   int    `json:"unmerged"`
}

type desktopAppRefusalData struct {
	Delivered  string `json:"delivered"`
	DesktopApp string `json:"desktop_app"`
}

func refusalError(code, message string, data any) error {
	raw, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: raw}
}
