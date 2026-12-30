package inboxcontext

import "github.com/nwverse/persona/server/internal/proto"

// ProcessingSource marks unattended Inbox input independently of its language or content.
func ProcessingSource() *proto.MessageSource {
	return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
}

// ForwardParams preserves the same provenance on first delivery, retry and resume.
func ForwardParams(session, text, id string) map[string]any {
	return map[string]any{"session_id": session, "text": text, "client_msg_id": id, "message_source": ProcessingSource()}
}
