package botguard

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"pgregory.net/rapid"
)

type fakeCardUpdater struct {
	botport.Client
	calls   []string
	handler func(attempt int, messageID, card string) error
}

func (f *fakeCardUpdater) UpdateCard(_ context.Context, messageID, card string) error {
	attempt := len(f.calls)
	f.calls = append(f.calls, card)
	if f.handler != nil {
		return f.handler(attempt, messageID, card)
	}
	return nil
}

func TestRapidHandbackNeverRevivesAnOldCard(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		held := capabilitywire.FirstTenure()
		var cards []*botcard.CardAction
		for i := 0; i < 12; i++ {
			if rapid.Bool().Draw(rt, "handover and return") {
				held.Generation += 2
			}
			raw := rapid.SampledFrom([]string{`{"action":{"value":{"a":"ok"}}}`, `{"action":{"value":{"_menu":"1"},"option":"a=ok"}}`}).Draw(rt, "kind")
			a := new(botcard.CardAction)
			if err := json.Unmarshal([]byte(MarkCard(raw, held)), a); err != nil {
				rt.Fatal(err)
			}
			if !CurrentCard(a, held) {
				rt.Fatalf("fresh card rejected at %v", held)
			}
			for _, old := range cards {
				if CurrentCard(old, held) {
					rt.Fatal("old card revived")
				}
			}
			held.Owner = capabilitywire.OwnerExtension
			if CurrentCard(a, held) {
				rt.Fatal("inactive owner accepted")
			}
			held.Owner = capabilitywire.OwnerBuiltin
			held.Generation += 2
			cards = append(cards, a)
		}
	})
}

func TestUpdateCardTargetedDowngradeOrder(t *testing.T) {
	const (
		imgKey  = "img_v3_update_diagram_01"
		linkURL = "https://example.com/update-docs"
	)
	bothCard := testCardJSON(true, true, imgKey, linkURL)
	err99992402 := &botcard.APIError{Op: "update card", Code: 99992402, Msg: "field validation failed"}
	errNotCard := &botcard.APIError{Op: "update card", Code: 230001, Msg: "This message is NOT a card"}
	errOnlyInteractive := &botcard.APIError{Op: "update card", Code: 230001, Msg: "Only interactive messages can be updated"}

	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "230001 invalid image key", err: &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid image key"}},
		{name: "230001 invalid img_key", err: &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid img_key"}},
		{name: "230001 invalid image_key", err: &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid image_key"}},
		{name: "230001 image key is invalid", err: &botcard.APIError{Op: "update card", Code: 230001, Msg: "image key is invalid"}},
		{name: "230099 ErrCode 200570", err: &botcard.APIError{Op: "update card", Code: 230099, Msg: "Failed to create card content, ext=ErrCode: 200570"}},
		{name: "230099 invalid image keys phrase", err: &botcard.APIError{Op: "update card", Code: 230099, Msg: "Card Contains Invalid Image Keys"}},
	} {
		t.Run("invalid image error "+tc.name+" strips images first and preserves link buttons", func(t *testing.T) {
			api := &fakeCardUpdater{
				handler: func(_ int, _, card string) error {
					if strings.Contains(card, `"tag":"img"`) {
						return tc.err
					}
					return nil
				},
			}
			if err := UpdateCard(context.Background(), api, "om_1", botcard.TypeInteractive, bothCard, nil); err != nil {
				t.Fatalf("UpdateCard err = %v, want nil", err)
			}
			if len(api.calls) != 2 {
				t.Fatalf("calls = %d, want 2: %v", len(api.calls), api.calls)
			}
			if strings.Contains(api.calls[1], `"tag":"img"`) {
				t.Fatalf("attempt 2 still contains img element: %s", api.calls[1])
			}
			if !strings.Contains(api.calls[1], "open_url") || !strings.Contains(api.calls[1], linkURL) {
				t.Fatalf("attempt 2 lost valid link button: %s", api.calls[1])
			}
		})
	}

	t.Run("non-image 99992402 strips link buttons first and preserves valid images", func(t *testing.T) {
		api := &fakeCardUpdater{
			handler: func(_ int, _, card string) error {
				if strings.Contains(card, "open_url") {
					return err99992402
				}
				return nil
			},
		}
		if err := UpdateCard(context.Background(), api, "om_1", "", bothCard, nil); err != nil {
			t.Fatalf("UpdateCard err = %v, want nil", err)
		}
		if len(api.calls) != 2 {
			t.Fatalf("calls = %d, want 2", len(api.calls))
		}
		if strings.Contains(api.calls[1], "open_url") {
			t.Fatalf("attempt 2 still contains open_url: %s", api.calls[1])
		}
		if !strings.Contains(api.calls[1], `"tag":"img"`) || !strings.Contains(api.calls[1], imgKey) {
			t.Fatalf("attempt 2 lost valid image: %s", api.calls[1])
		}
	})

	t.Run("non-image 99992402 chains link strip then image strip when retry 1 also rejects", func(t *testing.T) {
		api := &fakeCardUpdater{
			handler: func(_ int, _, card string) error {
				if strings.Contains(card, "open_url") || strings.Contains(card, `"tag":"img"`) {
					return err99992402
				}
				return nil
			},
		}
		if err := UpdateCard(context.Background(), api, "om_1", botcard.TypeInteractive, bothCard, nil); err != nil {
			t.Fatalf("UpdateCard err = %v, want nil", err)
		}
		if len(api.calls) != 3 {
			t.Fatalf("calls = %d, want 3 (orig -> links stripped -> both stripped)", len(api.calls))
		}
		if strings.Contains(api.calls[1], "open_url") || !strings.Contains(api.calls[1], `"tag":"img"`) {
			t.Fatalf("attempt 2 should strip link buttons only: %s", api.calls[1])
		}
		if strings.Contains(api.calls[2], "open_url") || strings.Contains(api.calls[2], `"tag":"img"`) {
			t.Fatalf("attempt 3 should strip both link buttons and images: %s", api.calls[2])
		}
	})

	t.Run("invalid image error chains image strip then link strip when retry 1 also rejects", func(t *testing.T) {
		errBadImg := &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid image key"}
		api := &fakeCardUpdater{
			handler: func(_ int, _, card string) error {
				if strings.Contains(card, `"tag":"img"`) {
					return errBadImg
				}
				if strings.Contains(card, "open_url") {
					return err99992402
				}
				return nil
			},
		}
		if err := UpdateCard(context.Background(), api, "om_1", botcard.TypeInteractive, bothCard, nil); err != nil {
			t.Fatalf("UpdateCard err = %v, want nil", err)
		}
		if len(api.calls) != 3 {
			t.Fatalf("calls = %d, want 3 (orig -> images stripped -> both stripped)", len(api.calls))
		}
		if strings.Contains(api.calls[1], `"tag":"img"`) || !strings.Contains(api.calls[1], "open_url") {
			t.Fatalf("attempt 2 should strip images only: %s", api.calls[1])
		}
		if strings.Contains(api.calls[2], `"tag":"img"`) || strings.Contains(api.calls[2], "open_url") {
			t.Fatalf("attempt 3 should strip both images and link buttons: %s", api.calls[2])
		}
	})

	for _, tc := range []struct {
		name     string
		firstErr error
		retryErr error
	}{
		{
			name:     "NotCard after non-image retry 1 stops immediately",
			firstErr: err99992402,
			retryErr: errNotCard,
		},
		{
			name:     "Only interactive after invalid-image retry 1 stops immediately",
			firstErr: &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid image key"},
			retryErr: errOnlyInteractive,
		},
		{
			name:     "NotCard after 230099/200570 retry 1 stops immediately",
			firstErr: &botcard.APIError{Op: "update card", Code: 230099, Msg: "ErrCode: 200570"},
			retryErr: errNotCard,
		},
		{
			name:     "rate limit after retry 1 stops immediately",
			firstErr: err99992402,
			retryErr: &botcard.APIError{Op: "update card", Code: 230020, Msg: "rate limited"},
		},
		{
			name:     "context canceled after retry 1 stops immediately",
			firstErr: err99992402,
			retryErr: context.Canceled,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeCardUpdater{
				handler: func(attempt int, _, _ string) error {
					if attempt == 0 {
						return tc.firstErr
					}
					return tc.retryErr
				},
			}
			err := UpdateCard(context.Background(), api, "om_1", "", bothCard, nil)
			if !errors.Is(err, tc.retryErr) {
				t.Fatalf("err = %v, want %v", err, tc.retryErr)
			}
			if len(api.calls) != 2 {
				t.Fatalf("calls = %d, want 2 (must stop after retry 1 without second downgrade)", len(api.calls))
			}
		})
	}

	t.Run("initial NotCard never triggers stripping", func(t *testing.T) {
		api := &fakeCardUpdater{
			handler: func(int, string, string) error { return errNotCard },
		}
		err := UpdateCard(context.Background(), api, "om_1", "", bothCard, nil)
		if !botcard.NotCard(err) {
			t.Fatalf("err = %v, want NotCard", err)
		}
		if len(api.calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(api.calls))
		}
	})

	t.Run("known non-interactive kind fails locally without calling API", func(t *testing.T) {
		api := &fakeCardUpdater{}
		err := UpdateCard(context.Background(), api, "om_1", botcard.TypePost, bothCard, nil)
		if !botcard.NotCard(err) {
			t.Fatalf("err = %v, want NotCard", err)
		}
		if len(api.calls) != 0 {
			t.Fatalf("calls = %d, want 0", len(api.calls))
		}
	})

	t.Run("unrelated 230001 invalid receive_id fails fast without downgrade", func(t *testing.T) {
		errReceiveID := &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid receive_id"}
		api := &fakeCardUpdater{
			handler: func(int, string, string) error { return errReceiveID },
		}
		err := UpdateCard(context.Background(), api, "om_1", "", bothCard, nil)
		if !errors.Is(err, errReceiveID) {
			t.Fatalf("err = %v, want %v", err, errReceiveID)
		}
		if len(api.calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(api.calls))
		}
	})

	t.Run("unrelated 230001 invalid open_id preserves image on first retry", func(t *testing.T) {
		errOpenID := &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid open_id"}
		api := &fakeCardUpdater{
			handler: func(_ int, _, card string) error {
				if strings.Contains(card, "open_url") {
					return errOpenID
				}
				return nil
			},
		}
		if err := UpdateCard(context.Background(), api, "om_1", "", bothCard, nil); err != nil {
			t.Fatalf("UpdateCard err = %v, want nil", err)
		}
		if len(api.calls) != 2 || !strings.Contains(api.calls[1], imgKey) || strings.Contains(api.calls[1], "open_url") {
			t.Fatalf("calls = %v, want 2 calls stripping link first and preserving image", api.calls)
		}
	})

	t.Run("image-only card on 99992402 skips no-op link strip and strips images on retry", func(t *testing.T) {
		imgOnlyCard := testCardJSON(true, false, imgKey, "")
		api := &fakeCardUpdater{
			handler: func(_ int, _, card string) error {
				if strings.Contains(card, `"tag":"img"`) {
					return err99992402
				}
				return nil
			},
		}
		if err := UpdateCard(context.Background(), api, "om_1", "", imgOnlyCard, nil); err != nil {
			t.Fatalf("UpdateCard err = %v, want nil", err)
		}
		if len(api.calls) != 2 || strings.Contains(api.calls[1], `"tag":"img"`) {
			t.Fatalf("calls = %d, want 2 with image stripped on retry", len(api.calls))
		}
	})

	t.Run("link-only card on 230001 invalid image key skips no-op image strip and strips links on retry", func(t *testing.T) {
		linkOnlyCard := testCardJSON(false, true, "", linkURL)
		errBadImg := &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid image key"}
		api := &fakeCardUpdater{
			handler: func(_ int, _, card string) error {
				if strings.Contains(card, "open_url") {
					return errBadImg
				}
				return nil
			},
		}
		if err := UpdateCard(context.Background(), api, "om_1", "", linkOnlyCard, nil); err != nil {
			t.Fatalf("UpdateCard err = %v, want nil", err)
		}
		if len(api.calls) != 2 || strings.Contains(api.calls[1], "open_url") {
			t.Fatalf("calls = %d, want 2 with link stripped on retry", len(api.calls))
		}
	})
}

func drawUpdateCardError(rt *rapid.T, label string) error {
	kind := rapid.SampledFrom([]string{
		"ok",
		"200570_code",
		"200570_phrase",
		"230001_invalid_image_key",
		"230001_invalid_img_key",
		"230001_invalid_image_key_underscore",
		"230001_image_key_is_invalid",
		"card_rejected_230099",
		"card_rejected_99992402",
		"card_rejected_230025",
		"card_rejected_230001_open_url",
		"card_rejected_230001_open_id",
		"not_card_230001",
		"only_interactive_230001",
		"non_content_230001_receive_id",
		"non_content_230002",
		"non_content_230020",
		"non_content_99991672",
		"non_content_canceled",
	}).Draw(rt, label)
	switch kind {
	case "ok":
		return nil
	case "200570_code":
		return &botcard.APIError{Op: "update card", Code: 230099, Msg: "Failed to create card content, ext=ErrCode: 200570"}
	case "200570_phrase":
		return &botcard.APIError{Op: "update card", Code: 230099, Msg: "Card Contains Invalid Image Keys"}
	case "230001_invalid_image_key":
		return &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid image key"}
	case "230001_invalid_img_key":
		return &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid img_key"}
	case "230001_invalid_image_key_underscore":
		return &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid image_key"}
	case "230001_image_key_is_invalid":
		return &botcard.APIError{Op: "update card", Code: 230001, Msg: "image key is invalid"}
	case "card_rejected_230099":
		return &botcard.APIError{Op: "update card", Code: 230099, Msg: "Failed to create card content"}
	case "card_rejected_99992402":
		return &botcard.APIError{Op: "update card", Code: 99992402, Msg: "field validation failed"}
	case "card_rejected_230025":
		return &botcard.APIError{Op: "update card", Code: 230025, Msg: "card size exceeded"}
	case "card_rejected_230001_open_url":
		return &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid open_url"}
	case "card_rejected_230001_open_id":
		return &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid open_id"}
	case "not_card_230001":
		return &botcard.APIError{Op: "update card", Code: 230001, Msg: "This message is NOT a card"}
	case "only_interactive_230001":
		return &botcard.APIError{Op: "update card", Code: 230001, Msg: "Only interactive messages can be updated"}
	case "non_content_230001_receive_id":
		return &botcard.APIError{Op: "update card", Code: 230001, Msg: "invalid receive_id"}
	case "non_content_230002":
		return &botcard.APIError{Op: "update card", Code: 230002, Msg: "bot not in chat"}
	case "non_content_230020":
		return &botcard.APIError{Op: "update card", Code: 230020, Msg: "rate limit"}
	case "non_content_99991672":
		return &botcard.APIError{Op: "update card", Code: 99991672, Msg: "missing permission"}
	default:
		return context.Canceled
	}
}

// TestUpdateCardDowngradeAndNotCardRapid checks UpdateCard across randomized card shapes and
// error sequences to verify targeted downgrade ordering, immediate halt on NotCard or any
// non-CardRejected error (including after retry 1), and bounded distinct retry payloads.
func TestUpdateCardDowngradeAndNotCardRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hasImage := rapid.Bool().Draw(rt, "has_image")
		hasLinkButtons := rapid.Bool().Draw(rt, "has_link_buttons")
		cardJSON, _, _ := drawRandomizedCard(rt, hasImage, hasLinkButtons)

		errs := [3]error{
			drawUpdateCardError(rt, "err_0"),
			drawUpdateCardError(rt, "err_1"),
			drawUpdateCardError(rt, "err_2"),
		}
		var observed []error
		api := &fakeCardUpdater{
			handler: func(attempt int, _, _ string) error {
				err := errs[attempt]
				observed = append(observed, err)
				return err
			},
		}

		gotErr := UpdateCard(context.Background(), api, "om_rapid", "", cardJSON, nil)

		if len(api.calls) == 0 || len(api.calls) > 3 {
			rt.Fatalf("calls = %d, want in [1, 3]", len(api.calls))
		}
		if gotErr != observed[len(observed)-1] {
			rt.Fatalf("returned err = %v, want last observed err %v", gotErr, observed[len(observed)-1])
		}

		// Non-CardRejected or NotCard on any attempt stops immediately with no further call.
		for i, e := range observed {
			if e == nil || botcard.NotCard(e) || !botcard.CardRejected(e) {
				if i != len(observed)-1 {
					rt.Fatalf("attempt %d returned terminal err %v, yet %d total calls ran", i, e, len(observed))
				}
			}
		}

		// On a card with both images and link buttons, retry 1 obeys targeted priority.
		if hasImage && hasLinkButtons && len(api.calls) >= 2 {
			if isInvalidImageKeyError(observed[0]) {
				if strings.Contains(api.calls[1], `"tag":"img"`) || !strings.Contains(api.calls[1], "open_url") {
					rt.Fatalf("invalid-image err %v dropped links before stripping images: %s", observed[0], api.calls[1])
				}
			} else {
				if strings.Contains(api.calls[1], "open_url") || !strings.Contains(api.calls[1], `"tag":"img"`) {
					rt.Fatalf("non-image err %v dropped images before stripping links: %s", observed[0], api.calls[1])
				}
			}
		}

		// Every retry payload must strictly differ from the previous attempt.
		for i := 1; i < len(api.calls); i++ {
			if api.calls[i] == api.calls[i-1] {
				rt.Fatalf("attempt %d repeated identical card payload", i)
			}
		}
	})
}

// TestPostCardAndUpdateCardSharedFirstDowngradeRapid verifies that PostCard and UpdateCard always
// choose the exact same first-downgrade transformation for any CardRejected error on a card with
// both images and link buttons.
func TestPostCardAndUpdateCardSharedFirstDowngradeRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cardJSON, imgKey, linkURL := drawRandomizedCard(rt, true, true)
		rejectErr := rapid.SampledFrom([]error{
			&botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content, ext=ErrCode: 200570"},
			&botcard.APIError{Op: "reply", Code: 230099, Msg: "Card Contains Invalid Image Keys"},
			&botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid image key"},
			&botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid img_key"},
			&botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid image_key"},
			&botcard.APIError{Op: "reply", Code: 230001, Msg: "image key is invalid"},
			&botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"},
			&botcard.APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"},
			&botcard.APIError{Op: "reply", Code: 230025, Msg: "card size exceeded"},
			&botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid open_url"},
			&botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid open_id"},
			&botcard.APIError{Op: "reply", Code: 200621, Msg: "card schema rejected"},
			&botcard.APIError{Op: "reply", Code: 200830, Msg: "card validation failed"},
		}).Draw(rt, "card_rejected_err")

		postCalls := 0
		postSender := &fakeDeliverySender{
			handler: func(fakeDeliveryCall) error {
				postCalls++
				if postCalls == 1 {
					return rejectErr
				}
				return nil
			},
		}
		if _, err := PostCard(context.Background(), postSender, "oc_rapid", "om_p", cardJSON, "fallback", "parity", false, true, nil, nil, nil); err != nil {
			rt.Fatalf("PostCard err = %v", err)
		}

		updater := &fakeCardUpdater{
			handler: func(attempt int, _, _ string) error {
				if attempt == 0 {
					return rejectErr
				}
				return nil
			},
		}
		if err := UpdateCard(context.Background(), updater, "om_p", botcard.TypeInteractive, cardJSON, nil); err != nil {
			rt.Fatalf("UpdateCard err = %v", err)
		}

		pCalls := postSender.snapshot()
		if len(pCalls) != 2 || len(updater.calls) != 2 {
			rt.Fatalf("call counts mismatch: post=%d update=%d", len(pCalls), len(updater.calls))
		}
		if pCalls[1].content != updater.calls[1] {
			rt.Fatalf("first downgrade diverged for err %v:\npost:   %s\nupdate: %s", rejectErr, pCalls[1].content, updater.calls[1])
		}
		if isInvalidImageKeyError(rejectErr) {
			if strings.Contains(updater.calls[1], `"tag":"img"`) || !strings.Contains(updater.calls[1], linkURL) {
				rt.Fatalf("invalid-image err %v should strip img and keep %s: %s", rejectErr, linkURL, updater.calls[1])
			}
		} else {
			if strings.Contains(updater.calls[1], "open_url") || !strings.Contains(updater.calls[1], imgKey) {
				rt.Fatalf("non-image err %v should strip open_url and keep %s: %s", rejectErr, imgKey, updater.calls[1])
			}
		}
		if pCalls[0].uuid == pCalls[1].uuid || len(pCalls[0].uuid) > MaxUUID || len(pCalls[1].uuid) > MaxUUID {
			rt.Fatalf("PostCard invalid UUIDs: %q, %q", pCalls[0].uuid, pCalls[1].uuid)
		}
	})
}
