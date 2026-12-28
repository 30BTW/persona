package collabport

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestLarkCommandUnicodeCaseLengthChangeDoesNotPanicOrCorrupt(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		wantTopic string
		wantNames []string
		wantOK    bool
	}{
		{
			name:      "expanding uppercase runes before empty members list does not panic",
			in:        "/roundtable ȺȾ members:",
			wantTopic: "ȺȾ",
			wantNames: []string{},
			wantOK:    true,
		},
		{
			name:      "turkish dotted I before empty members list",
			in:        "/roundtable İstanbul members:",
			wantTopic: "İstanbul",
			wantNames: []string{},
			wantOK:    true,
		},
		{
			name:      "turkish dotted I before tight members list",
			in:        "/roundtable İstanbul members:Fable,Carbon",
			wantTopic: "İstanbul",
			wantNames: []string{"Fable", "Carbon"},
			wantOK:    true,
		},
		{
			name:      "multiple expanding uppercase runes before uppercase MEMBERS",
			in:        "/roundtable İİİ release MEMBERS: Fable, Carbon",
			wantTopic: "İİİ release",
			wantNames: []string{"Fable", "Carbon"},
			wantOK:    true,
		},
		{
			name:      "expanding uppercase runes before CJK label",
			in:        "/圆桌 ȺȾ 发布 成员：Fable、Carbon",
			wantTopic: "ȺȾ 发布",
			wantNames: []string{"Fable", "Carbon"},
			wantOK:    true,
		},
		{
			name:      "expanding uppercase runes before fullwidth members colon",
			in:        "/roundtable İstanbul Members：Fable",
			wantTopic: "İstanbul",
			wantNames: []string{"Fable"},
			wantOK:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			topic, names, ok := LarkCommand(tc.in)
			if ok != tc.wantOK || topic != tc.wantTopic || !slices.Equal(names, tc.wantNames) {
				t.Fatalf("LarkCommand(%q) = (topic=%q, names=%v, ok=%v), want (%q, %v, %v)",
					tc.in, topic, names, ok, tc.wantTopic, tc.wantNames, tc.wantOK)
			}
		})
	}
}

func TestLarkInterjectionAskIsCaseInsensitive(t *testing.T) {
	cases := []struct {
		in        string
		wantKind  string
		wantName  string
		wantExtra string
	}{
		{"/Ask Fable check rollback", LarkKindAsk, "Fable", "check rollback"},
		{"/ASK Carbon", LarkKindAsk, "Carbon", ""},
		{"/aSk Fable   look closely", LarkKindAsk, "Fable", "look closely"},
		{"/Asking Fable", LarkKindTakeover, "", "/Asking Fable"},
		{"/Ask", LarkKindTakeover, "", "/Ask"},
		{"/as\u212a Fable", LarkKindTakeover, "", "/as\u212a Fable"},
	}

	for _, tc := range cases {
		kind, name, extra := LarkInterjection(tc.in)
		if kind != tc.wantKind || name != tc.wantName || extra != tc.wantExtra {
			t.Errorf("LarkInterjection(%q) = (%q, %q, %q), want (%q, %q, %q)",
				tc.in, kind, name, extra, tc.wantKind, tc.wantName, tc.wantExtra)
		}
	}
}

func TestRapidLarkCommandAndInterjectionUnicodeSafety(t *testing.T) {
	topicTokens := []string{"İstanbul", "İ", "Ⱥ", "Ⱦ", "release", "发布", "🚀", "notes", "A", "z"}
	labels := []string{"members:", "MEMBERS:", "Members:", "members：", "Members：", "成员：", "成员:"}
	memberNames := []string{"Fable", "Carbon", "Atlas", "Nova"}
	askSpellings := []string{"/ask", "/Ask", "/ASK", "/aSk", "/asK"}

	var expandingLabelHits, emptyMemberListHits, upperAskHits int

	rapid.Check(t, func(rt *rapid.T) {
		// 1. LarkCommand with Unicode topics that expand under strings.ToLower never panics,
		// produces valid UTF-8, and recovers exact topic and member names.
		nTok := rapid.IntRange(1, 6).Draw(rt, "nTok")
		parts := make([]string, nTok)
		hasExpanding := false
		for i := range nTok {
			tok := rapid.SampledFrom(topicTokens).Draw(rt, "tok")
			if strings.ContainsAny(tok, "İȺȾ") {
				hasExpanding = true
			}
			parts[i] = tok
		}
		rawTopic := strings.Join(parts, " ")
		withLabel := rapid.Bool().Draw(rt, "withLabel")
		cmd := "/roundtable " + rawTopic
		var wantNames []string
		if withLabel {
			if hasExpanding {
				expandingLabelHits++
			}
			label := rapid.SampledFrom(labels).Draw(rt, "label")
			nMembers := rapid.IntRange(0, 3).Draw(rt, "nMembers")
			wantNames = make([]string, nMembers)
			for i := range nMembers {
				wantNames[i] = rapid.SampledFrom(memberNames).Draw(rt, "member")
			}
			if nMembers == 0 {
				emptyMemberListHits++
			}
			sep := rapid.SampledFrom([]string{",", ", ", "、", "，", " "}).Draw(rt, "sep")
			spaceAfter := rapid.SampledFrom([]string{"", " "}).Draw(rt, "spaceAfter")
			cmd += " " + label + spaceAfter + strings.Join(wantNames, sep)
		}

		gotTopic, gotNames, ok := LarkCommand(cmd)
		if !ok {
			rt.Fatalf("LarkCommand(%q) returned ok=false", cmd)
		}
		if !utf8.ValidString(gotTopic) {
			rt.Fatalf("LarkCommand(%q) returned invalid UTF-8 topic %q", cmd, gotTopic)
		}
		wantTopic := cutLarkBytes(strings.TrimSpace(rawTopic), 500)
		if gotTopic != wantTopic {
			rt.Fatalf("LarkCommand(%q) topic = %q, want %q", cmd, gotTopic, wantTopic)
		}
		if !slices.Equal(gotNames, wantNames) {
			rt.Fatalf("LarkCommand(%q) names = %v, want %v", cmd, gotNames, wantNames)
		}

		// 2. LarkInterjection handles any ASCII casing of /ask identically to lowercase /ask.
		spelling := rapid.SampledFrom(askSpellings).Draw(rt, "askSpelling")
		if spelling != "/ask" {
			upperAskHits++
		}
		target := rapid.SampledFrom(memberNames).Draw(rt, "askTarget")
		extra := rapid.SampledFrom([]string{"", "check tests", "看看细节"}).Draw(rt, "askExtra")
		msg := spelling + " " + target
		if extra != "" {
			msg += " " + extra
		}
		kind, name, gotExtra := LarkInterjection(msg)
		if kind != LarkKindAsk || name != target || gotExtra != extra {
			rt.Fatalf("LarkInterjection(%q) = (%q, %q, %q), want (%q, %q, %q)",
				msg, kind, name, gotExtra, LarkKindAsk, target, extra)
		}
	})

	if expandingLabelHits == 0 || emptyMemberListHits == 0 || upperAskHits == 0 {
		t.Fatalf("anti-vacuity: expandingLabelHits=%d emptyMemberListHits=%d upperAskHits=%d",
			expandingLabelHits, emptyMemberListHits, upperAskHits)
	}
}
