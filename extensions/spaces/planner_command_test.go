package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every request goes through dispatch and reopens the same isolated store.
// A host may restart the stdio process between discovery and a later read.
type spacePlannerCLI struct {
	t   *testing.T
	dir string
}

func (c spacePlannerCLI) request(method string, params any) json.RawMessage {
	c.t.Helper()
	input, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params, "id": 123})
	if err != nil {
		c.t.Fatal(err)
	}
	var out bytes.Buffer
	handled, err := dispatch([]string{"mcp", "--data", c.dir}, bytes.NewReader(append(input, '\n')), &out)
	if !handled || err != nil {
		c.t.Fatal(handled, err)
	}
	var response struct {
		ID     int
		Result json.RawMessage
		Error  json.RawMessage
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil || response.ID != 123 || response.Error != nil {
		c.t.Fatalf("invalid reply %q, %v", out.String(), err)
	}
	return response.Result
}

func (c spacePlannerCLI) call(name string, args map[string]any, rejected bool) map[string]any {
	c.t.Helper()
	var result struct {
		IsError           bool
		Content           []struct{ Text string }
		StructuredContent map[string]any
	}
	data := c.request("tools/call", map[string]any{"name": name, "arguments": args})
	if err := json.Unmarshal(data, &result); err != nil || result.IsError != rejected || len(result.Content) != 1 {
		c.t.Fatalf("%s: %s %v", name, data, err)
	}
	if rejected {
		if result.StructuredContent != nil || result.Content[0].Text == "" {
			c.t.Fatal("ambiguous failure")
		}
		return nil
	}
	if result.StructuredContent == nil || !json.Valid([]byte(result.Content[0].Text)) {
		c.t.Fatal("missing structured reply")
	}
	return result.StructuredContent
}

func TestSubscriptionPlannerFromCommandDiscoveryToReopen(t *testing.T) {
	c := spacePlannerCLI{t, t.TempDir()}
	var tools struct {
		Tools []struct {
			Name        string
			Annotations struct{ ReadOnlyHint, DestructiveHint bool }
			InputSchema struct {
				Properties map[string]struct{ Description string }
			}
		}
	}
	if err := json.Unmarshal(c.request("tools/list", map[string]any{}), &tools); err != nil {
		t.Fatal(err)
	}
	const planner = "subscription_plan"
	seen := 0
	for _, tool := range tools.Tools {
		if tool.Name != planner {
			continue
		}
		seen++
		if !tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint {
			t.Fatal(tool)
		}
		for _, key := range []string{"months", "space", "exclude", "history_months", "section", "month", "offset", "revision"} {
			if tool.InputSchema.Properties[key].Description == "" {
				t.Fatal("missing argument help", key)
			}
		}
	}
	if seen != 1 {
		t.Fatal("unexpected tool count", seen)
	}

	// Use a future calendar month so this remains independent of month
	// length or a local date change while running.
	now := time.Now().UTC()
	next := time.Date(now.Year(), now.Month()+2, 12, 12, 0, 0, 0, time.UTC)
	create := func(title string) string {
		return c.call("space_write", map[string]any{"template": "subscription", "name": title}, false)["id"].(string)
	}
	home := create("Family")
	office := create("Work")
	add := func(space string, price float64) string {
		data := map[string]any{"price": price, "renew": next.Format(time.DateOnly), "cycle": "年付", "note": "withheld note", "url": "https://example.com/withheld"}
		return c.call("entity_write", map[string]any{"space": space, "type": "sub", "status": "使用中", "title": "Storage", "values": data}, false)["id"].(string)
	}
	one := add(home, 17.45)
	two := add(office, 120)
	old := func() []byte {
		data, err := os.ReadFile(filepath.Join(c.dir, "spaces.json"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := old()
	c.call(planner, map[string]any{}, true)
	c.call(planner, map[string]any{"space": home, "exclude": []string{two}}, true)
	args := map[string]any{"space": home, "exclude": []string{one}, "section": "calendar", "month": next.Format("2006-01")}
	read := c.call(planner, args, false)
	if read["matches"] != 1.0 || read["total"].(map[string]any)["if_others_renew"] != "0" || read["total"].(map[string]any)["active"] != "17.45" {
		t.Fatal(read)
	}
	wire, _ := json.Marshal(read)
	if strings.Contains(string(wire), "withheld") {
		t.Fatal("report exposed notes or management links")
	}
	if !bytes.Equal(before, old()) {
		t.Fatal("a read or a rejected request wrote to the store")
	}

	c.call("entity_write", map[string]any{"space": home, "id": one, "values": map[string]any{"price": 23}}, false)
	args["revision"] = read["revision"]
	c.call(planner, args, true)
	delete(args, "revision")
	if updated := c.call(planner, args, false); updated["total"].(map[string]any)["active"] != "23" {
		t.Fatal(updated)
	}
	if other := c.call(planner, map[string]any{"space": office}, false); other["total"].(map[string]any)["active"] != "120" {
		t.Fatal(other)
	}
}
