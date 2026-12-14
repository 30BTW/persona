package mail

import (
	"bytes"
	"context"
	"io"

	gomail "github.com/emersion/go-message/mail"
)

func (s *Service) GetMessage(ctx context.Context, account string, uid uint32, box string) (*MailMessage, error) {
	out, err := s.imap().GetMessage(ctx, account, uid, box, 0)
	return out, hostError(err)
}

func (s *Service) SeenFlags(ctx context.Context, account, box string, uids []uint32) (map[uint32]bool, error) {
	out, err := s.imap().SeenFlags(ctx, account, box, uids)
	return out, hostError(err)
}

func (s *Service) SetFlags(ctx context.Context, account string, uid uint32, req SetFlagsRequest) error {
	return hostError(s.imap().SetFlags(ctx, account, uid, req))
}

func messageAttachments(raw []byte) []Attachment {
	var out []Attachment
	// Attachments come from a walk of their own over the flat part list: their IDs count parts in the order the
	// download (FetchAttachment, the HTTP handler) reads them through nextPart, so both must walk the same way.
	r, _ := gomail.CreateReader(bytes.NewReader(raw))
	if r == nil {
		return nil
	}
	defer r.Close()
	attachmentIndex := 0
	for {
		part, err := nextPart(r)
		if err != nil {
			break
		}
		if h, ok := part.Header.(*gomail.AttachmentHeader); ok {
			// Downloads count every attachment nextPart returns, including parts whose body cannot be decoded.
			attachmentIndex++
			attachment, err := attachmentMetadata(h, part.Body, attachmentIndex, io.Discard)
			if err == nil {
				out = append(out, attachment)
			}
		}
	}

	return out
}
