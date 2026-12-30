// Package larkcommentwire carries Feishu document-comment data between the bot manager
// and the Lark transport.
//
//persona:layer contract
package larkcommentwire

import "github.com/nwverse/persona/server/internal/assistantwire"

// EventType is the Drive notification delivered when a comment or reply is added.
const EventType = "drive.notice.comment_add_v1"

// ReplyID and OpenID identify distinct objects in Feishu.
type ReplyID string
type OpenID string

// Event is the Feishu v2 event body, excluding the envelope.
type Event struct {
	NoticeMeta struct {
		FileType   string                        `json:"file_type"`
		FileToken  assistantwire.FeishuFileToken `json:"file_token"`
		FromUserID eventUserID                   `json:"from_user_id"`
		ToUserID   eventUserID                   `json:"to_user_id"`
		NoticeType string                        `json:"notice_type"`
	} `json:"notice_meta"`
	CommentID   assistantwire.FeishuCommentID `json:"comment_id"`
	ReplyID     ReplyID                       `json:"reply_id"`
	IsMentioned bool                          `json:"is_mentioned"`
}

// Comment contains the triggering reply and its quoted passage.
type Comment struct {
	Author OpenID
	Text   string
	Quote  string
}

type eventUserID struct {
	OpenID OpenID `json:"open_id"`
}
