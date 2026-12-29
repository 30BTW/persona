package codexmodels_test

import (
	"bufio"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodels"
)

// fakeModelServer answers like codex app-server: initialize, then model/list in two pages, with a notification and a
// request of its own in between.
func fakeModelServer(t *testing.T, in io.Reader, out io.WriteCloser) {
	t.Helper()
	defer out.Close()
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		var req struct {
			ID     *int           `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || req.ID == nil {
			continue
		}
		reply := func(result string) {
			io.WriteString(out, `{"jsonrpc":"2.0","method":"thread/status","params":{}}`+"\n")
			io.WriteString(out, `{"jsonrpc":"2.0","id":99,"method":"account/refresh","params":{}}`+"\n")
			b, _ := json.Marshal(*req.ID)
			io.WriteString(out, `{"jsonrpc":"2.0","id":`+string(b)+`,"result":`+result+"}\n")
		}
		switch {
		case req.Method == "initialize":
			reply(`{"userAgent":"codex"}`)
		case req.Method == "model/list" && req.Params["cursor"] == nil:
			reply(`{"data":[{"id":"preset-a","model":"model-a","displayName":"Model A","description":"default one","isDefault":true,"hidden":false,` +
				`"defaultReasoningEffort":"medium","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"medium"},{"reasoningEffort":"high"}],` +
				`"serviceTiers":[{"id":"priority","name":"Fast","description":"Increased usage"}]},` +
				`{"id":"old","model":"old","displayName":"Old","hidden":true}],"nextCursor":"p2"}`)
		case req.Method == "model/list" && req.Params["cursor"] == "p2":
			reply(`{"data":[{"id":"gateway/model-b","model":"gateway/model-b","displayName":"","hidden":false,` +
				`"defaultReasoningEffort":"none","supportedReasoningEfforts":[]}],"nextCursor":null}`)
		default:
			io.WriteString(out, `{"jsonrpc":"2.0","id":1,"error":{"message":"unexpected"}}`+"\n")
		}
	}
}

func TestCodexModelListPagesAndHides(t *testing.T) {
	toServer, fromClient := io.Pipe()
	fromServer, toClient := io.Pipe()
	go fakeModelServer(t, toServer, toClient)
	got, err := codexmodels.List(fromClient, fromServer)
	fromClient.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	a, b := got[0], got[1]
	if a.ID != "model-a" || a.Name != "Model A" || !a.Default || a.DefaultEffort != "medium" || !slices.Equal(a.Efforts, []string{"low", "medium", "high"}) {
		t.Fatalf("first %+v", a)
	}
	raw, _ := json.Marshal(a)
	if !strings.Contains(string(raw), `"service_tiers":[{"id":"priority","name":"Fast","description":"Increased usage"}]`) {
		t.Fatalf("first lost its native speed choices: %s", raw)
	}
	// A model that takes no level (a gateway catalog's) offers none, and no default one either.
	if b.ID != "gateway/model-b" || b.Name != "gateway/model-b" || b.Default || len(b.Efforts) != 0 || b.DefaultEffort != "" {
		t.Fatalf("second %+v", b)
	}
}
