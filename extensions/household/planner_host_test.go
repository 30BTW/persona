package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

type menuHost struct {
	*exttest.Host
	t *testing.T
}

func newMenuHost(t *testing.T, dir string) menuHost {
	t.Helper()
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program()), func(p *wire.InitializeParams) {
		p.Extension.DataDir = dir
		p.Plugin.DataDir = dir
		p.Hub.Timezone = "UTC"
	})
	return menuHost{h, t}
}

func (h menuHost) read(name, raw string) string {
	h.t.Helper()
	var out wire.MCPToolCallResult
	if err := h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: wire.MCPToolName(name), Args: wire.MCPToolArguments(raw)}, &out); err != nil {
		h.t.Fatal(err)
	}
	if !json.Valid([]byte(out.Text)) {
		h.t.Fatal("expected structured output")
	}
	return out.Text
}

func (h menuHost) approve(name, raw, id string) (string, string) {
	h.t.Helper()
	var approval wire.MCPToolDescribeResult
	args := wire.MCPToolArguments(raw)
	if err := h.Call("mcp_tools.describe", wire.MCPToolCallParams{Contribution: wire.MCPToolName(name), Args: args}, &approval); err != nil {
		h.t.Fatal(err)
	}
	if strings.TrimSpace(approval.Summary) == "" {
		h.t.Fatal("missing approval")
	}
	var receipt wire.MCPToolCallResult
	if err := h.Call("mcp_tools.do", wire.MCPToolDoParams{Contribution: wire.MCPToolName(name), RequestID: wire.MCPToolRequestID(id), Args: args}, &receipt); err != nil {
		h.t.Fatal(err)
	}
	return approval.Summary, receipt.Text
}

func (h menuHost) create(raw, id string) string {
	h.t.Helper()
	_, out := h.approve("household_save", raw, id)
	var row struct{ Record struct{ ID string } }
	if err := json.Unmarshal([]byte(out), &row); err != nil || row.Record.ID == "" {
		h.t.Fatal(err, out)
	}
	return row.Record.ID
}

func TestHouseholdMenuPublishedSchemaMatchesStdio(t *testing.T) {
	var response struct {
		Result struct {
			Tools []struct {
				Name        string
				InputSchema struct{ Properties map[string]map[string]any }
				Annotations struct{ ReadOnlyHint bool }
			}
		}
	}
	var out bytes.Buffer
	handled, err := dispatch([]string{"mcp", "--data", t.TempDir()}, strings.NewReader(`{"jsonrpc":"2.0","method":"tools/list","params":{},"id":1}`+"\n"), &out)
	if err != nil || !handled {
		t.Fatal(handled, err)
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	published := map[string]map[string]any{}
	for _, tool := range parseManifest(t).Contributes.MCPTools {
		if tool.ID != "household_meal_suggest" && tool.ID != "household_meal_update" {
			continue
		}
		var schema struct{ Properties map[string]map[string]any }
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		published[tool.ID] = schema.Properties["menu"]
	}
	seen := 0
	for _, tool := range response.Result.Tools {
		saved, ok := published[tool.Name]
		if !ok {
			continue
		}
		seen++
		menu := tool.InputSchema.Properties["menu"]
		help, _ := menu["description"].(string)
		if strings.TrimSpace(help) == "" || !reflect.DeepEqual(menu, saved) || tool.Annotations.ReadOnlyHint != (tool.Name == "household_meal_suggest") {
			t.Fatal(tool.Name, menu)
		}
	}
	if seen != 2 || !reflect.DeepEqual(published["household_meal_suggest"], published["household_meal_update"]) {
		t.Fatal("preview and approval disagree on the menu")
	}
}

func TestHouseholdMenuFromHostDiscoveryToReopen(t *testing.T) {
	dir := t.TempDir()
	var request, receipt, day, recipe string
	const preview = "household_meal_suggest"
	const update = "household_meal_update"
	t.Run("first session", func(t *testing.T) {
		h := newMenuHost(t, dir)
		item := h.create(`{"type":"item","title":"Beans","values":{"qty":0.75,"unit":"kg","note":"private shelf"}}`, "item")
		recipe = h.create(fmt.Sprintf(`{"type":"recipe","title":"Stew","values":{"needs":[%q],"minutes":15}}`, item), "recipe")
		read := h.read(preview, fmt.Sprintf(`{"recipe_id":%q}`, recipe))
		var sheet struct{ Revision string }
		if err := json.Unmarshal([]byte(read), &sheet); err != nil {
			t.Fatal(err)
		}
		h.approve(update, fmt.Sprintf(`{"action":"set_amounts","recipe_id":%q,"revision":%q,"ingredients":[{"item_id":%q,"unit":"kg","amount":0.25}]}`, recipe, sheet.Revision, item), "portions")
		day = time.Now().UTC().AddDate(0, 0, 2).Format(time.DateOnly)
		menu := fmt.Sprintf(`{"slots":[{"date":%q,"slot":"dinner"}],"max_minutes":20,"recipe_ids":[%q]}`, day, recipe)
		var plan struct {
			Revision  string
			CanSave   bool `json:"can_save"`
			Proposals []struct{ Recipe string }
		}
		text := h.read(preview, `{"menu":`+menu+`}`)
		if err := json.Unmarshal([]byte(text), &plan); err != nil || !plan.CanSave || len(plan.Proposals) != 1 || plan.Proposals[0].Recipe != "Stew" || strings.Contains(text, "private shelf") {
			t.Fatal(text, err)
		}
		request = fmt.Sprintf(`{"action":"schedule","menu":%s,"revision":%q}`, menu, plan.Revision)
		before := h.read("household_list", `{"type":"meal"}`)
		var rejected wire.MCPToolCallResult
		if err := h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: update, Args: wire.MCPToolArguments(request)}, &rejected); err == nil {
			t.Fatal("read method accepted a write")
		}
		if after := h.read("household_list", `{"type":"meal"}`); after != before {
			t.Fatal("read scheduled a meal")
		}
		summary, out := h.approve(update, request, "dinner")
		if !strings.Contains(summary, "Stew") || !strings.Contains(summary, day) || strings.Contains(summary, "private shelf") {
			t.Fatal(summary)
		}
		receipt = out
	})
	if t.Failed() {
		return
	}
	t.Run("reopened", func(t *testing.T) {
		h := newMenuHost(t, dir)
		var replay wire.MCPToolCallResult
		if err := h.Call("mcp_tools.do", wire.MCPToolDoParams{Contribution: update, Args: wire.MCPToolArguments(request), RequestID: "dinner"}, &replay); err != nil || replay.Text != receipt {
			t.Fatal(err, replay)
		}
		raw := h.read("household_list", `{"type":"meal"}`)
		if strings.Count(raw, recipe) != 1 || !strings.Contains(raw, day) {
			t.Fatal(raw)
		}
		if stock := h.read("household_list", `{"type":"item"}`); !strings.Contains(stock, "0.75") {
			t.Fatal(stock)
		}
	})
}
