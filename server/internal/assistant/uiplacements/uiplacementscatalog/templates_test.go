package uiplacementscatalog

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// templateValue is one leaf of the reviewed list: what Web released before templates, and what each template shows.
type templateValue[T comparable] struct {
	Released T `json:"released"`
	Standard T `json:"standard"`
	Compact  T `json:"compact"`
}

type templateValues struct {
	Scopes map[assistantwire.UIPlacementScope]struct {
		Entries []struct {
			RegionID   assistantwire.UIPlacementRegionID                       `json:"region_id"`
			ID         assistantwire.UIPlacementID                             `json:"id"`
			Visibility *templateValue[assistantwire.UIPlacementVisibility]     `json:"visibility"`
			Slot       *templateValue[assistantwire.UIPlacementSlotID]         `json:"slot"`
			Variant    *templateValue[assistantwire.UIPlacementEntryVariantID] `json:"variant"`
		} `json:"entries"`
		Regions map[assistantwire.UIPlacementRegionID]struct {
			Limit   *templateValue[int]                                `json:"limit"`
			Variant *templateValue[assistantwire.UIPlacementVariantID] `json:"variant"`
		} `json:"regions"`
		Order map[assistantwire.UIPlacementRegionID][]assistantwire.UIPlacementID `json:"order"`
	} `json:"scopes"`
}

type leafKey struct {
	scope  assistantwire.UIPlacementScope
	region assistantwire.UIPlacementRegionID
	id     assistantwire.UIPlacementID
	leaf   string
}

func readTemplateValues(t *testing.T) templateValues {
	t.Helper()
	raw, err := os.ReadFile("testdata/template_values.json")
	if err != nil {
		t.Fatal(err)
	}
	var values templateValues
	if err := json.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if len(values.Scopes) != 2 {
		t.Fatalf("scopes = %d, want both Web widths", len(values.Scopes))
	}
	return values
}

// Compact is stored as its difference from Standard, so the sheet holds exactly the reviewed leaves that differ.
func TestCompactSheetHoldsExactlyTheReviewedDifferences(t *testing.T) {
	want := map[leafKey]any{}
	for scope, values := range readTemplateValues(t).Scopes {
		for _, entry := range values.Entries {
			if v := entry.Visibility; v != nil && v.Standard != v.Compact {
				want[leafKey{scope, entry.RegionID, entry.ID, "visibility"}] = v.Compact
			}
			if v := entry.Slot; v != nil && v.Standard != v.Compact {
				want[leafKey{scope, entry.RegionID, entry.ID, "slot"}] = v.Compact
			}
			if v := entry.Variant; v != nil && v.Standard != v.Compact {
				want[leafKey{scope, entry.RegionID, entry.ID, "entry_variant"}] = v.Compact
			}
		}
		for region, values := range values.Regions {
			if v := values.Limit; v != nil && v.Standard != v.Compact {
				want[leafKey{scope, region, "", "limit"}] = v.Compact
			}
			if v := values.Variant; v != nil && v.Standard != v.Compact {
				want[leafKey{scope, region, "", "variant"}] = v.Compact
			}
		}
	}
	got := map[leafKey]any{}
	for _, bucket := range DefaultReleasedSource().WebTemplate(assistantwire.UIPlacementTemplateCompact) {
		if len(bucket.Order) != 0 || bucket.Indent != nil {
			t.Errorf("%s %s sets an order or an indent, which the reviewed list has no value for", bucket.Scope, bucket.RegionID)
		}
		if bucket.Limit != nil {
			got[leafKey{bucket.Scope, bucket.RegionID, "", "limit"}] = *bucket.Limit
		}
		if bucket.Variant != "" {
			got[leafKey{bucket.Scope, bucket.RegionID, "", "variant"}] = bucket.Variant
		}
		for _, entry := range bucket.Entries {
			if entry.Visibility != "" {
				got[leafKey{bucket.Scope, bucket.RegionID, entry.ID, "visibility"}] = entry.Visibility
			}
			if entry.Slot != "" {
				got[leafKey{bucket.Scope, bucket.RegionID, entry.ID, "slot"}] = entry.Slot
			}
			if entry.Variant != "" {
				got[leafKey{bucket.Scope, bucket.RegionID, entry.ID, "entry_variant"}] = entry.Variant
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		for key, value := range want {
			if got[key] != value {
				t.Errorf("%+v = %v, want %v", key, got[key], value)
			}
		}
		for key, value := range got {
			if _, ok := want[key]; !ok {
				t.Errorf("%+v = %v is not in the reviewed list", key, value)
			}
		}
	}
	if sheet := DefaultReleasedSource().WebTemplate(assistantwire.UIPlacementTemplateStandard); sheet != nil {
		t.Errorf("Standard sets %+v, want nothing on top of the released values", sheet)
	}
}

// The reviewed list names no entry with a released mount: those keep the value each surface released.
func TestTemplatesLeaveMountedEntriesAlone(t *testing.T) {
	catalog := PublicCatalog()
	for scope, values := range readTemplateValues(t).Scopes {
		for _, value := range values.Entries {
			region, ok := catalog.Region(value.RegionID)
			if !ok {
				t.Fatalf("unknown region %s", value.RegionID)
			}
			found := false
			for _, entry := range region.Entries() {
				if entry.ID() != value.ID {
					continue
				}
				state, offered := entry.Scope(scope)
				found = offered
				if names := state.Released().MountNames(); len(names) != 0 {
					t.Errorf("%s %s has released mounts %v", scope, value.ID, names)
				}
			}
			if !found {
				t.Errorf("%s does not offer %s", scope, value.ID)
			}
		}
	}
}

// keptReachable are listed values the released layout does not take: the entry has no other way in, so it stays where it
// was. On a touch screen a message's text cannot be selected directly, and Select text is the only way to part of it.
var keptReachable = map[leafKey]assistantwire.UIPlacementVisibility{
	{"web:regular", MessageFooter, "core/message.select-text", "visibility"}: more,
}

// Standard is what Web releases: every listed value is taken, everything else on Web is as it was before, mounts
// included, and no other host changed at all. Entries added later are not in the snapshot and do not matter here.
func TestStandardIsTheReviewedListAndNothingElseChanged(t *testing.T) {
	values := readTemplateValues(t)
	want := map[leafKey]any{}
	orders := map[leafKey][]assistantwire.UIPlacementID{}
	for scope, listed := range values.Scopes {
		for _, entry := range listed.Entries {
			if v := entry.Visibility; v != nil {
				key := leafKey{scope, entry.RegionID, entry.ID, "visibility"}
				want[key] = v.Standard
				if kept, ok := keptReachable[key]; ok {
					want[key] = kept
				}
			}
			if v := entry.Slot; v != nil {
				want[leafKey{scope, entry.RegionID, entry.ID, "slot"}] = v.Standard
			}
			if v := entry.Variant; v != nil {
				want[leafKey{scope, entry.RegionID, entry.ID, "entry_variant"}] = v.Standard
			}
		}
		for region, listed := range listed.Regions {
			want[leafKey{scope, region, "", "limit"}] = listed.Limit.Standard
			want[leafKey{scope, region, "", "variant"}] = listed.Variant.Standard
		}
		for region, order := range listed.Order {
			orders[leafKey{scope, region, "", "order"}] = order
		}
	}
	now := map[string]releasedSnapshot{}
	for _, host := range assistantwire.UIPlacementHosts {
		for _, bucket := range ReleasedForHost(host) {
			row := snapshotOf(bucket)
			now[row.name()] = row
		}
	}
	raw, err := os.ReadFile("testdata/released_before_templates.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for line := range strings.Lines(string(raw)) {
		var before releasedSnapshot
		if err := json.Unmarshal([]byte(line), &before); err != nil {
			t.Fatal(err)
		}
		after, ok := now[before.name()]
		if !ok {
			t.Errorf("%s is gone", before.name())
			continue
		}
		expect := func(leaf string, id assistantwire.UIPlacementID, old, got any) {
			key := leafKey{before.Scope, before.Region, id, leaf}
			value, listed := want[key]
			if !listed {
				value = old
			}
			delete(want, key)
			checked++
			if got != value {
				t.Errorf("%+v = %v, want %v (listed: %v)", key, got, value, listed)
			}
		}
		if before.Limit != nil || after.Limit != nil {
			if before.Limit == nil || after.Limit == nil {
				t.Errorf("%s gained or lost its limit", before.name())
			} else {
				expect("limit", "", *before.Limit, *after.Limit)
			}
		}
		expect("variant", "", before.Variant, after.Variant)
		rows := map[string][]string{}
		for _, entry := range after.Entries {
			fields := strings.Split(entry+"   ", " ")
			rows[fields[0]] = fields
		}
		var ids, got []assistantwire.UIPlacementID
		for _, entry := range before.Entries {
			old := strings.Split(entry+"   ", " ")
			id := assistantwire.UIPlacementID(old[0])
			ids = append(ids, id)
			row := rows[old[0]]
			if row == nil {
				t.Errorf("%s lost %s", before.name(), id)
				continue
			}
			expect("visibility", id, assistantwire.UIPlacementVisibility(old[1]), assistantwire.UIPlacementVisibility(row[1]))
			expect("slot", id, assistantwire.UIPlacementSlotID(old[2]), assistantwire.UIPlacementSlotID(row[2]))
			expect("entry_variant", id, assistantwire.UIPlacementEntryVariantID(old[3]), assistantwire.UIPlacementEntryVariantID(row[3]))
		}
		for _, entry := range after.Entries {
			if id := assistantwire.UIPlacementID(strings.Fields(entry)[0]); slices.Contains(ids, id) {
				got = append(got, id)
			}
		}
		if listed, ok := orders[leafKey{before.Scope, before.Region, "", "order"}]; ok {
			// The list names the entries it places. The rest follow, in the order they had.
			rest := slices.DeleteFunc(slices.Clone(ids), func(id assistantwire.UIPlacementID) bool { return slices.Contains(listed, id) })
			placed := slices.DeleteFunc(slices.Clone(listed), func(id assistantwire.UIPlacementID) bool { return !slices.Contains(ids, id) })
			ids = append(placed, rest...)
		}
		if !slices.Equal(got, ids) {
			t.Errorf("%s order = %v, want %v", before.name(), got, ids)
		}
	}
	for key := range want {
		t.Errorf("%+v is listed but was never released", key)
	}
	if checked < 2000 {
		t.Fatalf("checked only %d values", checked)
	}
}

// What Web recommends is what it releases for every listed value, so nobody is offered the old values back.
func TestListedValuesAreRecommendedToo(t *testing.T) {
	catalog := PublicCatalog()
	for scope, values := range readTemplateValues(t).Scopes {
		for _, value := range values.Entries {
			region, _ := catalog.Region(value.RegionID)
			for _, entry := range region.Entries() {
				if entry.ID() != value.ID {
					continue
				}
				state, _ := entry.Scope(scope)
				released, recommended := state.Released(), state.Recommended()
				if released.Visibility() != recommended.Visibility() || released.Slot() != recommended.Slot() || released.Variant() != recommended.Variant() {
					t.Errorf("%s %s releases %+v and recommends %+v", scope, value.ID, released, recommended)
				}
			}
		}
	}
}

// releasedSnapshot is one released bucket as it was before the Web templates, an entry a line: id, visibility, slot
// and variant.
type releasedSnapshot struct {
	Scope   assistantwire.UIPlacementScope     `json:"scope"`
	Region  assistantwire.UIPlacementRegionID  `json:"region"`
	Mount   assistantwire.UIPlacementMountID   `json:"mount,omitempty"`
	Limit   *int                               `json:"limit,omitempty"`
	Variant assistantwire.UIPlacementVariantID `json:"variant,omitempty"`
	Entries []string                           `json:"entries"`
}

func (s releasedSnapshot) name() string {
	return strings.TrimSpace(s.Scope.String() + " " + s.Region.String() + " " + s.Mount.String())
}

func snapshotOf(bucket assistantwire.UIPlacementResolvedBucket) releasedSnapshot {
	out := releasedSnapshot{Scope: bucket.Scope, Region: bucket.RegionID, Mount: bucket.Mount, Limit: bucket.Limit, Variant: bucket.Variant}
	for _, entry := range bucket.Entries {
		out.Entries = append(out.Entries, strings.TrimSpace(strings.Join([]string{
			entry.ID.String(), string(entry.Visibility), entry.Slot.String(), entry.Variant.String()}, " ")))
	}
	return out
}
