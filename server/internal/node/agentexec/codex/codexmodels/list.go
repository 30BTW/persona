package codexmodels

import (
	"encoding/json"
	"errors"
	"io"

	"github.com/nwverse/persona/server/internal/node/agentexec/catalogsupport"
	"github.com/nwverse/persona/server/internal/proto"
)

// List asks a codex app-server (JSON-RPC over stdio) for model/list, page by page; hidden models are left out as its
// own picker does.
func List(w io.Writer, r io.Reader) ([]proto.AgentModel, error) {
	lines := make(chan []byte)
	readErr := make(chan error, 1)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		readErr <- catalogsupport.JSONLines(r, func(line []byte) (bool, error) {
			select {
			case lines <- append([]byte(nil), line...):
				return false, nil
			case <-stop:
				return true, nil
			}
		})
		close(lines)
	}()
	call := func(id int, method string, params json.RawMessage, into any) error {
		b, _ := json.Marshal(struct {
			ID      int             `json:"id"`
			JSONRPC string          `json:"jsonrpc"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}{id, "2.0", method, params})
		if _, err := w.Write(append(b, '\n')); err != nil {
			return err
		}
		for line := range lines {
			var msg struct {
				ID     *int            `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(line, &msg) != nil || msg.ID == nil || *msg.ID != id || msg.Method != "" {
				continue // a notification, or a request of the server's: nothing this asks for
			}
			if msg.Error != nil {
				return errors.New(msg.Error.Message)
			}
			if into == nil {
				return nil
			}
			return json.Unmarshal(msg.Result, into)
		}
		if err := <-readErr; err != nil {
			return err
		}
		return io.ErrUnexpectedEOF
	}
	if err := call(1, "initialize", json.RawMessage(`{"clientInfo":{"name":"persona","title":"Persona","version":"1"}}`), nil); err != nil {
		return nil, err
	}
	if _, err := w.Write([]byte(`{"jsonrpc":"2.0","method":"initialized"}` + "\n")); err != nil {
		return nil, err
	}
	var out []proto.AgentModel
	cursor := ""
	for page := 0; page < 20; page++ {
		params, _ := json.Marshal(struct {
			Cursor string `json:"cursor,omitempty"`
		}{cursor})
		var res struct {
			Data []struct {
				Model         string              `json:"model"`
				ID            string              `json:"id"`
				DisplayName   string              `json:"displayName"`
				Description   string              `json:"description"`
				Hidden        bool                `json:"hidden"`
				IsDefault     bool                `json:"isDefault"`
				DefaultEffort string              `json:"defaultReasoningEffort"`
				ServiceTiers  []proto.ServiceTier `json:"serviceTiers"`
				Efforts       []struct {
					Effort string `json:"reasoningEffort"`
				} `json:"supportedReasoningEfforts"`
			} `json:"data"`
			NextCursor *string `json:"nextCursor"`
		}
		if err := call(2+page, "model/list", params, &res); err != nil {
			return nil, err
		}
		for _, m := range res.Data {
			id := m.Model // what -m / thread/start take; id names the preset
			if id == "" {
				id = m.ID
			}
			if m.Hidden || id == "" {
				continue
			}
			a := proto.AgentModel{ID: id, Name: m.DisplayName, Description: m.Description, Default: m.IsDefault, DefaultEffort: m.DefaultEffort, ServiceTiers: m.ServiceTiers}
			if a.Name == "" {
				a.Name = id
			}
			for _, e := range m.Efforts {
				if e.Effort != "" {
					a.Efforts = append(a.Efforts, e.Effort)
				}
			}
			if len(a.Efforts) == 0 && a.DefaultEffort == "none" { // a model that takes no level (a gateway catalog's) has no default one
				a.DefaultEffort = ""
			}
			out = append(out, a)
		}
		if res.NextCursor == nil || *res.NextCursor == "" {
			break
		}
		cursor = *res.NextCursor
	}
	if out == nil {
		out = []proto.AgentModel{}
	}
	return out, nil
}
