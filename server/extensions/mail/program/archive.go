package program

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/sdk/go/textfmt"
	"github.com/nwverse/persona/sdk/go/wire"
)

type ArchiveSource interface {
	ListAccounts() ([]MailAccount, error)
	IntakeMailboxes(context.Context, string) ([]string, error)
	OpenArchive(string) mailwire.Archive
}

func (s *Service) changes(ctx context.Context, p wire.ConnectorChangesParams) (mailwire.Changes, error) {
	return CollectArchive(ctx, s, p.Cursor)
}

// CollectArchive advances a private copy of the historical checkpoint. Return
// partial progress and redacted health together. Only the host publishes it
// after ingestion, even when one of the other accounts failed.
func CollectArchive(ctx context.Context, s ArchiveSource, cursor string) (mailwire.Changes, error) {
	var out mailwire.Changes
	out.Next = cursor
	accounts, err := s.ListAccounts()
	note := func(stage string, id MailAccountID, code string) {
		out.Notes = append(out.Notes, mailwire.SyncNote{Stage: "archive_" + stage, Account: id, Code: code})
	}
	note("accounts", "", readCode(err))
	if err != nil {
		out.Failure = readCode(err)
		return out, nil
	}
	archive := s.OpenArchive(cursor)
	for _, a := range accounts {
		out.Accounts = append(out.Accounts, a.ID)
		boxes, err := s.IntakeMailboxes(ctx, a.ID.String())
		accountCode := readCode(err)
		note("folders", a.ID, accountCode)
		discovered := err == nil
		if !discovered {
			boxes = []string{"INBOX"}
		}
		var summaries, gaps string
		complete := true
		for _, box := range boxes {
			page, err := archive.ReadFolder(ctx, a.ID, box)
			if err != nil {
				return mailwire.Changes{}, err
			}
			first, gap := readCode(page.FirstErr), readCode(page.GapErr)
			summaries, gaps = prefer(summaries, first), prefer(gaps, gap)
			complete = complete && first == "" && !page.More
			for _, item := range page.Messages {
				m := item.Summary
				text := m.Snippet
				if len(out.Batches) < 10 && accountCode != "login_refused" {
					full, err := archive.GetMessage(ctx, a.ID.String(), m.UID, box)
					if full != nil && strings.TrimSpace(full.Text) != "" {
						text = full.Text
					}
					if errors.Is(err, mailwire.ErrLoginRefused) {
						accountCode = "login_refused"
					}
					code := ""
					if err != nil || full == nil || full.BodyDegraded {
						code = "body_unavailable"
					}
					note("body", a.ID, code)
				}
				out.Batches = append(out.Batches, archiveMessage(a, m, item.Receipt, text))
			}
			out.More = out.More || page.More
		}
		if summaries != "" || discovered && len(boxes) > 0 {
			note("summaries", a.ID, summaries)
		}
		if gaps != "" || discovered && complete {
			note("gap", a.ID, gaps)
		}
		accountCode = prefer(prefer(accountCode, summaries), gaps)
		if accountCode != "" || complete {
			note("account", a.ID, accountCode)
		}
		out.Failure = prefer(out.Failure, accountCode)
	}
	out.Next = archive.Cursor(out.Failure == "")
	return out, nil
}

func prefer(current, next string) string {
	if current == "" || next == "login_refused" {
		return next
	}
	return current
}

func readCode(err error) string {
	var ne net.Error
	switch {
	case err == nil:
		return ""
	case errors.Is(err, mailwire.ErrLoginRefused):
		return "login_refused"
	case errors.Is(err, ErrTimedOut) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	}
	return "failed"
}

func archiveMessage(a MailAccount, m MailSummary, receipt, text string) wire.ConnectorChatBatch {
	at, _ := time.Parse(time.RFC3339, m.Date)
	addr, name := strings.ToLower(m.From.Email), m.From.Name
	if name == "" {
		name = addr
	}
	return wire.ConnectorChatBatch{
		Chat: &wire.ConnectorArchiveChat{ID: a.ID.String() + "-" + addr, Name: name + " · 邮件", Kind: "mail"},
		Messages: []wire.ConnectorArchiveMessage{{ID: receipt, SenderID: addr, SenderName: name, At: at, Type: "TEXT",
			SenderHandles: []wire.KBHandle{{Kind: "email", Value: addr}},
			Mine:          strings.EqualFold(addr, a.Email),
			Text:          "【" + m.Subject + "】" + textfmt.Clip(strings.TrimSpace(text), 4000)}},
	}
}
