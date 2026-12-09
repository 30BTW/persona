// This file holds the owner's leading bracket-prefix rules for generated titles (e.g. "[体验测试]"):
// extracting the label from the start of the first message and placing it immediately before the
// topic of a "MMDD | kind | topic" title. Pure and stateless; the assistant root package calls
// these while assembling conversation and agent titles.
package titleguard

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// leadingTagRe matches a bracket label the owner wrote at the very start of the first message, allowing
// leading whitespace and stripped tag blocks (the title input already has context blocks replaced by spaces).
var leadingTagRe = lazyre.New(`^\s*(?:<[^>]+>\s*)*([\[【][^\]】\r\n]{1,20}[\]】])`) // i18n-ignore: the full-width brackets the owner may type

// placeholders are bracket tokens that stand for an attached image/file rather than a user label.
var placeholders = map[string]bool{
	"图片": true, "照片": true, "图像": true, "截图": true, "附件": true, "文件": true, // i18n-ignore: placeholders chat apps write, matched
	"视频": true, "语音": true, "音频": true, "消息": true, "贴图": true, // i18n-ignore: placeholders chat apps write, matched
	"image": true, "photo": true, "screenshot": true, "attachment": true, "file": true,
	"video": true, "audio": true, "voice": true, "message": true, "img": true,
}

// LeadingTag returns the user's leading bracket prefix as written (e.g. "[体验测试]"), or "" when there
// is none or it is a media placeholder / too long to be a label (UX review G16: the auto title dropped
// "[体验测试]").
func LeadingTag(firstUser string) string {
	m := leadingTagRe.FindStringSubmatch(firstUser)
	if m == nil {
		return ""
	}
	tag := strings.TrimSpace(m[1])
	inner := strings.Trim(strings.TrimSpace(tag), "[]【】") // i18n-ignore: the label's brackets, as the owner typed them
	if inner == "" || utf8.RuneCountInString(inner) > 16 {
		return ""
	}
	if placeholders[strings.ToLower(strings.TrimSpace(inner))] {
		return ""
	}
	return tag
}

// WithTag places the owner's bracket tag immediately before the topic of a "MMDD | kind | topic" title.
func WithTag(title, tag string) string {
	if tag == "" {
		return title
	}
	if i := strings.LastIndex(title, " | "); i >= 0 {
		return title[:i+3] + tag + " " + title[i+3:]
	}
	return tag + " " + title
}

// Compose builds the "MMDD | kind | topic" title for a generated conversation title and attaches the
// owner's leading tag exactly once: when the cut topic already begins with the tag (the fallback topic
// is cut from the first message), the tag is not drawn a second time.
func Compose(day, kind, topic, tag string) string {
	base := day + " | " + kind + " | " + topic
	if tag != "" && !strings.HasPrefix(strings.TrimSpace(topic), tag) {
		return WithTag(base, tag)
	}
	return base
}
