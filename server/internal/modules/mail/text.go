package mail

import (
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	portable "github.com/nwverse/persona/server/extensions/mail"
)

const textFromEntityMaxDepth = portable.TextFromEntityMaxDepth

// snippetOf turns the fetched header + body sections into a short preview.
func snippetOf(sections []imapclient.FetchBodySectionBuffer) string {
	var header, body []byte
	for _, sec := range sections {
		if sec.Section == nil {
			continue
		}
		switch sec.Section.Specifier {
		case imap.PartSpecifierHeader:
			header = sec.Bytes
		case imap.PartSpecifierText:
			body = sec.Bytes
		}
	}
	return portable.Snippet(header, body, len(body) >= snippetBytes, snippetRunes)
}

func textFromRaw(raw []byte) string        { return portable.TextFromRaw(raw) }
func stripHTML(s string) string            { return portable.StripHTML(s) }
func truncateRunes(s string, n int) string { return portable.TruncateRunes(s, n) }

// PlainText flattens an HTML message for preview.
func PlainText(html string) string { return portable.PlainText(html) }

// ReadableText preserves paragraphs and list items for reading.
func ReadableText(html string) string { return portable.ReadableText(html) }
