package main

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func uiReq(locale string, version int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
}

func withAction(r *ext.UIRequest, action string, st pageState, values map[string]string) *ext.UIRequest {
	req := *r
	req.Action = action
	req.State = ext.EncodeState(st)
	req.Values = values
	return &req
}

func findComp(v *wire.View, match func(wire.Component) bool) *wire.Component {
	if v == nil {
		return nil
	}
	for si := range v.Sections {
		for ii := range v.Sections[si].Items {
			if match(v.Sections[si].Items[ii]) {
				return &v.Sections[si].Items[ii]
			}
		}
	}
	return nil
}

func viewComponentCount(v *wire.View) int {
	n := 0
	if v == nil {
		return 0
	}
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
}

func rowKeys(section wire.Section) []string {
	var keys []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func decodeViewState(t *testing.T, v *wire.View) pageState {
	t.Helper()
	var st pageState
	if err := json.Unmarshal([]byte(v.State), &st); err != nil {
		t.Fatalf("decode view state %q: %v", v.State, err)
	}
	return st
}

func markdownSection(v *wire.View) *wire.Section {
	if v == nil {
		return nil
	}
	for i := range v.Sections {
		switch v.Sections[i].Title {
		case textsFor("en").markdownTitle, textsFor("ja").markdownTitle, textsFor("zh-Hans").markdownTitle:
			return &v.Sections[i]
		}
	}
	return nil
}

func markdownExportText(v *wire.View) (string, *wire.Component) {
	sec := markdownSection(v)
	if sec == nil || len(sec.Items) == 0 {
		return "", nil
	}
	return sec.Items[0].Text, &sec.Items[0]
}

func strPtr(s string) *string { return &s }
