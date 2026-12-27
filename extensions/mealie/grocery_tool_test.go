package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func groceryApp(t *testing.T, answer func(*app, int, string, http.ResponseWriter)) (*app, *atomic.Int32) {
	t.Helper()
	a := newApp()
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+testToken ||
			!strings.HasPrefix(r.URL.Path, "/api/recipes/") {
			t.Error("unexpected operation")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		answer(a, int(reads.Add(1)), strings.TrimPrefix(r.URL.Path, "/api/recipes/"), w)
	}))
	t.Cleanup(srv.Close)
	a.mu.Lock()
	a.client = newClient(srv.URL, testToken)
	a.mu.Unlock()
	return a, &reads
}

const groceryExample = `{"recipes":[{"slug":"meal-1","servings":6},{"slug":"meal-2","batches":2}]}`

func TestGroceryToolUsesOnlySelectedDetailsAndReadDiscovery(t *testing.T) {
	a, reads := groceryApp(t, func(_ *app, n int, slug string, w http.ResponseWriter) {
		index := 1 + (n-1)%2
		if slug != fmt.Sprintf("meal-%d", index) {
			t.Error("followed an ingredient link or changed order", slug)
		}
		fmt.Fprintf(w, `{"id":%q,"slug":%q,"name":"Dish %d","dateUpdated":"stable","recipeServings":4,
            "description":"private description","orgURL":"https://example.com/private-source",
            "recipeInstructions":[{"text":"private instructions"}],
            "recipeIngredient":[
                {"food":{"id":%q,"name":"Oats"},"unit":{"id":%q,"name":"g"},"quantity":12.5,
                 "display":"private display","substitutions":[{"note":"private alternative"}]},
                {"food":null,"note":"season to taste","quantity":0,"originalText":"pinch"},
                {"quantity":1,"referencedRecipe":{"slug":"private-nested","name":"private reference"}},
                {"food":{"name":"Spice"},"unit":null,"quantity":0.25,"note":"measured %s"}
            ]}`, groceryUUID(100+index), slug, index, groceryUUID(1), groceryUUID(3), testToken)
	})
	for _, method := range []string{"tools.list", "actions.list"} {
		result, err := a.connector(t.Context(), method, nil)
		if err != nil {
			t.Fatal(err)
		}
		tools := result.(map[string]any)["tools"].([]tool)
		i := slices.IndexFunc(tools, func(v tool) bool { return v.Name == groceryTool })
		if (i >= 0) != (method == "tools.list") {
			t.Fatal("incorrect permission", method)
		}
		if i >= 0 && tools[i].InputSchema["additionalProperties"] != false {
			t.Fatal("unknown fields allowed")
		}
	}
	raw := json.RawMessage(`{"contribution":"mealie","name":"mealie_groceries","args":` + groceryExample + "}")
	result, err := a.connector(t.Context(), "tools.call", raw)
	if err != nil {
		t.Fatal(err)
	}
	text := result.(map[string]any)["text"].(string)
	if strings.Contains(text, testToken) || strings.Contains(text, "private") || strings.Contains(text, groceryUUID(1)) ||
		!strings.Contains(text, "[REDACTED]") {
		t.Fatal("unexpected private detail in result")
	}
	var r groceryReport
	if err := json.Unmarshal([]byte(text), &r); err != nil {
		t.Fatal(err)
	}
	if reads.Load() != 4 || len(r.Rows) != 7 || r.Counts.Measured != 4 || r.Counts.Checklist != 3 ||
		r.Counts.Review != 4 || r.Counts.Separate != 2 || r.Rows[0].Quantity != "43.75" || r.Rows[0].Food != "Oats" {
		t.Fatal(reads.Load(), r)
	}
	if s := a.status(); s["state"] != "ok" || s["last_sync"] == nil {
		t.Fatal(s)
	}
	if _, err := a.connector(t.Context(), "actions.describe", raw); err == nil {
		t.Fatal("planned a write")
	}
	if reads.Load() != 4 {
		t.Fatal("discovery or describe made extra calls")
	}
}

func TestGroceryToolRejectsInvalidSelectionBeforeAnyRequest(t *testing.T) {
	a, reads := groceryApp(t, func(_ *app, _ int, _ string, w http.ResponseWriter) { w.WriteHeader(500) })
	for _, raw := range []string{
		`null`, `{}`, `{"recipes":[]}`, `{"recipes":[null]}`, `{"recipes":[{"slug":"../x"}]}`,
		`{"recipes":[{"slug":"meal-1"},{"slug":"meal-1"}]}`,
		`{"recipes":[{"slug":"meal-1","servings":1,"batches":1}]}`,
		`{"recipes":[{"slug":"meal-1","servings":6,"servings":2}]}`,
		`{"recipes":[{"slug":"meal-1","Servings":4}]}`,
		`{"recipes":[{"slug":"meal-1","batches":null}]}`,
		`{"recipes":[{"slug":"meal-1","batches":0}]}`, `{"recipes":[{"slug":"meal-1","batches":21}]}`,
		`{"recipes":[{"slug":"meal-1","servings":2.5}]}`, `{"recipes":[{"slug":"meal-1","servings":101}]}`,
		`{"recipes":[{"slug":"meal-1","substitute":true}]}`,
		`{"recipes":[{"slug":"meal-1"}],"offset":2}`, `{"recipes":[{"slug":"meal-1"}],"section":"all","revision":""}`,
		`{"recipes":[{"slug":"meal-1"}],"section":"orders"}`, groceryExample + " {}",
	} {
		if text, err := a.callTool(t.Context(), groceryTool, json.RawMessage(raw)); text != "" || !errors.Is(err, errGroceryInput) {
			t.Error(raw, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(ctx, groceryTool, json.RawMessage(groceryExample)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if reads.Load() != 0 {
		t.Fatal("unvalidated selection reached recipe API")
	}
}

func TestGroceryToolRejectsChangingOrIncompleteRecipes(t *testing.T) {
	for _, test := range []struct {
		name string
		want error
	}{
		{"changed", errGroceryChanged}, {"swapped", errGroceryChanged}, {"wrong-slug", errGroceryData},
		{"same-id", errGroceryData}, {"missing-lines", errGroceryData}, {"duplicate-key", errGroceryData},
		{"auth", errToken}, {"limit", errRateLimited}, {"missing", errNotFound}, {"empty", errGroceryData},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, _ := groceryApp(t, func(a *app, n int, slug string, w http.ResponseWriter) {
				index := 1 + (n-1)%2
				recipe := groceryTestRecipe(index, "2", measured(groceryFood(1, "Flour"), nil, "1"))
				if n == 2 {
					switch test.name {
					case "swapped":
						closeIdleClient(a.clearCredentials())
					case "wrong-slug":
						recipe.Slug = "different"
					case "same-id":
						recipe.ID = groceryUUID(101)
					case "missing-lines":
						recipe.Ingredients = nil
					case "duplicate-key":
						fmt.Fprint(w, `{"slug":"meal-2","slug":"meal-2","recipeIngredient":[]}`)
						return
					case "auth":
						w.WriteHeader(401)
						return
					case "limit":
						w.WriteHeader(429)
						return
					case "missing":
						w.WriteHeader(404)
						return
					case "empty":
						w.WriteHeader(204)
						return
					}
				}
				if n == 3 && test.name == "changed" {
					recipe.Ingredients[0].Quantity = json.RawMessage("10")
				}
				if test.name == "same-id" {
					recipe.ID = groceryUUID(101)
				}
				_ = json.NewEncoder(w).Encode(recipe)
			})
			text, err := a.callTool(t.Context(), groceryTool, json.RawMessage(groceryExample))
			if text != "" || !errors.Is(err, test.want) {
				t.Fatalf("partial report or incorrect outcome: %q %v", text, err)
			}
			if test.name == "limit" && a.status()["state"] != "rate_limited" {
				t.Fatal(a.status())
			}
			if test.name == "swapped" && a.status()["last_sync"] != nil {
				t.Fatal("replaced connection recorded success")
			}
		})
	}
}

func TestGrocerySingleRecipeReadAndWholeBatchBound(t *testing.T) {
	a, reads := groceryApp(t, func(_ *app, n int, _ string, w http.ResponseWriter) {
		dish := groceryTestRecipe(1, "3", measured(groceryFood(1, "Onion"), nil, "1.5"))
		_ = json.NewEncoder(w).Encode(dish)
	})
	text, err := a.callTool(t.Context(), groceryTool, json.RawMessage(`{"recipes":[{"slug":"meal-1","servings":2}]}`))
	if err != nil || reads.Load() != 1 || !strings.Contains(text, `"quantity":"1"`) {
		t.Fatal(text, err)
	}
	rows := make([]groceryIngredient, maxGroceryLines)
	for i := range rows {
		rows[i] = measured(groceryFood(1, "Onion"), nil, "0.5")
	}
	recipes := []groceryRecipe{groceryTestRecipe(1, "3", rows...)}
	q := groceryRequestFor(recipes)
	r := mustGroceries(t, recipes, q)
	if len(r.Rows) != 1 || r.Rows[0].Quantity != "120" || len(r.Rows[0].Sources) != len(rows) {
		t.Fatal("lost a merged input line")
	}
	recipes[0].Ingredients = append(rows, rows[0])
	if _, err := planGroceries(q, recipes, "connection"); !errors.Is(err, errGrocerySize) {
		t.Fatal("excessive input accepted", err)
	}
}
