package settingshape

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

type segA struct {
	v struct {
		One *bool `json:"one,omitempty"`
	}
}

func (s segA) MarshalJSON() ([]byte, error)  { return json.Marshal(s.v) }
func (s *segA) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &s.v) }
func (*segA) SegmentKeys() []string          { return []string{"one"} }

type twoSegments struct{ A, B segA }

func (v *twoSegments) SettingSegments() []Segment { return []Segment{&v.A, &v.B} }

type fieldAndSegment struct {
	One bool `json:"ONE"`
	A   segA `json:"-"`
}

func (v *fieldAndSegment) SettingSegments() []Segment { return []Segment{&v.A} }

func TestSegmentKeysAreClaimedOnce(t *testing.T) {
	for name, err := range map[string]error{
		"two segments":        CheckRoundTrip[twoSegments]([]byte(`{}`)),
		"a field, other case": CheckRoundTrip[fieldAndSegment]([]byte(`{}`)),
	} {
		if err == nil || !strings.Contains(err.Error(), "declared twice") {
			t.Errorf("%s: err = %v, want the shared member refused", name, err)
		}
	}
}

func TestDeclaredFieldHidesSegmentMember(t *testing.T) {
	stored := true
	seg := &segA{}
	seg.v.One = &stored
	for _, tc := range []struct {
		fields any
		want   string
	}{
		{struct {
			One int `json:"one"`
		}{7}, `{"one":7}`},
		{struct {
			One int `json:"one,omitempty"`
		}{}, `{}`},
		{struct {
			Two int `json:"two"`
		}{2}, `{"two":2,"one":true}`},
	} {
		if got, err := MarshalFlat(tc.fields, []Segment{seg}); err != nil || string(got) != tc.want {
			t.Errorf("MarshalFlat(%+v) = %s, %v; want %s", tc.fields, got, err, tc.want)
		}
	}
}

func TestDeclaredFieldKeepsItsMemberFromSegment(t *testing.T) {
	var request struct {
		One json.RawMessage `json:"one"`
	}
	seg := &segA{}
	if err := UnmarshalSegments([]byte(`{"ONE":"its own check refuses this","two":2}`), &request, []Segment{seg}); err != nil || seg.v.One != nil {
		t.Errorf("segment read a member the request declares: %v, %v", seg.v.One, err)
	}
	if err := UnmarshalSegments([]byte(`{"one":true}`), &struct{}{}, []Segment{seg}); err != nil || seg.v.One == nil || !*seg.v.One {
		t.Errorf("segment did not read its member: %v, %v", seg.v.One, err)
	}
}

// Leaving out a member the request declares must not change how the others decode: sent twice, in another case, or null.
func TestHiddenMemberLeavesRepeatsAsSent(t *testing.T) {
	type stored struct {
		One    *bool           `json:"one"`
		Number json.RawMessage `json:"number"`
		Hidden *bool           `json:"hidden"`
	}
	var request struct {
		Hidden json.RawMessage `json:"hidden"`
	}
	for _, data := range []string{
		`{"one":true,"ONE":false,"hidden":1}`,
		`{"ONE":false,"hidden":1,"one":true}`,
		`{"hidden":1,"one":1,"one":false}`,
		`{"one":false,"HIDDEN":1,"ONE":null}`,
		`{"Hidden":1,"\u006fne":true,"number":12345678901234567890}`,
		`{"hidden":1}`, `{}`, `null`, `[true]`,
	} {
		seg := &segOf[stored]{}
		err := UnmarshalSegments([]byte(data), &request, []Segment{seg})
		var want stored
		wantErr := json.Unmarshal([]byte(hiddenMember.ReplaceAllString(data, `"unknown":`)), &want)
		if (err == nil) != (wantErr == nil) || !reflect.DeepEqual(seg.v, want) {
			t.Errorf("%s: %+v, %v; want %+v, %v", data, seg.v, err, want, wantErr)
		}
	}
}

var hiddenMember = regexp.MustCompile(`(?i)"hidden":`)

type segOf[T any] struct{ v T }

func (s segOf[T]) MarshalJSON() ([]byte, error)  { return json.Marshal(s.v) }
func (s *segOf[T]) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &s.v) }
func (*segOf[T]) SegmentKeys() []string          { return Keys[T]() }

func TestWrongTypeLeavesOtherMembersDecoded(t *testing.T) {
	for _, data := range []string{`{"two":"x","one":true,"three":3}`, `{"two":2,"bad":0,"one":true,"three":3}`} {
		var fields struct {
			Two   int    `json:"two"`
			Bad   string `json:"bad"`
			Three int    `json:"three"`
		}
		seg := &segA{}
		if err := UnmarshalFlat([]byte(data), &fields, []Segment{seg}); err == nil || seg.v.One == nil || fields.Three != 3 {
			t.Errorf("%s: err = %v, segment %v, fields %+v; want an error and the rest decoded", data, err, seg.v.One, fields)
		}
	}
}
