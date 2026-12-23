package strength

import (
	"context"
	"reflect"
	"testing"
)

func TestStaticCatalogLookupAndSearch(t *testing.T) {
	ctx := context.Background()
	catalog := NewStaticCatalog()

	entry, ok, err := catalog.LookupCatalog(ctx, "barbell_bench_press")
	if err != nil || !ok {
		t.Fatalf("LookupCatalog(exact key) = %v, %v, %v", entry, ok, err)
	}
	if entry.Equipment != "barbell" {
		t.Fatalf("Equipment = %q, want barbell", entry.Equipment)
	}
	if want := []string{"chest"}; !reflect.DeepEqual(entry.Primary, want) {
		t.Fatalf("Primary = %v, want %v", entry.Primary, want)
	}
	if want := []string{"shoulders", "triceps"}; !reflect.DeepEqual(entry.Secondary, want) {
		t.Fatalf("Secondary = %v, want %v", entry.Secondary, want)
	}
	if entry.Name.En == "" || entry.Name.ZhHans == "" || entry.Name.Ja == "" {
		t.Fatalf("Name is not localized: %+v", entry.Name)
	}
	entry.Primary[0] = "mutated"
	again, _, _ := catalog.LookupCatalog(ctx, "barbell_bench_press")
	if again.Primary[0] != "chest" {
		t.Fatal("LookupCatalog returned mutable static muscle data")
	}

	if _, ok, err := catalog.LookupCatalog(ctx, "missing_exercise"); err != nil || ok {
		t.Fatalf("LookupCatalog(missing key) found entry: ok=%v err=%v", ok, err)
	}

	searches := []struct {
		query string
		want  CatalogKey
	}{
		{"  ROPE   PUSHDOWN  ", "cable_triceps_pushdown"},
		{"中握距杠铃卧推", "barbell_bench_press"},       // i18n-ignore: exercise aliases
		{"ダンベルサイドレイズ", "dumbbell_lateral_raise"}, // i18n-ignore: exercise aliases
	}
	for _, test := range searches {
		matches, err := catalog.SearchCatalog(ctx, test.query, 0)
		if err != nil {
			t.Fatalf("SearchCatalog(%q): %v", test.query, err)
		}
		if len(matches) != 1 || matches[0].Key != test.want {
			t.Fatalf("SearchCatalog(%q) = %+v, want only %q", test.query, matches, test.want)
		}
	}

	all, err := catalog.SearchCatalog(ctx, "", 0)
	if err != nil || len(all) != 23 {
		t.Fatalf("SearchCatalog(empty query) returned %d entries, err=%v; want 23", len(all), err)
	}
	if all[0].Key != "machine_incline_chest_press" || all[22].Key != "barbell_back_squat" {
		t.Fatalf("empty search did not preserve legacy order: first=%q last=%q", all[0].Key, all[22].Key)
	}
	limited, err := catalog.SearchCatalog(ctx, "", 2)
	if err != nil || len(limited) != 2 {
		t.Fatalf("SearchCatalog(limit=2) returned %d entries, err=%v", len(limited), err)
	}
}
