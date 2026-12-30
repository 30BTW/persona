package reader

import (
	"context"
	"testing"
	"time"
)

// TestRetractedMessageDoesNotExposeAttachments pins the recalled-message boundary: an unsent message keeps its
// row in chat.db, and any attachment rows still joined to it must not travel in Messages or Changes pages.
func TestRetractedMessageDoesNotExposeAttachments(t *testing.T) {
	r := multiChatFixture(t)
	modifyMultiChatFixture(t, r, `UPDATE message SET date_retracted = 814935780000000000, text = '' WHERE ROWID = 6;`)
	ctx := context.Background()

	conv := convID("person:+15550100")
	page, err := r.Messages(ctx, conv, 50, "", KeepContacts)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	found := false
	for _, m := range page.Messages {
		if m.ID != "6" {
			continue
		}
		found = true
		if !m.Unsent {
			t.Fatalf("message 6 is not marked unsent: %+v", m)
		}
		if m.Text != "" {
			t.Fatalf("retracted message kept text %q", m.Text)
		}
		if len(m.Attachments) != 0 {
			t.Fatalf("retracted message exposed attachment metadata: %+v", m.Attachments)
		}
	}
	if !found {
		t.Fatal("message 6 missing from the conversation page")
	}

	changes, err := r.Changes(ctx, "0", 100, time.Unix(0, 0).UTC(), KeepContacts)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	found = false
	for _, b := range changes.Batches {
		for _, m := range b.Messages {
			if m.ID != "6" {
				continue
			}
			found = true
			if !m.Unsent || len(m.Attachments) != 0 {
				t.Fatalf("retracted message in Changes = %+v, want unsent without attachments", m)
			}
		}
	}
	if !found {
		t.Fatal("message 6 missing from Changes batches")
	}
}

// TestEventMessageDoesNotExposeAttachments pins that group-event lines (name changes, membership changes) never
// carry attachment metadata even if a malformed database still joins an attachment row to the event message.
func TestEventMessageDoesNotExposeAttachments(t *testing.T) {
	title := "Weekend"
	row := msgRow{RowID: 13, Item: 2, Attachments: 1, Title: &title}
	files := []Attachment{{Kind: "image", Name: "IMG_0001.HEIC", Mime: "image/heic", Size: 1234567}}
	got := message(row, nil, nil, files)
	if got.Kind != "event" {
		t.Fatalf("kind = %q, want event", got.Kind)
	}
	if len(got.Attachments) != 0 {
		t.Fatalf("event message exposed attachment metadata: %+v", got.Attachments)
	}
}
