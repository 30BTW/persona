package ilink

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Sending media follows openclaw-weixin's upload (src/cdn/upload.ts, cdn-upload.ts, messaging/send.ts): the payload
// is encrypted with a fresh AES-128 key, iLink's getuploadurl names where it goes on WeChat's CDN, the CDN answers
// the download reference in x-encrypted-param, and an image_item, file_item, or video_item references it.

const (
	uploadTimeout     = 60 * time.Second
	fileUploadTimeout = 90 * time.Second
	mediaImage        = 1 // getuploadurl's media_type for a picture (UploadMediaType.IMAGE)
	mediaVideo        = 2 // getuploadurl's media_type for a video (UploadMediaType.VIDEO)
	mediaFile         = 3 // getuploadurl's media_type for a file attachment (UploadMediaType.FILE)
	// cdnAnswerMost is how much of the CDN's answer body is read (and dropped) so its connection can be used again.
	cdnAnswerMost = 64 << 10
)

// cdnUploadBase is where media goes when getuploadurl names only an encrypted parameter.
var cdnUploadBase = cdnOrigin + "/c2c"

// Uploaded is a media object on WeChat's CDN that SendImage, SendFile, or SendVideo can reference.
type Uploaded struct {
	// Query is the CDN's download reference (x-encrypted-param).
	Query string
	// KeyHex is the AES-128 key as 32 hex digits.
	KeyHex string
	// RawSize is the plaintext size in bytes (used by file_item.len).
	RawSize int
	// CipherSize is the encrypted size in bytes (used by image_item.mid_size and video_item.video_size).
	CipherSize int
}

// UploadImage encrypts a picture (at most MaxMedia bytes) with a fresh key and uploads it to WeChat's CDN for peer.
func (c *Client) UploadImage(ctx context.Context, peer string, data []byte) (Uploaded, error) {
	return c.uploadMedia(ctx, peer, data, mediaImage, MaxMedia, uploadTimeout, "picture")
}

// UploadFile encrypts a file attachment (at most MaxFile bytes) with a fresh key and uploads it to WeChat's CDN for peer.
func (c *Client) UploadFile(ctx context.Context, peer string, data []byte) (Uploaded, error) {
	return c.uploadMedia(ctx, peer, data, mediaFile, MaxFile, fileUploadTimeout, "file")
}

// UploadVideo encrypts a video (at most MaxFile bytes) with a fresh key and uploads it to WeChat's CDN for peer.
func (c *Client) UploadVideo(ctx context.Context, peer string, data []byte) (Uploaded, error) {
	return c.uploadMedia(ctx, peer, data, mediaVideo, MaxFile, fileUploadTimeout, "video")
}

func (c *Client) uploadMedia(ctx context.Context, peer string, data []byte, mediaType, maxBytes int, timeout time.Duration, label string) (Uploaded, error) {
	if strings.TrimSpace(peer) == "" || len(data) == 0 {
		return Uploaded{}, &Error{Code: CodeProtocol, Msg: "incomplete iLink " + label}
	}
	if len(data) > maxBytes {
		return Uploaded{}, &Error{Code: CodeProtocol, Msg: fmt.Sprintf("iLink %s exceeds %d bytes", label, maxBytes)}
	}
	var key, fileKey [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return Uploaded{}, err
	}
	if _, err := rand.Read(fileKey[:]); err != nil {
		return Uploaded{}, err
	}
	cipher, err := EncryptECB(data, key[:])
	if err != nil {
		return Uploaded{}, err
	}
	sum := md5.Sum(data)
	keyHex, fileKeyHex := hex.EncodeToString(key[:]), hex.EncodeToString(fileKey[:])
	out, err := c.call(ctx, http.MethodPost, "ilink/bot/getuploadurl", map[string]any{
		"filekey": fileKeyHex, "media_type": mediaType, "to_user_id": peer, "rawsize": len(data),
		"rawfilemd5": hex.EncodeToString(sum[:]), "filesize": len(cipher), "no_need_thumb": true, "aeskey": keyHex,
		"base_info": c.baseInfo(),
	}, true, apiTimeout, nil)
	if err != nil {
		return Uploaded{}, err
	}
	if err := refusal(out, "the "+label+"'s upload"); err != nil {
		return Uploaded{}, err
	}
	target, err := uploadURLFor(strings.TrimSpace(str(out, "upload_full_url")), str(out, "upload_param"), fileKeyHex, label)
	if err != nil {
		return Uploaded{}, err
	}
	// One try: the caller retries transient failures with backoff and a fresh upload URL. The request carries no
	// Authorization: the bot token belongs to iLink, not the CDN.
	query, err := c.putCDN(ctx, target, cipher, timeout, label)
	if err != nil {
		return Uploaded{}, err
	}
	return Uploaded{Query: query, KeyHex: keyHex, RawSize: len(data), CipherSize: len(cipher)}, nil
}

// uploadURL is where a picture goes: getuploadurl's full URL (a Tencent HTTPS URL only), else the CDN's upload with
// its encrypted parameter.
func uploadURL(full, param, fileKey string) (string, error) {
	return uploadURLFor(full, param, fileKey, "picture")
}

func uploadURLFor(full, param, fileKey, label string) (string, error) {
	if full := strings.TrimSpace(full); full != "" {
		u, err := url.Parse(full)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || (u.Port() != "" && u.Port() != "443") || !tencentHost(u.Hostname()) {
			return "", &Error{Code: CodeProtocol, Msg: "upload URL is not a Tencent HTTPS URL (" + formatURLDiag("upload_url", u, err, false) + ")"}
		}
		return u.String(), nil
	}
	param = strings.TrimSpace(param)
	if param == "" {
		return "", &Error{Code: CodeBadResponse, Msg: "iLink named no upload URL for the " + label, Retry: true}
	}
	return cdnUploadBase + "/upload?" + url.Values{"encrypted_query_param": {param}, "filekey": {fileKey}}.Encode(), nil
}

// putCDN posts encrypted media to target and returns the download reference the CDN answers.
func (c *Client) putCDN(ctx context.Context, target string, cipher []byte, timeout time.Duration, label string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, target, bytes.NewReader(cipher))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.http.Do(req)
	if err != nil {
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded): // the caller's deadline, reported as call reports it
			return "", &Error{Code: CodeTimeout, Msg: label + " upload timed out", Retry: true}
		case ctx.Err() != nil:
			return "", &Error{Code: CodeAborted, Msg: label + " upload cancelled", Retry: true}
		case errors.Is(cctx.Err(), context.DeadlineExceeded):
			return "", &Error{Code: CodeTimeout, Msg: label + " upload timed out", Retry: true}
		}
		return "", &Error{Code: CodeNetwork, Msg: label + " upload failed", Retry: true, err: err}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, cdnAnswerMost))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", &Error{Code: CodeHTTP, Msg: fmt.Sprintf("%s upload answered HTTP %d", label, resp.StatusCode),
			Retry: resp.StatusCode >= 500 || resp.StatusCode == 429, status: resp.StatusCode}
	}
	query := strings.TrimSpace(resp.Header.Get("x-encrypted-param"))
	if query == "" {
		return "", &Error{Code: CodeBadResponse, Msg: label + " upload answered no download reference", Retry: true}
	}
	return query, nil
}

// SendImage sends an uploaded picture to peer as the bot, in the chat of contextToken; clientID makes the send
// idempotent on iLink's side. It returns the server message id, which a later ref_msg.svr_id can reference.
func (c *Client) SendImage(ctx context.Context, peer, contextToken, clientID string, u Uploaded) (string, error) {
	if strings.TrimSpace(peer) == "" || strings.TrimSpace(contextToken) == "" || strings.TrimSpace(clientID) == "" ||
		u.Query == "" || !hex32.MatchString(u.KeyHex) || u.CipherSize <= 0 {
		return "", &Error{Code: CodeProtocol, Msg: "incomplete iLink picture message"}
	}
	item := map[string]any{"type": itemImage, "image_item": map[string]any{
		// The key goes both ways WeChat carries it: media.aes_key is base64 of the key's hex text, as openclaw-weixin
		// sends it, and the image's own aeskey is the hex key, which is where a received picture has it (message.go).
		"media":    cdnMediaRef(u),
		"aeskey":   u.KeyHex,
		"mid_size": u.CipherSize,
	}}
	return c.sendItem(ctx, peer, contextToken, clientID, item, "the picture")
}

// SendFile sends an uploaded file attachment to peer as the bot, in the chat of contextToken; clientID makes the send
// idempotent on iLink's side. file_item.len carries the plaintext byte length as a decimal string, matching
// openclaw-weixin (src/messaging/send.ts).
func (c *Client) SendFile(ctx context.Context, peer, contextToken, clientID, fileName string, u Uploaded) (string, error) {
	name := strings.TrimSpace(fileName)
	if strings.TrimSpace(peer) == "" || strings.TrimSpace(contextToken) == "" || strings.TrimSpace(clientID) == "" ||
		name == "" || hasControlChar(name) || u.Query == "" || !hex32.MatchString(u.KeyHex) || u.RawSize <= 0 {
		return "", &Error{Code: CodeProtocol, Msg: "incomplete iLink file message"}
	}
	item := map[string]any{"type": itemFile, "file_item": map[string]any{
		"media":     cdnMediaRef(u),
		"file_name": name,
		"len":       strconv.Itoa(u.RawSize),
	}}
	return c.sendItem(ctx, peer, contextToken, clientID, item, "the file")
}

// SendVideo sends an uploaded video to peer as the bot, in the chat of contextToken; clientID makes the send
// idempotent on iLink's side. video_item.video_size carries the ciphertext byte length, matching openclaw-weixin
// (src/messaging/send.ts).
func (c *Client) SendVideo(ctx context.Context, peer, contextToken, clientID string, u Uploaded) (string, error) {
	if strings.TrimSpace(peer) == "" || strings.TrimSpace(contextToken) == "" || strings.TrimSpace(clientID) == "" ||
		u.Query == "" || !hex32.MatchString(u.KeyHex) || u.CipherSize <= 0 {
		return "", &Error{Code: CodeProtocol, Msg: "incomplete iLink video message"}
	}
	item := map[string]any{"type": itemVideo, "video_item": map[string]any{
		"media":      cdnMediaRef(u),
		"video_size": u.CipherSize,
	}}
	return c.sendItem(ctx, peer, contextToken, clientID, item, "the video")
}

func cdnMediaRef(u Uploaded) map[string]any {
	return map[string]any{
		"encrypt_query_param": u.Query,
		"aes_key":             base64.StdEncoding.EncodeToString([]byte(u.KeyHex)),
		"encrypt_type":        1,
	}
}

func (c *Client) sendItem(ctx context.Context, peer, contextToken, clientID string, item map[string]any, what string) (string, error) {
	msg := map[string]any{
		"from_user_id":  "",
		"to_user_id":    peer,
		"client_id":     clientID,
		"message_type":  typeBot,
		"message_state": stateFinish,
		"item_list":     []any{item},
		"context_token": contextToken,
	}
	out, err := c.call(ctx, http.MethodPost, "ilink/bot/sendmessage", map[string]any{"msg": msg, "base_info": c.baseInfo()}, true, apiTimeout, nil)
	if err != nil {
		return "", err
	}
	if err := sendRefusal(out, what); err != nil {
		return "", err
	}
	return responseMessageID(out["message_id"]), nil
}
