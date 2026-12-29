package botcard

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestParseContentCard2UserDSL(t *testing.T) {
	mentions := []Mention{{Key: "@_user_1", ID: UserID{OpenID: "ou_example_alice"}, Name: "Alice"}}

	innerCard := map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"title":    map[string]any{"tag": "plain_text", "content": "Deploy Summary"},
			"subtitle": map[string]any{"tag": "plain_text", "content": "Production Cluster"},
		},
		"body": map[string]any{
			"elements": []any{
				map[string]any{
					"tag":     "markdown",
					"content": `<font color='green'>Healthy</font> <at id="ou_example_alice" mention_key="@_user_1"></at>please review`,
				},
			},
		},
	}
	innerBytes, err := json.Marshal(innerCard)
	if err != nil {
		t.Fatal(err)
	}

	outerBytes, err := json.Marshal(map[string]any{
		"user_dsl": string(innerBytes),
	})
	if err != nil {
		t.Fatal(err)
	}

	got := ParseContent("interactive", string(outerBytes), mentions).Text
	want := cardLabel + " Deploy Summary\nProduction Cluster\nHealthy @Alice please review"
	if got != want {
		t.Fatalf("user_dsl single-layer unwrap:\ngot  %q\nwant %q", got, want)
	}

	// Single-layer limit: a nested user_dsl inside user_dsl must not recurse a second layer.
	doubleWrapped, err := json.Marshal(map[string]any{
		"user_dsl": string(outerBytes),
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotDouble := ParseContent("interactive", string(doubleWrapped), mentions).Text; gotDouble != cardLabel {
		t.Fatalf("nested user_dsl must not unwrap past 1 layer: got %q, want %q", gotDouble, cardLabel)
	}

	// Malformed user_dsl falls back cleanly to outer structured content when present, or cardLabel.
	malformedWithOuter := `{"user_dsl":"{broken","header":{"title":{"tag":"plain_text","content":"Outer Title"}}}`
	if gotOuter := ParseContent("interactive", malformedWithOuter, nil).Text; gotOuter != cardLabel+" Outer Title" {
		t.Fatalf("malformed user_dsl with outer header: got %q", gotOuter)
	}
	if gotBare := ParseContent("interactive", `{"user_dsl":"{broken"}`, nil).Text; gotBare != cardLabel {
		t.Fatalf("malformed user_dsl alone: got %q, want %q", gotBare, cardLabel)
	}
}

func TestParseContentCard2ReadingOrderTableAndButton(t *testing.T) {
	// Deliberately put body before header in JSON key order to prove deterministic reading order.
	cardJSON := `{
		"schema": "2.0",
		"body": {
			"elements": [
				{"tag": "markdown", "content": "Release checks passed."},
				{
					"tag": "table",
					"columns": [
						{"name": "service", "display_name": "Service", "data_type": "text"},
						{"name": "owner", "display_name": "Owner", "data_type": "persons"},
						{
							"name": "severity",
							"display_name": "Severity",
							"data_type": "options",
							"options": [
								{"name": "opt_p0", "text": "P0 | Critical"},
								{"name": "opt_p1", "text": "P1"}
							]
						},
						{"name": "labels", "display_name": "Labels", "data_type": "options"}
					],
					"rows": [
						{
							"service": "api | gateway\nprimary",
							"owner": ["ou_secret_person_1", "on_secret_union_2"],
							"severity": "opt_p0",
							"labels": [{"text": "prod", "color": "blue"}, {"text": "edge | west", "color": "green"}]
						},
						{
							"service": "worker",
							"owner": ["ou_secret_person_3"],
							"severity": ["opt_p1"],
							"labels": [{"text": "batch"}]
						}
					]
				},
				{
					"tag": "button",
					"text": {"tag": "plain_text", "content": "Open Dashboard"},
					"behaviors": [{"type": "open_url", "default_url": "https://example.com/dashboard"}]
				},
				{
					"tag": "div",
					"text": {"tag": "lark_md", "content": "See details"},
					"extra": {
						"tag": "button",
						"text": {"tag": "plain_text", "content": "Docs"},
						"multi_url": {"url": "https://example.com/docs"}
					}
				}
			]
		},
		"header": {
			"subtitle": {"tag": "plain_text", "content": "Build 42"},
			"title": {"tag": "plain_text", "content": "Incident Digest"}
		}
	}`

	got := ParseContent("interactive", cardJSON, nil).Text
	want := strings.Join([]string{
		cardLabel + " Incident Digest",
		"Build 42",
		"Release checks passed.",
		"Service | Severity | Labels",
		`api \| gateway primary | P0 \| Critical | prod, edge \| west`,
		"worker | P1 | batch",
		"Open Dashboard (https://example.com/dashboard)",
		"See details",
		"Docs (https://example.com/docs)",
	}, "\n")
	if got != want {
		t.Fatalf("Card 2.0 reading order & table:\ngot:\n%s\nwant:\n%s", got, want)
	}
	for _, secret := range []string{"ou_secret_person_1", "on_secret_union_2", "ou_secret_person_3", "Owner"} {
		if strings.Contains(got, secret) {
			t.Fatalf("persons column leaked %q in output:\n%s", secret, got)
		}
	}
}

func TestParseContentCard2TableColumnCapAndPersonsOnly(t *testing.T) {
	cols := make([]any, 0, 55)
	row := map[string]any{}
	for i := range 55 {
		name := fmt.Sprintf("col_%02d", i)
		cols = append(cols, map[string]any{
			"name":         name,
			"display_name": fmt.Sprintf("H%02d", i),
			"data_type":    "text",
		})
		row[name] = fmt.Sprintf("V%02d", i)
	}
	raw, err := json.Marshal(map[string]any{
		"schema": "2.0",
		"body": map[string]any{
			"elements": []any{
				map[string]any{
					"tag":     "table",
					"columns": cols,
					"rows":    []any{row},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := ParseContent("interactive", string(raw), nil).Text
	if !strings.Contains(got, "H49") || !strings.Contains(got, "V49") {
		t.Fatalf("expected column 49 (within cap 50) to be included:\n%s", got)
	}
	for _, dropped := range []string{"H50", "V50", "H54", "V54"} {
		if strings.Contains(got, dropped) {
			t.Fatalf("column past cap 50 leaked %q:\n%s", dropped, got)
		}
	}

	personsOnly := `{"schema":"2.0","body":{"elements":[{"tag":"table","columns":[{"name":"p","display_name":"People","data_type":"persons"}],"rows":[{"p":["ou_private_id"]}]}]}}`
	if gotPersons := ParseContent("interactive", personsOnly, nil).Text; gotPersons != cardLabel {
		t.Fatalf("persons-only table: got %q, want %q", gotPersons, cardLabel)
	}
}

func TestParseContentCard2FontStrippingLinksAndMentions(t *testing.T) {
	mentions := []Mention{
		{Key: "@_user_1", ID: UserID{OpenID: "ou_alice"}, Name: "Alice"},
		{Key: "@_user_2", ID: UserID{OpenID: "ou_bob"}, Name: "Bob"},
	}
	cases := []struct {
		name     string
		content  string
		mentions []Mention
		want     string
	}{
		{
			name: "font tags stripped including nested and mixed case",
			content: `{"schema":"2.0","header":{"title":{"tag":"plain_text","content":"<FONT color='red'>Alert</FONT>"}},` +
				`"body":{"elements":[{"tag":"markdown","content":"<font color='red'><font size='14'>Critical</font></font> <font color=\"blue\">issue</font>"}]}}`,
			want: cardLabel + " Alert\nCritical issue",
		},
		{
			name:     "at tag with mention_key resolved without gluing adjacent words",
			content:  `{"schema":"2.0","body":{"elements":[{"tag":"markdown","content":"Hello<at id=\"ou_alice\" mention_key=\"@_user_1\"></at>please check <at mention_key=\"@_user_2\"/>now and <at id=\"all\"></at>today"}]}}`,
			mentions: mentions,
			want:     cardLabel + " Hello @Alice please check @Bob now and @所有人 today", // i18n-ignore: existing Feishu at-all rendering
		},
		{
			name:    "at tag without mentions keeps mention_key without gluing",
			content: `{"schema":"2.0","body":{"elements":[{"tag":"markdown","content":"Ping <at id=\"ou_unknown\" mention_key=\"@_user_1\"></at>2026 and <at mention_key=\"@_user_2\"></at>, thanks"}]}}`,
			want:    cardLabel + " Ping @_user_1 2026 and @_user_2, thanks",
		},
		{
			name:     "inline a link and 2D array mention spacing",
			content:  `{"schema":"2.0","body":{"elements":[[{"tag":"at","user_id":"@_user_1"},{"tag":"text","text":"reviewed "},{"tag":"a","text":"PR","href":"https://example.com/pr/1"}]]}}`,
			mentions: mentions,
			want:     cardLabel + " @Alice reviewed PR (https://example.com/pr/1)",
		},
		{
			name:    "malformed and empty interactive payloads keep exact fallback",
			content: `not-json`,
			want:    cardLabel,
		},
		{
			name:    "empty schema 2.0 card returns cardLabel",
			content: `{"schema":"2.0","body":{"elements":[]}}`,
			want:    cardLabel,
		},
		{
			name:     "Format A regression preserved with markdown links and at nodes",
			content:  `{"title":"Format A","elements":[[{"tag":"a","href":"https://example.com/a","text":"Link"},{"tag":"text","text":" for "},{"tag":"at","user_id":"@_user_1"}]]}`,
			mentions: mentions,
			want:     cardLabel + " Format A\n[Link](https://example.com/a) for @Alice",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseContent("interactive", tc.content, tc.mentions).Text; got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestRapidCardTextParseContent(t *testing.T) {
	fontTagCheck := regexp.MustCompile(`(?i)<font\b[^<>]*>|</font\s*>`)
	mentions := []Mention{
		{Key: "@_user_1", ID: UserID{OpenID: "ou_rapid_1"}, Name: "Alice"},
		{Key: "@_user_2", ID: UserID{OpenID: "ou_rapid_2"}, Name: "Bob"},
	}

	rapid.Check(t, func(rt *rapid.T) {
		const (
			personSentinel = "ou_rapid_redacted_person_sentinel"
			colCapSentinel = "col_over_50_sentinel_val"
			depthSentinel  = "depth_over_12_sentinel_val"
		)

		genString := func(label string) string {
			base := rapid.StringMatching(`[A-Za-z0-9 _|:.,!?/-]{0,16}`).Draw(rt, label+"_base")
			switch rapid.IntRange(0, 4).Draw(rt, label+"_wrap") {
			case 0:
				return base
			case 1:
				return `<font color="red">` + base + `</font>`
			case 2:
				return `<FONT size='12'><font color='blue'>` + base + `</font></FONT>`
			case 3:
				return base + `<at id="ou_rapid_1" mention_key="@_user_1"></at>` + base
			default:
				return `<fo<font>nt color="x">` + base + `</fo</font>nt>`
			}
		}

		// Build a table that may exceed 50 columns and include persons & options columns.
		buildTable := func(prefix string) map[string]any {
			numCols := rapid.IntRange(1, 60).Draw(rt, prefix+"_cols")
			cols := make([]any, 0, numCols)
			row := map[string]any{}
			for i := range numCols {
				name := fmt.Sprintf("c%d", i)
				kind := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("%s_k%d", prefix, i))
				if i >= maxTableColumns {
					cols = append(cols, map[string]any{
						"name":         name,
						"display_name": colCapSentinel,
						"data_type":    "text",
					})
					row[name] = colCapSentinel
					continue
				}
				switch kind {
				case 0: // text
					cols = append(cols, map[string]any{
						"name":         name,
						"display_name": genString(fmt.Sprintf("%s_h%d", prefix, i)),
						"data_type":    "text",
					})
					row[name] = genString(fmt.Sprintf("%s_v%d", prefix, i))
				case 1: // persons (must never leak)
					cols = append(cols, map[string]any{
						"name":         name,
						"display_name": "Persons",
						"data_type":    "persons",
					})
					row[name] = []any{personSentinel}
				case 2: // options
					optKey := fmt.Sprintf("opt_%d", i)
					cols = append(cols, map[string]any{
						"name":         name,
						"display_name": genString(fmt.Sprintf("%s_oh%d", prefix, i)),
						"data_type":    "options",
						"options": []any{
							map[string]any{"name": optKey, "text": genString(fmt.Sprintf("%s_ol%d", prefix, i))},
						},
					})
					if rapid.Bool().Draw(rt, fmt.Sprintf("%s_optstruct_%d", prefix, i)) {
						row[name] = []any{map[string]any{"text": genString(fmt.Sprintf("%s_os%d", prefix, i))}}
					} else {
						row[name] = []any{optKey}
					}
				}
			}
			return map[string]any{
				"tag":     "table",
				"columns": cols,
				"rows":    []any{row},
			}
		}

		// Build a nested element tree that can exceed maxCardWalkDepth (12).
		var buildElem func(depth, maxDepth int, prefix string) any
		buildElem = func(depth, maxDepth int, prefix string) any {
			if depth >= maxDepth {
				content := genString(prefix + "_leaf")
				if depth > maxCardWalkDepth {
					content = depthSentinel
				}
				return map[string]any{"tag": "markdown", "content": content}
			}
			switch rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("%s_node_%d", prefix, depth)) {
			case 0:
				return map[string]any{
					"tag":     "column_set",
					"columns": []any{map[string]any{"tag": "column", "elements": []any{buildElem(depth+2, maxDepth, prefix)}}},
				}
			case 1:
				return map[string]any{
					"tag":      "collapsible_panel",
					"header":   map[string]any{"title": map[string]any{"content": genString(prefix + "_ph")}},
					"elements": []any{buildElem(depth+1, maxDepth, prefix)},
				}
			case 2:
				return buildTable(fmt.Sprintf("%s_t%d", prefix, depth))
			case 3:
				return map[string]any{
					"tag":       "button",
					"text":      map[string]any{"content": genString(prefix + "_btn")},
					"behaviors": []any{map[string]any{"type": "open_url", "default_url": "https://example.com/item"}},
				}
			default:
				return []any{
					map[string]any{"tag": "at", "mention_key": "@_user_1"},
					map[string]any{"tag": "text", "text": genString(prefix + "_inl")},
					map[string]any{"tag": "a", "text": genString(prefix + "_lnk"), "href": "https://example.com/link"},
				}
			}
		}

		// Build deeply nested chain strictly past depth 12 to assert depth cap enforcement.
		buildDeepChain := func(totalDepth int) map[string]any {
			cur := map[string]any{"tag": "markdown", "content": depthSentinel}
			for range totalDepth {
				cur = map[string]any{"tag": "column", "elements": []any{cur}}
			}
			return cur
		}

		var payload any
		shape := rapid.IntRange(0, 3).Draw(rt, "shape")
		switch shape {
		case 0: // Card 2.0 with deep chain + table + header
			elems := []any{
				buildElem(2, rapid.IntRange(2, 8).Draw(rt, "treeDepth"), "e0"),
				buildTable("t_root"),
			}
			if rapid.Bool().Draw(rt, "includeDeep") {
				elems = append(elems, buildDeepChain(rapid.IntRange(maxCardWalkDepth+1, maxCardWalkDepth+4).Draw(rt, "deepLen")))
			}
			payload = map[string]any{
				"schema": "2.0",
				"header": map[string]any{
					"title":    map[string]any{"content": genString("hdr_title")},
					"subtitle": map[string]any{"content": genString("hdr_sub")},
				},
				"body": map[string]any{"elements": elems},
			}
		case 1: // Format A card with font/at tags
			payload = map[string]any{
				"title": genString("fmtA_title"),
				"elements": []any{
					[]any{
						map[string]any{"tag": "text", "text": genString("fmtA_t")},
						map[string]any{"tag": "at", "user_id": "@_user_2"},
					},
				},
			}
		case 2: // Arbitrary nested fallback map with font tags & embedded table
			payload = map[string]any{
				"z": map[string]any{"text": genString("fb_z")},
				"a": map[string]any{"content": genString("fb_a")},
				"m": buildTable("fb_t"),
			}
		default: // Malformed or empty string
			raw := rapid.SampledFrom([]string{"", "{", "null", "{}", `{"user_dsl":"{"}`}).Draw(rt, "malformed")
			got1 := ParseContent("interactive", raw, mentions).Text
			got2 := ParseContent("interactive", raw, mentions).Text
			if got1 != cardLabel || got2 != cardLabel {
				rt.Fatalf("malformed %q: got %q / %q, want %q", raw, got1, got2, cardLabel)
			}
			return
		}

		rawBytes, err := json.Marshal(payload)
		if err != nil {
			rt.Fatal(err)
		}
		raw := string(rawBytes)

		// Optionally wrap in 1 layer of user_dsl.
		if rapid.Bool().Draw(rt, "wrapUserDSL") {
			wrapped, err := json.Marshal(map[string]any{"user_dsl": raw})
			if err != nil {
				rt.Fatal(err)
			}
			raw = string(wrapped)
		}

		got1 := ParseContent("interactive", raw, mentions).Text
		got2 := ParseContent("interactive", raw, mentions).Text
		if got1 != got2 {
			rt.Fatalf("non-deterministic output:\n1: %q\n2: %q\ninput: %s", got1, got2, raw)
		}
		if !strings.HasPrefix(got1, cardLabel) {
			rt.Fatalf("output missing cardLabel prefix: %q", got1)
		}
		if fontTagCheck.MatchString(got1) {
			rt.Fatalf("unstripped <font> tag in output: %q\ninput: %s", got1, raw)
		}
		if strings.Contains(got1, personSentinel) {
			rt.Fatalf("persons column sentinel leaked: %q\ninput: %s", got1, raw)
		}
		if strings.Contains(got1, colCapSentinel) {
			rt.Fatalf("column past cap 50 leaked: %q\ninput: %s", got1, raw)
		}
		if strings.Contains(got1, depthSentinel) {
			rt.Fatalf("content deeper than maxCardWalkDepth leaked: %q\ninput: %s", got1, raw)
		}
	})
}
