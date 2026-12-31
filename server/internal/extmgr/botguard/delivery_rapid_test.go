package botguard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/botcard"
	"pgregory.net/rapid"
)

func drawRandomizedCard(rt *rapid.T, hasImage, hasLinkButtons bool) (cardJSON, imgKey, linkURL string) {
	title := rapid.SampledFrom([]string{"Report", "Status", "Diagram", "Summary"}).Draw(rt, "title")
	body := rapid.SampledFrom([]string{
		"Summary body text.",
		"Details with inline `status` note.",
		"Result ready for review.",
	}).Draw(rt, "body")
	c := botcard.NewCard(title, botcard.Blue, title).Markdown(body)
	if hasImage {
		imgSuffix := rapid.StringMatching(`[a-z0-9]{6,12}`).Draw(rt, "img_suffix")
		imgKey = "img_v3_" + imgSuffix
		alt := rapid.SampledFrom([]string{"Diagram", "Chart", "Snapshot"}).Draw(rt, "img_alt")
		if rapid.Bool().Draw(rt, "img_in_panel") {
			c.PanelElements("Preview", true, botcard.ImageBlock(imgKey, alt))
		} else {
			c.Body.Elements = append(c.Body.Elements, botcard.ImageBlock(imgKey, alt))
		}
	}
	if hasLinkButtons {
		slug := rapid.StringMatching(`[a-z0-9]{3,10}`).Draw(rt, "link_slug")
		linkURL = "https://example.com/" + slug
		c.Link("Open", linkURL)
		if rapid.Bool().Draw(rt, "second_link") {
			c.Link("More", "https://example.com/more/"+slug)
		}
	}
	return c.JSON(), imgKey, linkURL
}

func drawUUIDInputs(rt *rapid.T) (replyTo, key string, inThread bool) {
	switch rapid.IntRange(0, 2).Draw(rt, "reply_mode") {
	case 0:
		replyTo = ""
	case 1:
		replyTo = "om_" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "reply_short")
	default:
		replyTo = "om_" + strings.Repeat("x", rapid.IntRange(45, 70).Draw(rt, "reply_long_len"))
	}
	switch rapid.IntRange(0, 3).Draw(rt, "key_mode") {
	case 0:
		key = ""
	case 1:
		key = "k" + rapid.StringMatching(`[a-z0-9]{3,12}`).Draw(rt, "key_short")
	case 2:
		key = strings.Repeat("a", rapid.IntRange(45, 70).Draw(rt, "key_long_len"))
	default:
		// Multi-byte UTF-8 key exceeding MaxUUID to verify CutUTF8 boundary safety.
		key = strings.Repeat("α", rapid.IntRange(20, 35).Draw(rt, "key_utf8_len"))
	}
	inThread = rapid.Bool().Draw(rt, "in_thread")
	return replyTo, key, inThread
}

func drawStepError(rt *rapid.T, idx int) (kind string, err error) {
	kind = rapid.SampledFrom([]string{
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
		"card_rejected_230001",
		"card_rejected_230001_open_id",
		"not_card_230001",
		"non_content_230001_receive_id",
		"empty_403",
		"non_content_230002",
		"non_content_230020",
		"non_content_99991672",
		"non_content_transport",
	}).Draw(rt, fmt.Sprintf("err_%d", idx))
	switch kind {
	case "ok":
		return kind, nil
	case "200570_code":
		return kind, &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content, ext=ErrCode: 200570"}
	case "200570_phrase":
		return kind, &botcard.APIError{Op: "reply", Code: 230099, Msg: "Card Contains Invalid Image Keys"}
	case "230001_invalid_image_key":
		return kind, &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid image key"}
	case "230001_invalid_img_key":
		return kind, &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid img_key"}
	case "230001_invalid_image_key_underscore":
		return kind, &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid image_key"}
	case "230001_image_key_is_invalid":
		return kind, &botcard.APIError{Op: "reply", Code: 230001, Msg: "image key is invalid"}
	case "card_rejected_230099":
		return kind, &botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"}
	case "card_rejected_99992402":
		return kind, &botcard.APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}
	case "card_rejected_230025":
		return kind, &botcard.APIError{Op: "reply", Code: 230025, Msg: "card size exceeded"}
	case "card_rejected_230001":
		return kind, &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid open_url"}
	case "card_rejected_230001_open_id":
		return kind, &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid open_id"}
	case "not_card_230001":
		return kind, &botcard.APIError{Op: "reply", Code: 230001, Msg: "This message is NOT a card"}
	case "non_content_230001_receive_id":
		return kind, &botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid receive_id"}
	case "empty_403":
		return kind, fakeHTTPStatusErr{status: http.StatusForbidden, msg: "feishu reply: HTTP 403"}
	case "non_content_230002":
		return kind, &botcard.APIError{Op: "reply", Code: 230002, Msg: "bot not in chat"}
	case "non_content_230020":
		return kind, &botcard.APIError{Op: "reply", Code: 230020, Msg: "rate limit"}
	case "non_content_99991672":
		return kind, &botcard.APIError{Op: "reply", Code: 99991672, Msg: "missing permission"}
	default:
		return kind, errors.New("connection reset by peer")
	}
}

// TestPostCardDeliveryInvariantsRapid checks PostCard across randomized cards
// (hasImage x hasLinkButtons x hasDefaultFallback), UUID key modes, and arbitrary error
// sequences to verify distinct bounded UUIDs, single-shot empty-403 recovery without loops,
// lazy at-most-once defaultFallback resolution, and fail-fast non-content handling.
func TestPostCardDeliveryInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hasImage := rapid.Bool().Draw(rt, "has_image")
		hasLinkButtons := rapid.Bool().Draw(rt, "has_link_buttons")
		cardJSON, _, _ := drawRandomizedCard(rt, hasImage, hasLinkButtons)
		replyTo, key, inThread := drawUUIDInputs(rt)

		fallbackEmpty := rapid.Bool().Draw(rt, "fallback_empty")
		hasDefaultFallback := rapid.Bool().Draw(rt, "has_default_fallback")
		fallbackText := rapid.SampledFrom([]string{
			"Plain fallback without code.",
			"Fallback with `sleep 70` command.",
			`Mention <at user_id="all">all</at> with ` + "`cmd`",
		}).Draw(rt, "fallback_text")

		fallback := fallbackText
		if fallbackEmpty {
			fallback = ""
		}
		var defaultFallback func() string
		defaultCalls := 0
		if hasDefaultFallback {
			defText := rapid.SampledFrom([]string{
				"",
				"Default fallback without code.",
				"Default fallback with `run-check` command.",
			}).Draw(rt, "default_fallback_text")
			defaultFallback = func() string {
				defaultCalls++
				return defText
			}
		}

		// Pre-draw up to 10 step responses so the handler is deterministic per rapid run.
		const maxSeq = 10
		errKinds := make([]string, maxSeq)
		errs := make([]error, maxSeq)
		for i := range maxSeq {
			errKinds[i], errs[i] = drawStepError(rt, i)
		}

		step := 0
		first403Step := -1
		var observedErrs []error
		f := &fakeDeliverySender{
			handler: func(fakeDeliveryCall) error {
				idx := step
				step++
				if idx >= len(errs) {
					observedErrs = append(observedErrs, nil)
					return nil
				}
				err := errs[idx]
				observedErrs = append(observedErrs, err)
				if first403Step < 0 && botcard.GatewayEmpty403(err) {
					first403Step = idx
				}
				return err
			},
		}

		var rememberedKind string
		id, err := PostCard(
			context.Background(),
			f,
			"oc_rapid",
			replyTo,
			cardJSON,
			fallback,
			key,
			inThread,
			true,
			defaultFallback,
			func(_, kind string) { rememberedKind = kind },
			nil,
		)

		calls := f.snapshot()
		if len(calls) == 0 {
			rt.Fatal("PostCard made 0 send attempts")
		}
		if len(calls) > 7 {
			rt.Fatalf("PostCard made %d calls (possible loop): %+v", len(calls), calls)
		}

		// Invariant 1: every attempt uses a distinct UUID strictly <= MaxUUID.
		seenUUIDs := make(map[string]int, len(calls))
		for i, c := range calls {
			if c.uuid == "" || len(c.uuid) > MaxUUID {
				rt.Fatalf("call[%d] uuid=%q len=%d violates (0, %d]", i, c.uuid, len(c.uuid), MaxUUID)
			}
			if prev, dup := seenUUIDs[c.uuid]; dup {
				rt.Fatalf("duplicate uuid %q on call[%d] and call[%d] (replyTo=%q key=%q)", c.uuid, prev, i, replyTo, key)
			}
			seenUUIDs[c.uuid] = i
		}

		// Invariant 2: empty-403 recovery runs at most once and never loops.
		if first403Step >= 0 {
			remaining := len(calls) - 1 - first403Step
			// After hitting empty 403, PostCard may issue:
			//   - 0 calls (when QuoteInlineCode finds nothing to quote),
			//   - 1 call (quoted post or quoted plain text), or
			//   - 2 calls (quoted post rejected with PostRejected -> quoted plain text).
			if remaining > 2 {
				rt.Fatalf("empty 403 at step %d followed by %d extra calls (max 2): %+v", first403Step, remaining, calls)
			}
			if remaining == 2 {
				// A second recovery call is only valid when the first recovery call was a PostRejected post.
				recIdx := first403Step + 1
				if calls[recIdx].msgType != botcard.TypePost || !botcard.PostRejected(observedErrs[recIdx]) {
					rt.Fatalf("unexpected second call after 403: rec call=%+v rec err=%v", calls[recIdx], observedErrs[recIdx])
				}
				if calls[recIdx+1].msgType != botcard.TypeText {
					rt.Fatalf("second recovery call msgType=%q, want text", calls[recIdx+1].msgType)
				}
			}
		}

		// Invariant 3: defaultFallback is resolved at most once and stays lazy.
		if defaultCalls > 1 {
			rt.Fatalf("defaultFallback invoked %d times, want <= 1", defaultCalls)
		}
		if !fallbackEmpty && defaultCalls != 0 {
			rt.Fatalf("defaultFallback invoked %d times despite non-empty fallback", defaultCalls)
		}

		// Invariant 4: non-content error on first attempt stops immediately without downgrade.
		if len(observedErrs) > 0 && observedErrs[0] != nil && !botcard.CardRejected(observedErrs[0]) && !botcard.GatewayEmpty403(observedErrs[0]) {
			if len(calls) != 1 {
				rt.Fatalf("first error %v (kind=%s) triggered %d calls, want 1", observedErrs[0], errKinds[0], len(calls))
			}
		}

		// Invariant 4b: on a card with both image and link buttons, the first interactive retry
		// strips images iff isInvalidImageKeyError(err0), otherwise strips link buttons first.
		if hasImage && hasLinkButtons && len(observedErrs) > 0 && botcard.CardRejected(observedErrs[0]) && len(calls) >= 2 && calls[1].msgType == botcard.TypeInteractive {
			if isInvalidImageKeyError(observedErrs[0]) {
				if strings.Contains(calls[1].content, `"tag":"img"`) || !strings.Contains(calls[1].content, "open_url") {
					rt.Fatalf("invalid-image err %v dropped links before stripping images: %s", observedErrs[0], calls[1].content)
				}
			} else {
				if strings.Contains(calls[1].content, "open_url") || !strings.Contains(calls[1].content, `"tag":"img"`) {
					rt.Fatalf("non-image err %v dropped images before stripping links: %s", observedErrs[0], calls[1].content)
				}
			}
		}

		// Invariant 5: successful delivery records the final message kind.
		if err == nil {
			if id != "om_ok" {
				rt.Fatalf("id=%q on nil err, want om_ok", id)
			}
			if last := calls[len(calls)-1]; rememberedKind != last.msgType {
				rt.Fatalf("rememberedKind=%q, want final call msgType %q", rememberedKind, last.msgType)
			}
		}
	})
}

// TestPostCardTargetedPreservationRapid verifies both targeted preservation properties on
// randomized cards containing both a valid image and link button(s):
//   - Non-image rejections strip link buttons first and preserve the original image.
//   - 230099/200570 and 230001 invalid-image-key rejections strip images first and preserve the original link buttons.
func TestPostCardTargetedPreservationRapid(t *testing.T) {
	t.Run("non-image link-button rejection preserves original image", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			cardJSON, imgKey, _ := drawRandomizedCard(rt, true, true)
			replyTo, key, inThread := drawUUIDInputs(rt)
			rejectErr := rapid.SampledFrom([]error{
				&botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"},
				&botcard.APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"},
				&botcard.APIError{Op: "reply", Code: 230025, Msg: "card rejected"},
				&botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid open_url"},
				&botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid open_id"},
				&botcard.APIError{Op: "reply", Code: 230001, Msg: "Your request contains an invalid request parameter."},
				&botcard.APIError{Op: "reply", Code: 200621, Msg: "card schema rejected"},
				&botcard.APIError{Op: "reply", Code: 200830, Msg: "card validation failed"},
			}).Draw(rt, "non_image_err")

			f := &fakeDeliverySender{
				handler: func(c fakeDeliveryCall) error {
					if strings.Contains(c.content, "open_url") {
						return rejectErr
					}
					return nil
				},
			}
			id, err := PostCard(context.Background(), f, "oc_rapid", replyTo, cardJSON, "fallback", key, inThread, true, nil, nil, nil)
			if err != nil || id != "om_ok" {
				rt.Fatalf("id=%q err=%v", id, err)
			}
			calls := f.snapshot()
			if len(calls) != 2 {
				rt.Fatalf("calls = %d, want 2: %+v", len(calls), calls)
			}
			if calls[0].uuid == calls[1].uuid || len(calls[0].uuid) > MaxUUID || len(calls[1].uuid) > MaxUUID {
				rt.Fatalf("invalid uuids: %q, %q", calls[0].uuid, calls[1].uuid)
			}
			delivered := calls[1]
			if delivered.msgType != botcard.TypeInteractive {
				rt.Fatalf("delivered msgType = %q, want interactive", delivered.msgType)
			}
			if strings.Contains(delivered.content, "open_url") {
				rt.Fatalf("delivered card still contains open_url: %s", delivered.content)
			}
			if !strings.Contains(delivered.content, `"tag":"img"`) || !strings.Contains(delivered.content, imgKey) {
				rt.Fatalf("delivered card lost original image %q: %s", imgKey, delivered.content)
			}
		})
	})

	t.Run("invalid image key rejection preserves original link button", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			cardJSON, _, linkURL := drawRandomizedCard(rt, true, true)
			replyTo, key, inThread := drawUUIDInputs(rt)
			rejectErr := rapid.SampledFrom([]error{
				&botcard.APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content, ext=ErrCode: 200570"},
				&botcard.APIError{Op: "send", Code: 230099, Msg: "ErrCode:200570"},
				&botcard.APIError{Op: "reply", Code: 230099, Msg: "Card Contains Invalid Image Keys"},
				&botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid image key"},
				&botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid img_key"},
				&botcard.APIError{Op: "reply", Code: 230001, Msg: "invalid image_key"},
				&botcard.APIError{Op: "reply", Code: 230001, Msg: "image key is invalid"},
			}).Draw(rt, "invalid_img_err")

			f := &fakeDeliverySender{
				handler: func(c fakeDeliveryCall) error {
					if strings.Contains(c.content, `"tag":"img"`) {
						return rejectErr
					}
					return nil
				},
			}
			id, err := PostCard(context.Background(), f, "oc_rapid", replyTo, cardJSON, "fallback", key, inThread, true, nil, nil, nil)
			if err != nil || id != "om_ok" {
				rt.Fatalf("id=%q err=%v", id, err)
			}
			calls := f.snapshot()
			if len(calls) != 2 {
				rt.Fatalf("calls = %d, want 2: %+v", len(calls), calls)
			}
			if calls[0].uuid == calls[1].uuid || len(calls[0].uuid) > MaxUUID || len(calls[1].uuid) > MaxUUID {
				rt.Fatalf("invalid uuids: %q, %q", calls[0].uuid, calls[1].uuid)
			}
			delivered := calls[1]
			if delivered.msgType != botcard.TypeInteractive {
				rt.Fatalf("delivered msgType = %q, want interactive", delivered.msgType)
			}
			if strings.Contains(delivered.content, `"tag":"img"`) {
				rt.Fatalf("delivered card still contains img element: %s", delivered.content)
			}
			if !strings.Contains(delivered.content, "open_url") || !strings.Contains(delivered.content, linkURL) {
				rt.Fatalf("delivered card lost original link URL %q: %s", linkURL, delivered.content)
			}
		})
	})
}
