package mail

import (
	gomail "github.com/emersion/go-message/mail"

	portable "github.com/nwverse/persona/server/extensions/mail"
)

func partName(h *gomail.AttachmentHeader) string                { return portable.PartName(h) }
func partType(h *gomail.AttachmentHeader) string                { return portable.PartType(h) }
func mediaParams(v string) (map[string]string, bool)            { return portable.MediaParams(v) }
func mapParams(raw map[string]string) (map[string]string, bool) { return portable.MapParams(raw) }
