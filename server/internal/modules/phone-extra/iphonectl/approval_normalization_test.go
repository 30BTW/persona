package iphonectl

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestApprovalNormalizesCustomWordsAndAppBundleIDs(t *testing.T) {
	t.Run("custom Rules.Words with uppercase or extra spaces still trigger approval", func(t *testing.T) {
		r := Rules{
			Words: map[Sensitivity][]string{
				Payment:     {"  Wire   Transfer "},
				Deletion:    {"Archive Forever"},
				SendMessage: {"Publish Now"},
				Password:    {"One-Time   Code"},
			},
		}
		cases := []struct {
			name string
			step Step
			el   Element
			want Sensitivity
		}{
			{
				name: "payment custom phrase with mixed case and extra spaces",
				step: Step{Action: ActTap, Target: &Target{N: 1}},
				el:   el(RoleButton, "wire transfer now", 0, 0, 100, 40),
				want: Payment,
			},
			{
				name: "deletion custom phrase with mixed case",
				step: Step{Action: ActTap, Target: &Target{N: 1}},
				el:   el(RoleButton, "archive forever", 0, 0, 100, 40),
				want: Deletion,
			},
			{
				name: "send custom phrase with mixed case",
				step: Step{Action: ActTap, Target: &Target{N: 1}},
				el:   el(RoleButton, "publish now", 0, 0, 100, 40),
				want: SendMessage,
			},
			{
				name: "password custom phrase with mixed case and spacing",
				step: Step{Action: ActType, Target: &Target{N: 1}, Text: "123456"},
				el:   el("textField", "one-time code", 0, 0, 100, 40),
				want: Password,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				scr := number(nil, snapshot{App: exampleApp, Elements: []Element{tc.el}})
				v := r.Check(tc.step, Touch{Target: &scr.Elements[0]}, scr)
				if !slices.Contains(v.Needs, tc.want) {
					t.Fatalf("Check(%s %q) needs=%v, want %q", tc.step.Action, tc.el.Label, v.Needs, tc.want)
				}
			})
		}
	})

	t.Run("blank custom phrase does not falsely match every element", func(t *testing.T) {
		r := Rules{Words: map[Sensitivity][]string{Payment: {"   ", ""}}}
		scr := number(nil, snapshot{App: exampleApp, Elements: []Element{el(RoleButton, "Back", 0, 0, 50, 30)}})
		v := r.Check(Step{Action: ActTap, Target: &Target{N: 1}}, Touch{Target: &scr.Elements[0]}, scr)
		if len(v.Needs) != 0 {
			t.Fatalf("blank custom phrase matched Back: %+v", v)
		}
	})

	t.Run("payment and messaging bundle IDs match case-insensitively and ignore spaces", func(t *testing.T) {
		r := Rules{
			PaymentApps:   []string{" com.example.BankPay "},
			MessagingApps: []string{" com.example.TeamChat "},
		}
		for _, app := range []App{
			{BundleID: "com.apple.passbook"},
			{BundleID: " COM.APPLE.PASSBOOK "},
			{BundleID: "com.example.bankpay"},
		} {
			scr := number(nil, snapshot{App: app, Elements: []Element{el("cell", "Card", 0, 0, 100, 40)}})
			v := r.Check(Step{Action: ActTap, Target: &Target{N: 1}}, Touch{Target: &scr.Elements[0]}, scr)
			if !slices.Contains(v.Needs, Payment) {
				t.Fatalf("tap in payment app %q bypassed Payment approval: %+v", app.BundleID, v)
			}
		}
		for _, app := range []App{
			{BundleID: "com.apple.mobilesms"},
			{BundleID: " com.apple.MobileSMS "},
			{BundleID: "com.example.teamchat"},
		} {
			scr := number(nil, snapshot{App: app})
			v := r.Check(Step{Action: ActKey, Key: "return"}, Touch{}, scr)
			if !slices.Contains(v.Needs, SendMessage) {
				t.Fatalf("return key in messaging app %q bypassed SendMessage approval: %+v", app.BundleID, v)
			}
		}
	})

	t.Run("typing with unknown focus flags visible non-secure OTP or PIN field", func(t *testing.T) {
		otp := el("textField", "Verification code", 0, 80, 200, 40)
		plain := el("textField", "Email", 0, 20, 200, 40)
		scr := number(nil, snapshot{App: exampleApp, Elements: []Element{plain, otp}})
		v := testRules.Check(Step{Action: ActType, Text: "123456"}, Touch{}, scr)
		if !slices.Contains(v.Needs, Password) {
			t.Fatalf("ActType with unknown focus and visible Verification code field bypassed Password approval: %+v", v)
		}
	})
}

func TestRapidApprovalNormalizationInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		wordA := rapid.SampledFrom([]string{"wire", "confirm", "archive", "otp"}).Draw(rt, "wordA")
		wordB := rapid.SampledFrom([]string{"transfer", "payment", "forever", "code"}).Draw(rt, "wordB")
		pad := rapid.SampledFrom([]string{"", " ", "  \t "}).Draw(rt, "pad")
		sep := rapid.SampledFrom([]string{" ", "   "}).Draw(rt, "sep")
		phrase := pad + strings.ToUpper(wordA) + sep + strings.ToTitle(wordB) + pad
		label := wordA + " " + wordB + rapid.SampledFrom([]string{"", " now", ": confirm"}).Draw(rt, "tail")

		if _, ok := matches(label, []string{phrase}); !ok {
			rt.Fatalf("matches(%q, [%q]) = false, want true", label, phrase)
		}
		if _, ok := matches(label, []string{pad}); ok {
			rt.Fatalf("matches(%q, [%q]) = true for blank phrase", label, pad)
		}

		bundle := rapid.SampledFrom([]string{"com.apple.Passbook", "com.example.PayApp"}).Draw(rt, "bundle")
		r := Rules{PaymentApps: []string{pad + strings.ToUpper(bundle) + pad}}
		if !r.payment(App{BundleID: pad + strings.ToLower(bundle) + pad}) {
			rt.Fatalf("payment(%q) = false with normalized config", bundle)
		}
		if r.payment(App{BundleID: ""}) {
			rt.Fatalf("payment(empty) = true")
		}
	})
}
