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

func TestParseContentCard2UnmodeledLabelsAndCompositeKeys(t *testing.T) {
	mentions := []Mention{{Key: "@_user_1", ID: UserID{OpenID: "ou_example_alice"}, Name: "Alice"}}

	cases := []struct {
		name     string
		content  string
		mentions []Mention
		want     string
		forbid   []string
	}{
		{
			name: "overflow single option text extracted instead of bare cardLabel",
			content: `{
				"schema": "2.0",
				"body": {
					"elements": [
						{
							"tag": "overflow",
							"options": [
								{"text": {"tag": "plain_text", "content": "Accept"}, "value": "act_accept"}
							],
							"value": {"content": "secret_callback_payload"}
						}
					]
				}
			}`,
			want:   cardLabel + " Accept",
			forbid: []string{"act_accept", "secret_callback_payload"},
		},
		{
			name: "overflow options and confirm in deterministic reading order",
			content: `{
				"schema": "2.0",
				"body": {
					"elements": [
						{
							"tag": "overflow",
							"confirm": {
								"title": {"tag": "plain_text", "content": "Confirm Action"},
								"text": {"tag": "plain_text", "content": "Apply to <font color='red'>prod</font>?"}
							},
							"options": [
								{"text": {"tag": "plain_text", "content": "Accept"}, "value": "v_accept"},
								{"text": {"tag": "plain_text", "content": "Decline"}, "value": "v_decline"}
							]
						}
					]
				}
			}`,
			want:   cardLabel + " Accept\nDecline\nConfirm Action\nApply to prod?",
			forbid: []string{"v_accept", "v_decline"},
		},
		{
			name: "select_static and multi_select_static placeholder and options",
			content: `{
				"schema": "2.0",
				"body": {
					"elements": [
						{
							"tag": "select_static",
							"name": "env_field",
							"placeholder": {"tag": "plain_text", "content": "Choose environment"},
							"options": [
								{"text": {"tag": "plain_text", "content": "Staging"}, "value": "stg_val"},
								{"text": {"tag": "plain_text", "content": "Production"}, "value": "prod_val"}
							]
						},
						{
							"tag": "multi_select_static",
							"name": "tags_field",
							"placeholder": "Pick labels",
							"options": [
								{"text": {"tag": "plain_text", "content": "Urgent"}, "value": "u_val"}
							]
						}
					]
				}
			}`,
			want:   cardLabel + " Choose environment\nStaging\nProduction\nPick labels\nUrgent",
			forbid: []string{"env_field", "stg_val", "prod_val", "tags_field", "u_val"},
		},
		{
			name: "input label placeholder confirm and img alt",
			content: `{
				"schema": "2.0",
				"body": {
					"elements": [
						{
							"tag": "input",
							"name": "project_input",
							"placeholder": {"tag": "plain_text", "content": "Enter project name"},
							"label": {"tag": "plain_text", "content": "Project Name"},
							"confirm": {
								"title": {"tag": "plain_text", "content": "Submit Form"},
								"text": {"tag": "plain_text", "content": "Notify <at id=\"ou_example_alice\" mention_key=\"@_user_1\"></at>now"}
							}
						},
						{
							"tag": "img",
							"img_key": "img_v2_secret_key",
							"alt": {"tag": "plain_text", "content": "Deployment topology"}
						}
					]
				}
			}`,
			mentions: mentions,
			want:     cardLabel + " Project Name\nEnter project name\nSubmit Form\nNotify @Alice now\nDeployment topology",
			forbid:   []string{"project_input", "img_v2_secret_key"},
		},
		{
			name: "inline 2D array symmetry via isCardContainerNode",
			content: `{
				"schema": "2.0",
				"body": {
					"elements": [[
						{"tag": "text", "text": "Prefix"},
						{
							"tag": "overflow",
							"options": [{"text": {"tag": "plain_text", "content": "Accept"}}]
						},
						{
							"tag": "select_static",
							"placeholder": {"tag": "plain_text", "content": "Pick one"}
						},
						{
							"tag": "input",
							"label": {"tag": "plain_text", "content": "Reason"},
							"placeholder": {"tag": "plain_text", "content": "Optional note"}
						},
						{
							"tag": "img",
							"alt": {"tag": "plain_text", "content": "Diagram"}
						},
						{
							"tag": "button",
							"text": {"tag": "plain_text", "content": "Delete"},
							"confirm": {
								"title": {"tag": "plain_text", "content": "Confirm Delete"},
								"text": {"tag": "plain_text", "content": "Permanent"}
							}
						},
						{
							"tag": "custom_widget",
							"custom_panel": {"content": "Custom Inline Panel"}
						}
					]]
				}
			}`,
			want: strings.Join([]string{
				cardLabel + " Prefix",
				"Accept",
				"Pick one",
				"Reason",
				"Optional note",
				"Diagram",
				"Delete",
				"Confirm Delete",
				"Permanent",
				"Custom Inline Panel",
			}, "\n"),
		},
		{
			name: "unmodeled composite keys sorted deterministically and technical metadata excluded",
			content: `{
				"schema": "2.0",
				"config": {"summary": {"content": "leaked_config"}, "style": {"text": "leaked_config_style"}},
				"card_link": {"url": "https://example.com/root", "title": "leaked_card_link"},
				"body": {
					"elements": [
						{
							"tag": "custom_container",
							"type": {"content": "leaked_type"},
							"name": {"content": "leaked_name"},
							"value": {"content": "leaked_value"},
							"color": {"content": "leaked_color"},
							"width": {"content": "leaked_width"},
							"style": {"text": "leaked_style"},
							"behaviors": [{"type": "callback", "value": {"content": "leaked_behavior"}}],
							"multi_url": {"url": "https://example.com/m", "text": "leaked_multi_url"},
							"icon": {"tag": "standard_icon", "content": "leaked_icon"},
							"persons": [{"content": "ou_leaked_person_list"}],
							"custom_z": {"content": "Zulu Section"},
							"custom_a": [
								{"text": {"tag": "plain_text", "content": "Alpha First"}},
								{"text": {"tag": "plain_text", "content": "Alpha Second"}}
							],
							"custom_table_holder": {
								"tag": "table",
								"columns": [
									{"name": "svc", "display_name": "Service", "data_type": "text"},
									{"name": "owner", "display_name": "Owner", "data_type": "persons"}
								],
								"rows": [
									{"svc": "gateway", "owner": ["ou_secret_nested_person"]}
								]
							}
						},
						{
							"tag": "select_person",
							"options": [{"value": "ou_secret_select_person"}]
						}
					]
				}
			}`,
			want: strings.Join([]string{
				cardLabel + " Alpha First",
				"Alpha Second",
				"Service",
				"gateway",
				"Zulu Section",
			}, "\n"),
			forbid: []string{
				"leaked_config",
				"leaked_config_style",
				"leaked_card_link",
				"leaked_type",
				"leaked_name",
				"leaked_value",
				"leaked_color",
				"leaked_width",
				"leaked_style",
				"leaked_behavior",
				"leaked_multi_url",
				"leaked_icon",
				"ou_leaked_person_list",
				"ou_secret_nested_person",
				"ou_secret_select_person",
				"Owner",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseContent("interactive", tc.content, tc.mentions).Text
			if got != tc.want {
				t.Fatalf("got:\n%q\nwant:\n%q", got, tc.want)
			}
			for _, bad := range tc.forbid {
				if strings.Contains(got, bad) {
					t.Fatalf("forbidden metadata/person %q leaked in %q", bad, got)
				}
			}
		})
	}
}

func TestParseContentFallbackTableNewlines(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
		forbid  []string
	}{
		{
			name: "fallback table preserves header and data row newlines between prose",
			content: `{
				"a": {"content": "Intro note"},
				"m": {
					"tag": "table",
					"columns": [
						{"name": "service", "display_name": "Service", "data_type": "text"},
						{"name": "owner", "display_name": "Owner", "data_type": "persons"},
						{"name": "state", "display_name": "State", "data_type": "text"}
					],
					"rows": [
						{"service": "api", "owner": ["ou_secret_fb_1"], "state": "healthy"},
						{"service": "worker", "owner": ["ou_secret_fb_2"], "state": "degraded"}
					]
				},
				"z": {"text": "Closing note"}
			}`,
			want: strings.Join([]string{
				cardLabel + " Intro note",
				"Service | State",
				"api | healthy",
				"worker | degraded",
				"Closing note",
			}, "\n"),
			forbid: []string{"ou_secret_fb_1", "ou_secret_fb_2", "Owner"},
		},
		{
			name: "fallback headerless single-row table keeps crisp line boundaries",
			content: `{
				"a": {"content": "Before"},
				"m": {
					"tag": "table",
					"columns": [
						{"name": "k", "data_type": "text"},
						{"name": "v", "data_type": "text"}
					],
					"rows": [
						{"k": "region", "v": "us-east"}
					]
				},
				"z": {"text": "After"}
			}`,
			want: cardLabel + " Before\nregion | us-east\nAfter",
		},
		{
			name: "fallback persons-only table produces no blank line or leak",
			content: `{
				"a": {"content": "Before"},
				"m": {
					"tag": "table",
					"columns": [{"name": "who", "display_name": "Who", "data_type": "persons"}],
					"rows": [{"who": ["ou_secret_only"]}]
				},
				"z": {"text": "After"}
			}`,
			want:   cardLabel + " Before After",
			forbid: []string{"ou_secret_only", "Who"},
		},
		{
			name: "fallback consecutive tables stay newline-separated",
			content: `{
				"t1": {
					"tag": "table",
					"columns": [{"name": "k", "display_name": "K1", "data_type": "text"}],
					"rows": [{"k": "V1"}]
				},
				"t2": {
					"tag": "table",
					"columns": [{"name": "k", "display_name": "K2", "data_type": "text"}],
					"rows": [{"k": "V2"}]
				}
			}`,
			want: cardLabel + " K1\nV1\nK2\nV2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseContent("interactive", tc.content, nil).Text
			if got != tc.want {
				t.Fatalf("got:\n%q\nwant:\n%q", got, tc.want)
			}
			for _, bad := range tc.forbid {
				if strings.Contains(got, bad) {
					t.Fatalf("forbidden value %q leaked in %q", bad, got)
				}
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
			personSentinel   = "ou_rapid_redacted_person_sentinel"
			colCapSentinel   = "col_over_50_sentinel_val"
			depthSentinel    = "depth_over_12_sentinel_val"
			metadataSentinel = "meta_technical_secret_sentinel"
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
			switch rapid.IntRange(0, 8).Draw(rt, fmt.Sprintf("%s_node_%d", prefix, depth)) {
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
					"tag":  "button",
					"text": map[string]any{"content": genString(prefix + "_btn")},
					"behaviors": []any{
						map[string]any{"type": "open_url", "default_url": "https://example.com/item"},
						map[string]any{"type": "callback", "value": map[string]any{"content": metadataSentinel}},
					},
					"confirm": map[string]any{
						"title": map[string]any{"content": genString(prefix + "_ct")},
						"text":  map[string]any{"content": genString(prefix + "_cb")},
					},
				}
			case 4:
				return map[string]any{
					"tag": "overflow",
					"options": []any{
						map[string]any{
							"text":  map[string]any{"tag": "plain_text", "content": genString(prefix + "_ov")},
							"value": map[string]any{"content": metadataSentinel},
						},
					},
					"style": map[string]any{"text": metadataSentinel},
				}
			case 5:
				return map[string]any{
					"tag":         "select_static",
					"name":        metadataSentinel,
					"placeholder": map[string]any{"tag": "plain_text", "content": genString(prefix + "_sp")},
					"options": []any{
						map[string]any{"text": map[string]any{"content": genString(prefix + "_so")}, "value": metadataSentinel},
					},
				}
			case 6:
				return map[string]any{
					"tag":         "input",
					"label":       map[string]any{"content": genString(prefix + "_il")},
					"placeholder": map[string]any{"content": genString(prefix + "_ip")},
					"icon":        map[string]any{"content": metadataSentinel},
				}
			case 7:
				return map[string]any{
					"tag":           "custom_box",
					"alt":           map[string]any{"content": genString(prefix + "_alt")},
					"custom_nested": buildElem(depth+1, maxDepth, prefix+"_cn"),
					"multi_url":     map[string]any{"text": metadataSentinel},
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
			for i := range totalDepth {
				if i%2 == 0 {
					cur = map[string]any{"tag": "column", "elements": []any{cur}}
				} else {
					cur = map[string]any{"custom_deep": cur}
				}
			}
			return cur
		}

		var payload any
		shape := rapid.IntRange(0, 3).Draw(rt, "shape")
		switch shape {
		case 0: // Card 2.0 with deep chain + table + header + technical metadata decoys
			elems := []any{
				buildElem(2, rapid.IntRange(2, 8).Draw(rt, "treeDepth"), "e0"),
				buildTable("t_root"),
			}
			if rapid.Bool().Draw(rt, "includeDeep") {
				elems = append(elems, buildDeepChain(rapid.IntRange(maxCardWalkDepth+1, maxCardWalkDepth+4).Draw(rt, "deepLen")))
			}
			payload = map[string]any{
				"schema":    "2.0",
				"config":    map[string]any{"summary": map[string]any{"content": metadataSentinel}},
				"card_link": map[string]any{"title": metadataSentinel},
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

		// Optionally wrap in 1 layer of user_dsl, and also assert 2 layers never unwrap.
		wrapMode := rapid.IntRange(0, 2).Draw(rt, "wrapUserDSL")
		if wrapMode >= 1 {
			wrapped, err := json.Marshal(map[string]any{"user_dsl": raw})
			if err != nil {
				rt.Fatal(err)
			}
			raw = string(wrapped)
		}
		if wrapMode == 2 {
			doubleWrapped, err := json.Marshal(map[string]any{"user_dsl": raw})
			if err != nil {
				rt.Fatal(err)
			}
			if gotDouble := ParseContent("interactive", string(doubleWrapped), mentions).Text; gotDouble != cardLabel {
				rt.Fatalf("double-wrapped user_dsl must stop at 1 layer: got %q, want %q", gotDouble, cardLabel)
			}
			return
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
		if strings.Contains(got1, metadataSentinel) {
			rt.Fatalf("technical metadata sentinel leaked: %q\ninput: %s", got1, raw)
		}
	})
}

func TestRapidFallbackTableNewlines(t *testing.T) {
	fontTagCheck := regexp.MustCompile(`(?i)<font\b[^<>]*>|</font\s*>`)

	rapid.Check(t, func(rt *rapid.T) {
		const personSentinel = "ou_rapid_fallback_person_sentinel"

		hasIntro := rapid.Bool().Draw(rt, "hasIntro")
		hasOutro := rapid.Bool().Draw(rt, "hasOutro")
		hasHeader := rapid.Bool().Draw(rt, "hasHeader")
		includePersons := rapid.Bool().Draw(rt, "includePersons")
		numTextCols := rapid.IntRange(1, 5).Draw(rt, "numTextCols")
		numDataRows := rapid.IntRange(1, 5).Draw(rt, "numDataRows")
		numEmptyRows := rapid.IntRange(0, 2).Draw(rt, "numEmptyRows")

		cols := make([]any, 0, numTextCols+1)
		for i := range numTextCols {
			col := map[string]any{
				"name":      fmt.Sprintf("c%d", i),
				"data_type": "text",
			}
			if hasHeader {
				hdr := rapid.StringMatching(`[A-Za-z0-9]{1,8}`).Draw(rt, fmt.Sprintf("hdr_%d", i))
				col["display_name"] = `<font color="blue">` + hdr + `</font>`
			}
			cols = append(cols, col)
		}
		if includePersons {
			cols = append(cols, map[string]any{
				"name":         "people",
				"display_name": "People",
				"data_type":    "persons",
			})
		}

		rows := make([]any, 0, numDataRows+numEmptyRows)
		for r := range numDataRows {
			row := map[string]any{}
			for c := range numTextCols {
				tok := rapid.StringMatching(`[A-Za-z0-9]{1,8}`).Draw(rt, fmt.Sprintf("cell_%d_%d", r, c))
				// Include embedded newlines and <font> tags to verify cells stay single-line.
				if rapid.Bool().Draw(rt, fmt.Sprintf("nl_%d_%d", r, c)) {
					row[fmt.Sprintf("c%d", c)] = `<font color="red">` + tok + "\nline2</font>"
				} else {
					row[fmt.Sprintf("c%d", c)] = tok
				}
			}
			if includePersons {
				row["people"] = []any{personSentinel}
			}
			rows = append(rows, row)
		}
		for range numEmptyRows {
			emptyRow := map[string]any{}
			if includePersons {
				emptyRow["people"] = []any{personSentinel}
			}
			rows = append(rows, emptyRow)
		}

		payload := map[string]any{
			"m": map[string]any{
				"tag":     "table",
				"columns": cols,
				"rows":    rows,
			},
		}
		leadingLines := 0
		if hasIntro {
			payload["a"] = map[string]any{"content": `<font color="green">Intro</font>`}
			leadingLines = 1
		}
		trailingLines := 0
		if hasOutro {
			payload["z"] = map[string]any{"text": "Outro"}
			trailingLines = 1
		}

		rawBytes, err := json.Marshal(payload)
		if err != nil {
			rt.Fatal(err)
		}
		raw := string(rawBytes)
		got1 := ParseContent("interactive", raw, nil).Text
		got2 := ParseContent("interactive", raw, nil).Text
		if got1 != got2 {
			rt.Fatalf("non-deterministic fallback table output:\n1: %q\n2: %q", got1, got2)
		}
		if fontTagCheck.MatchString(got1) {
			rt.Fatalf("unstripped <font> tag in fallback table output: %q", got1)
		}
		if strings.Contains(got1, personSentinel) {
			rt.Fatalf("persons sentinel leaked in fallback table output: %q", got1)
		}

		body, ok := strings.CutPrefix(got1, cardLabel+" ")
		if !ok {
			rt.Fatalf("expected %q prefix, got %q", cardLabel+" ", got1)
		}
		lines := strings.Split(body, "\n")
		expectedTableRows := numDataRows
		if hasHeader {
			expectedTableRows++
		}
		expectedTotalLines := leadingLines + expectedTableRows + trailingLines
		if len(lines) != expectedTotalLines {
			rt.Fatalf("fallback table line count mismatch: got %d lines (%q), want %d (leading=%d table=%d trailing=%d)",
				len(lines), lines, expectedTotalLines, leadingLines, expectedTableRows, trailingLines)
		}
		if hasIntro && lines[0] != "Intro" {
			rt.Fatalf("expected first line Intro, got %q", lines[0])
		}
		if hasOutro && lines[len(lines)-1] != "Outro" {
			rt.Fatalf("expected last line Outro, got %q", lines[len(lines)-1])
		}
	})
}

func TestParseContentCard2ChartBlockDoesNotLeakDataLabels(t *testing.T) {
	t.Run("bar line pie and 200-point multi-series ChartBlock", func(t *testing.T) {
		for _, kind := range []string{"bar", "line", "pie"} {
			t.Run(kind, func(t *testing.T) {
				points := make([]ChartPoint, 0, MaxChartPoints)
				var forbidden []string
				seriesCount := 5
				if kind == "pie" {
					seriesCount = 1
				}
				perSeries := MaxChartPoints / seriesCount
				for s := range seriesCount {
					seriesName := fmt.Sprintf("Series_%s_%d", kind, s)
					forbidden = append(forbidden, seriesName)
					for i := range perSeries {
						lbl := fmt.Sprintf("pt_%s_s%d_%03d", kind, s, i)
						forbidden = append(forbidden, lbl)
						points = append(points, NewChartPoint(seriesName, lbl, float64(i+1)))
					}
				}
				chart := ChartBlock(kind, points)
				if chart == nil || chart["tag"] != "chart" {
					t.Fatalf("expected ChartBlock(%q) to produce tag=chart, got %#v", kind, chart)
				}
				card := map[string]any{
					"schema": "2.0",
					"header": map[string]any{
						"title": map[string]any{"tag": "plain_text", "content": "KPI Snapshot"},
					},
					"body": map[string]any{
						"elements": []any{
							map[string]any{"tag": "markdown", "content": "Summary prose."},
							chart,
						},
					},
				}
				raw, err := json.Marshal(card)
				if err != nil {
					t.Fatal(err)
				}
				got := ParseContent("interactive", string(raw), nil).Text
				want := cardLabel + " KPI Snapshot\nSummary prose."
				if got != want {
					t.Fatalf("ChartBlock(%q) ParseContent:\ngot  %q\nwant %q", kind, got, want)
				}
				for _, bad := range forbidden {
					if strings.Contains(got, bad) {
						t.Fatalf("ChartBlock(%q) leaked %q into %q", kind, bad, got)
					}
				}
			})
		}
	})

	t.Run("explicit chart titles and subtext preserved while spec internals suppressed", func(t *testing.T) {
		cases := []struct {
			name    string
			content string
			want    string
			forbid  []string
		}{
			{
				name: "chart_spec title text and subtext",
				content: `{
					"schema": "2.0",
					"body": {
						"elements": [
							{
								"tag": "chart",
								"chart_spec": {
									"type": "bar",
									"title": {
										"visible": true,
										"text": "<font color='blue'>Quarterly Revenue</font>",
										"subtext": "FY2026 USD"
									},
									"data": [{"id": "overview", "values": [
										{"series": "North", "label": "Q1_LEAK", "value": 100},
										{"series": "South", "label": "Q2_LEAK", "value": 200}
									]}],
									"axes": [{"orient": "left", "title": {"text": "AXIS_TITLE_LEAK"}, "label": {"text": "AXIS_LABEL_LEAK"}}],
									"legends": {"visible": true, "title": {"text": "LEGEND_TITLE_LEAK"}},
									"tooltip": {"mark": {"title": {"value": "TOOLTIP_LEAK"}}},
									"label": {"visible": true, "text": "MARK_LABEL_LEAK"}
								}
							}
						]
					}
				}`,
				want:   cardLabel + " Quarterly Revenue\nFY2026 USD",
				forbid: []string{"Q1_LEAK", "Q2_LEAK", "North", "South", "AXIS_TITLE_LEAK", "AXIS_LABEL_LEAK", "LEGEND_TITLE_LEAK", "TOOLTIP_LEAK", "MARK_LABEL_LEAK"},
			},
			{
				name: "element title deduplicated with chart_spec title and vchart_spec supported",
				content: `{
					"schema": "2.0",
					"body": {
						"elements": [
							{
								"tag": "chart",
								"title": {"tag": "plain_text", "content": "Latency Trend"},
								"label": {"tag": "plain_text", "content": "DIRECT_CHART_LABEL_LEAK"},
								"chart_spec": {
									"type": "line",
									"title": {"text": "Latency Trend", "subtext": "p99 ms"},
									"data": [{"values": [{"label": "POINT_LEAK_1", "value": 12}]}]
								}
							},
							{
								"tag": "chart",
								"vchart_spec": {
									"type": "pie",
									"title": {"text": {"tag": "plain_text", "content": "Traffic Share"}, "subtext": {"tag": "plain_text", "content": "By Region"}},
									"data": [{"values": [{"label": "POINT_LEAK_2", "value": 55}]}]
								}
							},
							{
								"tag": "chart",
								"chart_spec": {
									"type": "bar",
									"title": {"visible": false, "text": "HIDDEN_TITLE_LEAK"},
									"data": [{"values": [{"label": "POINT_LEAK_3", "value": 7}]}]
								}
							}
						]
					}
				}`,
				want:   cardLabel + " Latency Trend\np99 ms\nTraffic Share\nBy Region",
				forbid: []string{"DIRECT_CHART_LABEL_LEAK", "POINT_LEAK_1", "POINT_LEAK_2", "POINT_LEAK_3", "HIDDEN_TITLE_LEAK"},
			},
			{
				name: "chart inside inline 2D array keeps title and suppresses points",
				content: `{
					"schema": "2.0",
					"body": {
						"elements": [[
							{"tag": "text", "text": "Before chart"},
							{
								"tag": "chart",
								"chart_spec": {
									"type": "bar",
									"title": {"text": "Inline Chart Title"},
									"data": [{"values": [{"label": "INLINE_POINT_LEAK", "value": 5}]}]
								}
							},
							{"tag": "text", "text": "After chart"}
						]]
					}
				}`,
				want:   cardLabel + " Before chart\nInline Chart Title\nAfter chart",
				forbid: []string{"INLINE_POINT_LEAK"},
			},
			{
				name: "non-chart element with chart_spec or vchart_spec ignores spec metadata",
				content: `{
					"schema": "2.0",
					"body": {
						"elements": [
							{
								"tag": "custom_panel",
								"title": "Panel Heading",
								"chart_spec": {"data": [{"values": [{"label": "NONCHART_SPEC_LEAK", "value": 1}]}]},
								"vchart_spec": {"data": [{"values": [{"label": "NONCHART_VSPEC_LEAK", "value": 2}]}]}
							}
						]
					}
				}`,
				want:   cardLabel + " Panel Heading",
				forbid: []string{"NONCHART_SPEC_LEAK", "NONCHART_VSPEC_LEAK"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := ParseContent("interactive", tc.content, nil).Text
				if got != tc.want {
					t.Fatalf("got:\n%q\nwant:\n%q", got, tc.want)
				}
				for _, bad := range tc.forbid {
					if strings.Contains(got, bad) {
						t.Fatalf("leaked %q in %q", bad, got)
					}
				}
			})
		}
	})

	t.Run("unstructured fallback wrapper suppresses chart points and preserves title and prose", func(t *testing.T) {
		cases := []struct {
			name    string
			content string
			want    string
			forbid  []string
		}{
			{
				name: "fallback nested tag=chart with title",
				content: `{
					"a": {"content": "Intro prose"},
					"m": {
						"tag": "chart",
						"title": "Fallback Chart Title",
						"chart_spec": {
							"type": "bar",
							"title": {"text": "Fallback Chart Title", "subtext": "Weekly"},
							"data": [{"values": [{"label": "FB_POINT_LEAK", "value": 42}]}],
							"axes": [{"title": {"text": "FB_AXIS_LEAK"}}]
						}
					},
					"z": {"text": "Closing prose"}
				}`,
				want:   cardLabel + " Intro prose\nFallback Chart Title\nWeekly\nClosing prose",
				forbid: []string{"FB_POINT_LEAK", "FB_AXIS_LEAK"},
			},
			{
				name: "fallback untitled tag=chart leaves no blank line",
				content: `{
					"a": {"content": "Before"},
					"m": {
						"tag": "chart",
						"chart_spec": {
							"type": "line",
							"data": [{"values": [{"label": "FB_UNTITLED_LEAK", "value": 9}]}]
						}
					},
					"z": {"text": "After"}
				}`,
				want:   cardLabel + " Before After",
				forbid: []string{"FB_UNTITLED_LEAK"},
			},
			{
				name: "fallback raw chart_spec and vchart_spec without tag=chart",
				content: `{
					"a": {"content": "Before"},
					"m": {
						"title": "Wrapper Note",
						"chart_spec": {
							"type": "pie",
							"title": {"text": "RAW_SPEC_TITLE_SKIPPED"},
							"data": [{"values": [{"label": "RAW_SPEC_LEAK", "value": 10}]}]
						},
						"vchart_spec": {
							"data": [{"values": [{"label": "RAW_VSPEC_LEAK", "value": 20}]}]
						}
					},
					"z": {"text": "After"}
				}`,
				want:   cardLabel + " Before Wrapper Note After",
				forbid: []string{"RAW_SPEC_TITLE_SKIPPED", "RAW_SPEC_LEAK", "RAW_VSPEC_LEAK"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := ParseContent("interactive", tc.content, nil).Text
				if got != tc.want {
					t.Fatalf("got:\n%q\nwant:\n%q", got, tc.want)
				}
				for _, bad := range tc.forbid {
					if strings.Contains(got, bad) {
						t.Fatalf("fallback leaked %q in %q", bad, got)
					}
				}
			})
		}
	})

	t.Run("mixed card preserves form controls and table while suppressing chart labels", func(t *testing.T) {
		chart := ChartBlock("bar", []ChartPoint{
			NewChartPoint("CHART_SERIES_ACTUAL", "CHART_SECRET_JAN", 120),
			NewChartPoint("CHART_SERIES_ACTUAL", "CHART_SECRET_FEB", 150),
			NewChartPoint("CHART_SERIES_BUDGET", "CHART_SECRET_MAR", 180),
		})
		chart["chart_spec"].(map[string]any)["title"] = map[string]any{
			"text":    "Monthly Spend",
			"subtext": "Q1 Overview",
		}
		card := map[string]any{
			"schema": "2.0",
			"header": map[string]any{
				"title": map[string]any{"tag": "plain_text", "content": "Release Approval"},
			},
			"body": map[string]any{
				"elements": []any{
					chart,
					map[string]any{
						"tag":         "input",
						"name":        "owner_note",
						"label":       map[string]any{"tag": "plain_text", "content": "Reviewer Note"},
						"placeholder": map[string]any{"tag": "plain_text", "content": "Add rationale"},
					},
					map[string]any{
						"tag":         "select_static",
						"name":        "region",
						"placeholder": map[string]any{"tag": "plain_text", "content": "Target Region"},
						"options": []any{
							map[string]any{"text": map[string]any{"tag": "plain_text", "content": "US-West"}, "value": "us_west"},
							map[string]any{"text": map[string]any{"tag": "plain_text", "content": "EU-Central"}, "value": "eu_central"},
						},
					},
					map[string]any{
						"tag":         "multi_select_static",
						"name":        "checks",
						"placeholder": map[string]any{"tag": "plain_text", "content": "Required Checks"},
						"options": []any{
							map[string]any{"text": map[string]any{"tag": "plain_text", "content": "Canary"}, "value": "canary"},
						},
					},
					map[string]any{
						"tag":   "checker",
						"name":  "ack",
						"text":  map[string]any{"tag": "plain_text", "content": "I verified rollback readiness"},
						"label": map[string]any{"tag": "plain_text", "content": "Rollback Signoff"},
					},
					map[string]any{
						"tag": "table",
						"columns": []any{
							map[string]any{"name": "svc", "display_name": "Service", "data_type": "text"},
							map[string]any{"name": "status", "display_name": "Status", "data_type": "text"},
						},
						"rows": []any{
							map[string]any{"svc": "billing-api", "status": "green"},
						},
					},
				},
			},
		}
		raw, err := json.Marshal(card)
		if err != nil {
			t.Fatal(err)
		}
		got := ParseContent("interactive", string(raw), nil).Text
		want := strings.Join([]string{
			cardLabel + " Release Approval",
			"Monthly Spend",
			"Q1 Overview",
			"Reviewer Note",
			"Add rationale",
			"Target Region",
			"US-West",
			"EU-Central",
			"Required Checks",
			"Canary",
			"I verified rollback readiness",
			"Rollback Signoff",
			"Service | Status",
			"billing-api | green",
		}, "\n")
		if got != want {
			t.Fatalf("mixed card:\ngot:\n%q\nwant:\n%q", got, want)
		}
		for _, bad := range []string{"CHART_SECRET_JAN", "CHART_SECRET_FEB", "CHART_SECRET_MAR", "CHART_SERIES_ACTUAL", "CHART_SERIES_BUDGET"} {
			if strings.Contains(got, bad) {
				t.Fatalf("mixed card leaked chart label/series %q in %q", bad, got)
			}
		}
	})
}

func TestRapidCardChartSpecNoLeak(t *testing.T) {
	fontTagCheck := regexp.MustCompile(`(?i)<font\b[^<>]*>|</font\s*>`)

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]string{"bar", "line", "pie"}).Draw(rt, "kind")
		numSeries := rapid.IntRange(1, MaxChartSeries).Draw(rt, "numSeries")
		if kind == "pie" {
			numSeries = 1
		}
		maxPerSeries := min(35, MaxChartPoints/numSeries)
		pointsPerSeries := rapid.IntRange(1, maxPerSeries).Draw(rt, "pointsPerSeries")

		points := make([]ChartPoint, 0, numSeries*pointsPerSeries)
		var forbidden []string
		for s := range numSeries {
			seriesSentinel := fmt.Sprintf("CHSERIES_%d_%s", s, rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, fmt.Sprintf("series_%d", s)))
			forbidden = append(forbidden, seriesSentinel)
			for p := range pointsPerSeries {
				lblSentinel := fmt.Sprintf("CHPT_%d_%d_%s", s, p, rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, fmt.Sprintf("pt_%d_%d", s, p)))
				forbidden = append(forbidden, lblSentinel)
				points = append(points, NewChartPoint(seriesSentinel, lblSentinel, float64(p+1)))
			}
		}

		axisSentinel := "CHAXIS_" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(rt, "axisSentinel")
		legendSentinel := "CHLEGEND_" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(rt, "legendSentinel")
		tooltipSentinel := "CHTOOLTIP_" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(rt, "tooltipSentinel")
		forbidden = append(forbidden, axisSentinel, legendSentinel, tooltipSentinel)

		chart := ChartBlock(kind, points)
		if chart == nil || chart["tag"] != "chart" {
			rt.Fatalf("expected ChartBlock(%q) to return tag=chart, got %#v", kind, chart)
		}
		spec := chart["chart_spec"].(map[string]any)
		spec["axes"] = []any{map[string]any{"orient": "left", "title": map[string]any{"text": axisSentinel}}}
		spec["legends"] = map[string]any{"visible": true, "title": map[string]any{"text": legendSentinel}}
		spec["tooltip"] = map[string]any{"mark": map[string]any{"title": map[string]any{"value": tooltipSentinel}}}

		var expectedTitles []string
		titleMode := rapid.IntRange(0, 4).Draw(rt, "titleMode")
		switch titleMode {
		case 0:
			// No explicit title.
		case 1:
			tStr := "CHTITLE_" + rapid.StringMatching(`[A-Za-z0-9]{5,10}`).Draw(rt, "elemTitle")
			chart["title"] = map[string]any{"tag": "plain_text", "content": `<font color="blue">` + tStr + `</font>`}
			expectedTitles = append(expectedTitles, tStr)
		case 2:
			tStr := "CHTITLE_" + rapid.StringMatching(`[A-Za-z0-9]{5,10}`).Draw(rt, "specTitle")
			subStr := "CHSUB_" + rapid.StringMatching(`[A-Za-z0-9]{5,10}`).Draw(rt, "specSub")
			spec["title"] = map[string]any{"text": tStr, "subtext": subStr}
			expectedTitles = append(expectedTitles, tStr, subStr)
		case 3:
			// Both element title and spec title match; subtext distinct.
			tStr := "CHTITLE_" + rapid.StringMatching(`[A-Za-z0-9]{5,10}`).Draw(rt, "dupTitle")
			subStr := "CHSUB_" + rapid.StringMatching(`[A-Za-z0-9]{5,10}`).Draw(rt, "dupSub")
			chart["title"] = tStr
			spec["title"] = map[string]any{"text": tStr, "subtext": subStr}
			expectedTitles = append(expectedTitles, tStr, subStr)
		case 4:
			// Move chart_spec to vchart_spec to verify alias handling.
			tStr := "CHTITLE_" + rapid.StringMatching(`[A-Za-z0-9]{5,10}`).Draw(rt, "vspecTitle")
			spec["title"] = map[string]any{"text": map[string]any{"tag": "plain_text", "content": tStr}}
			delete(chart, "chart_spec")
			chart["vchart_spec"] = spec
			expectedTitles = append(expectedTitles, tStr)
		}

		proseSentinel := "PROSE_" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(rt, "prose")
		inputLabelSentinel := "FORMLBL_" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(rt, "inputLbl")
		selectOptSentinel := "FORMOPT_" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(rt, "selectOpt")
		checkerSentinel := "FORMCHK_" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(rt, "checkerTxt")

		var payload any
		var mustContain []string

		placement := rapid.IntRange(0, 4).Draw(rt, "placement")
		switch placement {
		case 0: // Card 2.0 body.elements with form controls
			payload = map[string]any{
				"schema": "2.0",
				"body": map[string]any{
					"elements": []any{
						map[string]any{"tag": "markdown", "content": proseSentinel},
						chart,
						map[string]any{
							"tag":   "input",
							"label": map[string]any{"tag": "plain_text", "content": inputLabelSentinel},
						},
						map[string]any{
							"tag": "select_static",
							"options": []any{
								map[string]any{"text": map[string]any{"tag": "plain_text", "content": selectOptSentinel}, "value": "v1"},
							},
						},
						map[string]any{
							"tag":  "checker",
							"text": map[string]any{"tag": "plain_text", "content": checkerSentinel},
						},
					},
				},
			}
			mustContain = append(mustContain, proseSentinel, inputLabelSentinel, selectOptSentinel, checkerSentinel)
			mustContain = append(mustContain, expectedTitles...)
		case 1: // Nested inside collapsible_panel and column_set
			payload = map[string]any{
				"schema": "2.0",
				"body": map[string]any{
					"elements": []any{
						map[string]any{
							"tag": "collapsible_panel",
							"elements": []any{
								map[string]any{
									"tag": "column_set",
									"columns": []any{
										map[string]any{
											"tag": "column",
											"elements": []any{
												map[string]any{"tag": "markdown", "content": proseSentinel},
												chart,
												map[string]any{"tag": "input", "label": inputLabelSentinel},
											},
										},
									},
								},
							},
						},
					},
				},
			}
			mustContain = append(mustContain, proseSentinel, inputLabelSentinel)
			mustContain = append(mustContain, expectedTitles...)
		case 2: // Inline 2D array
			payload = map[string]any{
				"schema": "2.0",
				"body": map[string]any{
					"elements": []any{
						[]any{
							map[string]any{"tag": "text", "text": proseSentinel},
							chart,
							map[string]any{"tag": "input", "label": inputLabelSentinel},
						},
					},
				},
			}
			mustContain = append(mustContain, proseSentinel, inputLabelSentinel)
			mustContain = append(mustContain, expectedTitles...)
		case 3: // Unstructured fallback map containing tag=chart
			payload = map[string]any{
				"a": map[string]any{"content": proseSentinel},
				"m": chart,
				"z": map[string]any{"text": inputLabelSentinel},
			}
			mustContain = append(mustContain, proseSentinel, inputLabelSentinel)
			mustContain = append(mustContain, expectedTitles...)
		default: // Unstructured fallback map containing raw chart_spec without tag=chart
			payload = map[string]any{
				"a": map[string]any{"content": proseSentinel},
				"m": map[string]any{
					"chart_spec": spec,
				},
				"z": map[string]any{"text": inputLabelSentinel},
			}
			mustContain = append(mustContain, proseSentinel, inputLabelSentinel)
		}

		rawBytes, err := json.Marshal(payload)
		if err != nil {
			rt.Fatal(err)
		}
		raw := string(rawBytes)
		if rapid.Bool().Draw(rt, "wrapUserDSL") {
			wrapped, err := json.Marshal(map[string]any{"user_dsl": raw})
			if err != nil {
				rt.Fatal(err)
			}
			raw = string(wrapped)
		}

		got1 := ParseContent("interactive", raw, nil).Text
		got2 := ParseContent("interactive", raw, nil).Text
		if got1 != got2 {
			rt.Fatalf("non-deterministic output:\n1: %q\n2: %q", got1, got2)
		}
		if !strings.HasPrefix(got1, cardLabel) {
			rt.Fatalf("missing cardLabel prefix: %q", got1)
		}
		if fontTagCheck.MatchString(got1) {
			rt.Fatalf("unstripped <font> tag in %q", got1)
		}
		for _, bad := range forbidden {
			if strings.Contains(got1, bad) {
				rt.Fatalf("chart sentinel %q leaked into %q", bad, got1)
			}
		}
		for _, want := range mustContain {
			if !strings.Contains(got1, want) {
				rt.Fatalf("expected %q to be preserved in %q", want, got1)
			}
		}
		if titleMode == 3 && placement <= 3 {
			// Verify deduplication: duplicate element & spec title appears only once.
			if count := strings.Count(got1, expectedTitles[0]); count != 1 {
				rt.Fatalf("duplicate chart title %q appeared %d times in %q", expectedTitles[0], count, got1)
			}
		}
	})
}
