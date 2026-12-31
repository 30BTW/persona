package record

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"
)

// testdata/record_wire.jsonl was written by the node before the record had groups: what it read (in) and what it stored
// for that (out). A node and a hub of any version since v0.10.1 read the same bytes, so none of them may change.
func TestRecordWireBytes(t *testing.T) {
	f, err := os.Open("testdata/record_wire.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lines, alone := bufio.NewScanner(f), map[string]bool{}
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var sample struct{ Name, In, Out string }
		if err := json.Unmarshal(lines.Bytes(), &sample); err != nil {
			t.Fatal(err)
		}
		if field, only := strings.CutPrefix(sample.Name, "only "); only {
			alone[field] = true
		}
		t.Run(sample.Name, func(t *testing.T) {
			var batch StateBatch
			if err := json.Unmarshal([]byte(`{"s":`+sample.In+`}`), &batch); err != nil {
				t.Fatal(err)
			}
			stored := Saved{session: "s", saved: batch.rows["s"].clone()}
			// As every place that sends or digests a record encodes it: alone and inside a message.
			for want, encoded := range map[string]any{
				sample.Out: stored,
				`{"state":` + sample.Out + `}`: struct {
					State Saved `json:"state"`
				}{stored},
				`{"s":` + sample.Out + `}`: map[string]row{"s": stored.saved},
			} {
				if got, err := json.Marshal(encoded); err != nil || string(got) != want {
					t.Errorf("%T: %v\n got %s\nwant %s", encoded, err, got, want)
				}
			}
			var again row
			if err := json.Unmarshal([]byte(sample.Out), &again); err != nil {
				t.Fatal(err)
			}
			if got, _ := json.Marshal(again); string(got) != sample.Out {
				t.Errorf("read back\n got %s\nwant %s", got, sample.Out)
			}
		})
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	for f := range reflect.TypeFor[wireRow]().Fields() {
		if name := strings.Split(f.Tag.Get("json"), ",")[0]; !alone[name] {
			t.Errorf("no sample of %s alone: add what the node stores for it to testdata/record_wire.jsonl", name)
		}
	}
}

// Every stored field is one field of one group, and what only this node knows is never stored.
func TestRecordGroupsHoldEveryStoredField(t *testing.T) {
	stored, local := map[string]int{}, map[string]bool{"paneRun": true, "orcaBackendWorkspace": true, "contentTaintCleared": true}
	for f := range reflect.TypeFor[wireRow]().Fields() {
		stored[privateName(f.Name)] = 0
	}
	for group := range reflect.TypeFor[row]().Fields() {
		for f := range group.Type.Fields() {
			if _, ok := stored[f.Name]; !ok && !local[f.Name] {
				t.Errorf("%s.%s is not stored", group.Name, f.Name)
			}
			stored[f.Name]++
			if f.IsExported() || f.Anonymous || f.Tag != "" {
				t.Errorf("%s.%s is not a plain private field", group.Name, f.Name)
			}
		}
	}
	for name, groups := range stored {
		if groups != 1 {
			t.Errorf("%s is in %d groups", name, groups)
		}
	}
	var v row
	v.pane.markBackend()
	v.pane.paneRun = new(time.Time)
	v.access.clearTaint()
	got, _ := json.Marshal(v)
	if want, _ := json.Marshal(row{}); !bytes.Equal(got, want) {
		t.Errorf("stored what only this node knows: %s", got)
	}
}

// privateName is the group field of a stored one: MCPPolicy is mcpPolicy, IsMain is isMain.
func privateName(name string) string {
	r := []rune(name)
	for i := range r {
		if i > 0 && i+1 < len(r) && !unicode.IsUpper(r[i+1]) {
			break
		}
		r[i] = unicode.ToLower(r[i])
	}
	return string(r)
}

func TestMalformedRecordLeavesTheRow(t *testing.T) {
	v := row{launch: launchedAt("cl", "/w", time.Time{})}
	if err := json.Unmarshal([]byte(`{"launcher":1,"cwd":"/x"}`), &v); err == nil || v.launch.launcher != "cl" || v.launch.cwd != "/w" {
		t.Errorf("a malformed record: err %v, row %+v", err, v.launch)
	}
}
