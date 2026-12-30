package larkcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

var botOpenIDPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^ou_[A-Za-z0-9_-]+$`) })

// BotOpenID resolves the bound bot's stable identity. Search mentions use its
// app ID, but thread-history and raw message reads can use this open ID instead.
func (r *Runner) BotOpenID(ctx context.Context) (string, error) {
	out, err := r.RunAs(ctx, "bot", "api", "GET", "/open-apis/bot/v3/info")
	if err != nil {
		return "", err
	}
	var info struct {
		OpenID string `json:"open_id"`
		Bot    *struct {
			OpenID string `json:"open_id"`
		} `json:"bot"`
	}
	err = DecodeData(out, &info)
	// The CLI can flatten the bot object into data. A nested bot, when present, owns the identity.
	id := info.OpenID
	if info.Bot != nil {
		id = info.Bot.OpenID
	}
	if err != nil || !botOpenIDPattern().MatchString(id) {
		return "", r.fail(KindOther, errors.New("invalid bot info JSON"))
	}
	return id, nil
}

// ThreadRoot reads the root which the thread-list shortcut omits. The raw
// message read supplies its ID; mget keeps the CLI's readable card projection.
func (r *Runner) ThreadRoot(ctx context.Context, message Message) (Message, error) {
	rootID := message.RootID
	if rootID == "" {
		out, err := r.Run(ctx, "api", "GET", "/open-apis/im/v1/messages/"+url.PathEscape(message.MessageID))
		if err != nil {
			return Message{}, err
		}
		var page struct {
			Items []struct {
				MessageID string `json:"message_id"`
				ChatID    string `json:"chat_id"`
				RootID    string `json:"root_id"`
			} `json:"items"`
		}
		if err := DecodeData(out, &page); err != nil {
			return Message{}, r.fail(KindOther, errors.New("invalid root message JSON"))
		}
		for _, item := range page.Items {
			if item.MessageID == message.MessageID && item.ChatID == message.ChatID {
				rootID = item.RootID
				break
			}
		}
	}
	if rootID == "" || rootID == message.MessageID {
		return Message{}, nil
	}
	out, err := r.Run(ctx, "im", "+messages-mget", "--message-ids", rootID, "--no-reactions")
	if err != nil {
		return Message{}, err
	}
	var page MessagePage
	if err := DecodeData(out, &page); err != nil {
		return Message{}, r.fail(KindOther, errors.New("invalid root message JSON"))
	}
	for _, root := range page.Messages {
		if root.MessageID == rootID && root.ChatID == message.ChatID &&
			(root.ThreadID == "" || root.ThreadID == message.ThreadID) && !root.Deleted {
			return root, nil
		}
	}
	return Message{}, nil
}

// ListMessages reads one chat or thread. The CLI's newest-first response is
// reversed so the connector's historical tool contract remains oldest first.
func (r *Runner) ListMessages(ctx context.Context, chatID, thread, before string, limit int) (MessagePage, error) {
	if limit <= 0 {
		limit = 40
	}
	if limit > 50 {
		limit = 50
	}
	args := []string{"im"}
	if thread != "" {
		args = append(args, "+threads-messages-list", "--thread", thread)
	} else {
		if chatID == "" {
			return MessagePage{}, errors.New("chat_id is required")
		}
		args = append(args, "+chat-messages-list", "--chat-id", chatID)
	}
	args = append(args, "--order", "desc", "--page-size", fmt.Sprint(limit), "--no-reactions")
	if before != "" {
		args = append(args, "--page-token", before)
	}
	out, err := r.Execute(ctx, args, OutputJSON)
	if err != nil {
		return MessagePage{}, err
	}
	var page MessagePage
	if err := DecodeData(out, &page); err != nil {
		return MessagePage{}, r.fail(KindOther, errors.New("invalid message list JSON"))
	}
	for i, j := 0, len(page.Messages)-1; i < j; i, j = i+1, j-1 {
		page.Messages[i], page.Messages[j] = page.Messages[j], page.Messages[i]
	}
	return page, nil
}

// GetChat reads one chat's own record (`im chats get`): its mode (group,
// topic, p2p) and name. The message lists carry neither (lark-cli 1.0.98 to
// 1.0.100); only a search result does, for the chats it found.
func (r *Runner) GetChat(ctx context.Context, chatID string) (Chat, error) {
	if chatID == "" {
		return Chat{}, errors.New("chat_id is required")
	}
	out, err := r.Execute(ctx, []string{"im", "chats", "get", "--chat-id", chatID}, OutputJSON)
	if err != nil {
		return Chat{}, err
	}
	var chat Chat
	if err := DecodeData(out, &chat); err != nil {
		return Chat{}, r.fail(KindOther, errors.New("invalid chat JSON"))
	}
	chat.ChatID = chatID
	return chat, nil
}

// ListDirectChats lists the user's direct (p2p) chats, most recently active
// first. It needs the user identity, like every Inbox read.
func (r *Runner) ListDirectChats(ctx context.Context, limit int) (ChatList, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	out, err := r.Execute(ctx, []string{"im", "+chat-list", "--types", "p2p", "--sort", "active_time", "--page-size", fmt.Sprint(limit)}, OutputJSON)
	if err != nil {
		return ChatList{}, err
	}
	var page ChatList
	if err := DecodeData(out, &page); err != nil {
		return ChatList{}, r.fail(KindOther, errors.New("invalid chat list JSON"))
	}
	return page, nil
}

// ListMessagesSince reads one chat's messages created at or after start
// (RFC 3339), newest page only, returned oldest first. Unlike message search it
// reads the chat history itself, which has no indexing delay.
func (r *Runner) ListMessagesSince(ctx context.Context, chatID, start string, limit int) (MessagePage, error) {
	if chatID == "" {
		return MessagePage{}, errors.New("chat_id is required")
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 50 {
		limit = 50
	}
	args := []string{"im", "+chat-messages-list", "--chat-id", chatID}
	if start != "" {
		args = append(args, "--start", start)
	}
	args = append(args, "--order", "desc", "--page-size", fmt.Sprint(limit), "--no-reactions")
	out, err := r.Execute(ctx, args, OutputJSON)
	if err != nil {
		return MessagePage{}, err
	}
	var page MessagePage
	if err := DecodeData(out, &page); err != nil {
		return MessagePage{}, r.fail(KindOther, errors.New("invalid message list JSON"))
	}
	for i, j := 0, len(page.Messages)-1; i < j; i, j = i+1, j-1 {
		page.Messages[i], page.Messages[j] = page.Messages[j], page.Messages[i]
	}
	return page, nil
}

// SearchMessages searches the user's messages. It deliberately disables
// reaction enrichment: reactions are an optional second permission and are not
// needed by the read-tool contract.
func (r *Runner) SearchMessages(ctx context.Context, query string, opts SearchOptions) (MessagePage, error) {
	args := []string{"im", "+messages-search"}
	if query != "" {
		args = append(args, "--query", query)
	}
	for _, pair := range [][2]string{{"--chat-id", opts.ChatID}, {"--sender", opts.Sender}, {"--chat-type", opts.ChatType}, {"--start", opts.Start}, {"--end", opts.End}} {
		if pair[1] != "" {
			args = append(args, pair[0], pair[1])
		}
	}
	if opts.AtMe {
		args = append(args, "--is-at-me")
	}
	args = append(args, "--page-size", fmt.Sprint(opts.NormalizedLimit()), "--no-reactions")
	if opts.PageToken != "" {
		args = append(args, "--page-token", opts.PageToken)
	}
	out, err := r.Execute(ctx, args, OutputJSON)
	if err != nil {
		return MessagePage{}, err
	}
	var page MessagePage
	if err := DecodeData(out, &page); err != nil {
		return MessagePage{}, r.fail(KindOther, errors.New("invalid message search JSON"))
	}
	return page, nil
}

// OwnedDocuments lists documents the user owns, most recently edited first, one page of at most 20 (`drive +search
// --mine --sort edit_time`). next is the token for the following page, empty at the end.
func (r *Runner) OwnedDocuments(ctx context.Context, pageToken string) (docs []OwnedDocument, next string, err error) {
	// Only types whose comments lark-cli can list: folders and mind notes would only fail every read.
	args := []string{"drive", "+search", "--mine", "--sort", "edit_time", "--page-size", "20", "--doc-types", commentableDocTypes}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.Execute(ctx, args, OutputJSON)
	if err != nil {
		return nil, "", err
	}
	var raw struct {
		HasMore   bool   `json:"has_more"`
		PageToken string `json:"page_token"`
		Results   []struct {
			Title string `json:"title_highlighted"`
			Meta  struct {
				URL      string `json:"url"`
				Token    string `json:"token"`
				DocTypes string `json:"doc_types"`
				Owner    string `json:"owner_id"`
				Updated  int64  `json:"update_time"`
				Opened   int64  `json:"last_open_time"`
			} `json:"result_meta"`
		} `json:"results"`
	}
	if err := DecodeData(out, &raw); err != nil {
		return nil, "", r.fail(KindOther, errors.New("invalid document search JSON"))
	}
	for _, res := range raw.Results {
		if res.Meta.URL == "" {
			continue
		}
		d := OwnedDocument{URL: res.Meta.URL, Token: res.Meta.Token, Type: DocumentType(strings.ToLower(res.Meta.DocTypes)), Title: stripHighlight(res.Title), Owner: res.Meta.Owner}
		if res.Meta.Updated > 0 {
			d.Updated = time.Unix(res.Meta.Updated, 0).UTC()
		}
		if res.Meta.Opened > 0 {
			d.Opened = time.Unix(res.Meta.Opened, 0).UTC()
		}
		docs = append(docs, d)
	}
	if raw.HasMore {
		next = raw.PageToken
	}
	return docs, next, nil
}

// commentableDocTypes are the drive search types `drive +list-comments` accepts (lark-cli 1.0.99).
const commentableDocTypes = "doc,docx,sheet,bitable,file,slides,wiki"

// stripHighlight drops the search's <em> marks from a title.
func stripHighlight(s string) string {
	return strings.TrimSpace(strings.NewReplacer("<em>", "", "</em>", "", "<b>", "", "</b>", "").Replace(s))
}

// DocumentOwner returns the open_id of a document's owner (`drive metas batch_query`). token and docType are the
// underlying document's, as InspectDocument returns them (a wiki link is unwrapped there).
func (r *Runner) DocumentOwner(ctx context.Context, token, docType string) (string, error) {
	if strings.TrimSpace(token) == "" || strings.TrimSpace(docType) == "" {
		return "", errors.New("document token and type are required")
	}
	body, err := json.Marshal(map[string]any{"request_docs": []map[string]string{{"doc_token": token, "doc_type": docType}}})
	if err != nil {
		return "", err
	}
	out, err := r.Execute(ctx, []string{"drive", "metas", "batch_query", "--user-id-type", "open_id", "--data", string(body)}, OutputJSON)
	if err != nil {
		return "", err
	}
	var raw struct {
		Metas []struct {
			Token string `json:"doc_token"`
			Owner string `json:"owner_id"`
		} `json:"metas"`
		Failed []struct {
			Code int `json:"code"`
		} `json:"failed_list"`
	}
	if err := DecodeData(out, &raw); err != nil {
		return "", r.fail(KindOther, errors.New("invalid document metadata JSON"))
	}
	for _, meta := range raw.Metas {
		if meta.Owner != "" {
			return meta.Owner, nil
		}
	}
	if len(raw.Failed) > 0 {
		return "", r.fail(KindMissingPermission, nil)
	}
	return "", nil
}

// InspectDocument resolves a document or wiki link to the title and the
// underlying Drive metadata. It is deliberately read-only and always runs as
// the lark-cli user identity.
func (r *Runner) InspectDocument(ctx context.Context, link string) (Document, error) {
	if strings.TrimSpace(link) == "" {
		return Document{}, errors.New("document URL is required")
	}
	out, err := r.Execute(ctx, []string{"drive", "+inspect", "--url", link}, OutputJSON)
	if err != nil {
		return Document{}, err
	}
	var raw struct {
		Document
		Canonical string       `json:"canonical_url"`
		FileToken string       `json:"file_token"`
		FileType  DocumentType `json:"file_type"`
		ObjToken  string       `json:"obj_token"`
		ObjType   DocumentType `json:"obj_type"`
		Metas     []struct {
			URL   string       `json:"url"`
			Token string       `json:"doc_token"`
			Type  DocumentType `json:"doc_type"`
			Title string       `json:"title"`
		} `json:"metas"`
		Failed []struct {
			Code int `json:"code"`
		} `json:"failed_list"`
	}
	if err := DecodeData(out, &raw); err != nil {
		return Document{}, r.fail(KindOther, errors.New("invalid document metadata JSON"))
	}
	if len(raw.Failed) > 0 && len(raw.Metas) == 0 {
		return Document{}, r.fail(KindMissingPermission, nil)
	}
	d := raw.Document
	if d.URL == "" {
		d.URL = link
	}
	if d.CanonicalURL == "" {
		d.CanonicalURL = raw.Canonical
	}
	if d.Token == "" {
		d.Token = raw.FileToken
	}
	if d.Token == "" {
		d.Token = raw.ObjToken
	}
	if d.Type == "" {
		d.Type = raw.FileType
	}
	if d.Type == "" {
		d.Type = raw.ObjType
	}
	if len(raw.Metas) > 0 {
		meta := raw.Metas[0]
		if d.URL == "" {
			d.URL = meta.URL
		}
		if d.CanonicalURL == "" {
			d.CanonicalURL = meta.URL
		}
		if d.Token == "" {
			d.Token = meta.Token
		}
		if d.Type == "" {
			d.Type = meta.Type
		}
		if d.Title == "" {
			d.Title = meta.Title
		}
	}
	return d, nil
}

// ListComments lists unresolved comments on a document. The returned page
// token is an opaque value for the next page in the same poll.
func (r *Runner) ListComments(ctx context.Context, link, pageToken string, limit int) (CommentPage, error) {
	if strings.TrimSpace(link) == "" {
		return CommentPage{}, errors.New("document URL is required")
	}
	args := []string{"drive", "+list-comments", "--url", link, "--solved-status", "false", "--page-size", fmt.Sprint(pageLimit(limit))}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.Execute(ctx, args, OutputJSON)
	if err != nil {
		return CommentPage{}, err
	}
	var raw struct {
		Items     []Comment `json:"items"`
		Comments  []Comment `json:"comments"`
		HasMore   bool      `json:"has_more,omitempty"`
		PageToken string    `json:"page_token,omitempty"`
	}
	if err := DecodeData(out, &raw); err != nil {
		return CommentPage{}, r.fail(KindOther, errors.New("invalid document comments JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Comments
	}
	return CommentPage{Comments: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

// ListReplies lists one comment's root body and replies. The first page's
// first item is the root body according to lark-cli's documented contract.
func (r *Runner) ListReplies(ctx context.Context, link, commentID, pageToken string, limit int) (ReplyPage, error) {
	if strings.TrimSpace(link) == "" || strings.TrimSpace(commentID) == "" {
		return ReplyPage{}, errors.New("document URL and comment id are required")
	}
	args := []string{"drive", "+list-replies", "--url", link, "--comment-id", commentID, "--page-size", fmt.Sprint(pageLimit(limit))}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.Execute(ctx, args, OutputJSON)
	if err != nil {
		return ReplyPage{}, err
	}
	var raw struct {
		Items     []Reply `json:"items"`
		Replies   []Reply `json:"replies"`
		HasMore   bool    `json:"has_more,omitempty"`
		PageToken string  `json:"page_token,omitempty"`
	}
	if err := DecodeData(out, &raw); err != nil {
		return ReplyPage{}, r.fail(KindOther, errors.New("invalid document replies JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Replies
	}
	return ReplyPage{Replies: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

func (r *Runner) ListWikiSpaces(ctx context.Context, pageToken string, limit int) (WikiSpaceList, error) {
	args := []string{"wiki", "spaces", "list", "--page-size", fmt.Sprint(wikiPageLimit(limit))}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.Execute(ctx, args, OutputJSON)
	if err != nil {
		return WikiSpaceList{}, err
	}
	var raw struct {
		Items     []WikiSpace `json:"items"`
		Spaces    []WikiSpace `json:"spaces"`
		HasMore   bool        `json:"has_more,omitempty"`
		PageToken string      `json:"page_token,omitempty"`
	}
	if err := DecodeData(out, &raw); err != nil {
		return WikiSpaceList{}, r.fail(KindOther, errors.New("invalid wiki spaces JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Spaces
	}
	return WikiSpaceList{Spaces: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

func (r *Runner) ListWikiNodes(ctx context.Context, spaceID, parentToken, pageToken string, limit int) (WikiNodeList, error) {
	if strings.TrimSpace(spaceID) == "" {
		return WikiNodeList{}, errors.New("wiki space id is required")
	}
	args := []string{"wiki", "nodes", "list", "--space-id", spaceID, "--page-size", fmt.Sprint(wikiPageLimit(limit))}
	if parentToken != "" {
		args = append(args, "--parent-node-token", parentToken)
	}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.Execute(ctx, args, OutputJSON)
	if err != nil {
		return WikiNodeList{}, err
	}
	var raw struct {
		Items     []WikiNode `json:"items"`
		Nodes     []WikiNode `json:"nodes"`
		HasMore   bool       `json:"has_more,omitempty"`
		PageToken string     `json:"page_token,omitempty"`
	}
	if err := DecodeData(out, &raw); err != nil {
		return WikiNodeList{}, r.fail(KindOther, errors.New("invalid wiki nodes JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Nodes
	}
	return WikiNodeList{Nodes: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

func pageLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 100 {
		return 100
	}
	return limit
}

func wikiPageLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 50 {
		return 50
	}
	return limit
}
