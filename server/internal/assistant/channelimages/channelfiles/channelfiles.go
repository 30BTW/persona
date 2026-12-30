// Package channelfiles extracts standalone local file links from an owner's private channel
// answer and reads them strictly inside the manager's local assistant directory (#14462,
// docs/extensions/channels.md "Capabilities").
//
// A local file link written on a line of its own as [label](/abs/path/to/file.mp3),
// [label](~/path/to/file.mp3), or [label](</abs/path/with spaces (1).mp3>) is read through
// os.Root only when the channel declares capabilities.files_out, the reply is an owner's
// private OutAnswer, and the conversation runs on a local computer whose node the manager
// itself starts. Symlink components inside the root, ".." segments, relative paths,
// credential/config paths (localimage.SensitivePath), non-regular files, empty files, and
// files larger than channel.FileOutMost are rejected. Links inside fenced or indented code
// blocks, inline links, Markdown image lines (![...](...)), and non-local links (such as
// https://...) are left untouched. Any standalone local file link that cannot be sent is
// replaced with a localized plain-text location note.
//
//persona:layer library
package channelfiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/channelimages"
	"github.com/nwverse/persona/server/internal/assistant/localimage"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/remoteimage"
)

// markdownLink matches one Markdown link [label](address "title"), with address either bare
// (no spaces or parentheses) or enclosed in <...> so filenames with spaces or parentheses work.
var markdownLink = lazyre.New(`\[([^\]\n]*)\]\(\s*(?:<([^<>\n]+)>|([^\s()<>]+))(?:\s+"[^"\n]*")?\s*\)`)

type blockLink struct{ label, address string }

// Root is the assistant working directory on the manager's own computer from which private
// channel answers may attach local files. The zero Root reads nothing (for example on remote
// computers or non-private replies).
type Root struct{ dir, home string }

// NewRoot returns the Root for assistant directory dir and home directory home, or the zero
// Root when dir is empty.
func NewRoot(dir, home string) Root {
	if dir == "" {
		return Root{}
	}
	return Root{dir: dir, home: home}
}

// Reads reports whether r is non-zero and allowed to read local files.
func (r Root) Reads() bool { return r.dir != "" }

// IsDir reports whether path names r's directory, directly or after following symbolic links.
func (r Root) IsDir(path string) bool {
	if r.dir == "" || path == "" {
		return false
	}
	if filepath.Clean(path) == filepath.Clean(r.dir) {
		return true
	}
	a, errA := filepath.EvalSymlinks(path)
	b, errB := filepath.EvalSymlinks(r.dir)
	return errA == nil && errB == nil && a == b
}

// IsLocal reports whether address names a local filesystem path: an absolute path or ~/... .
func IsLocal(address string) bool {
	return filepath.IsAbs(address) || strings.HasPrefix(address, "~/")
}

var (
	errNoRoot        = errors.New("no directory to read files from on this computer")
	errNoHome        = errors.New("the computer's home directory is not known")
	errRelative      = errors.New("not an absolute path")
	errParent        = errors.New("the path has a '..' part")
	errSensitivePath = errors.New("file path is in a credential or configuration location")
	errOutsideRoot   = errors.New("file path escapes assistant directory")
	errSymlink       = errors.New("symbolic links are not allowed for answer files")
	errNotRegular    = errors.New("file path is not a regular file")
	errEmpty         = errors.New("file is empty")
	errTooLarge      = fmt.Errorf("file exceeds %d MiB limit", channel.FileOutMost>>20)
)

// Read strictly reads one local file inside r's directory through os.OpenRoot, rejecting
// relative paths, ".." components, credential/config locations (localimage.SensitivePath),
// any symlink component inside the root, non-regular files, empty files, and files over
// channel.FileOutMost.
func (r Root) Read(path string) (channel.Blob, error) {
	if r.dir == "" {
		return channel.Blob{}, errNoRoot
	}
	if hasParent(path) {
		return channel.Blob{}, errParent
	}
	abs := path
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if r.home == "" {
			return channel.Blob{}, errNoHome
		}
		abs = filepath.Join(r.home, rest)
	}
	if !filepath.IsAbs(abs) {
		return channel.Blob{}, errRelative
	}
	cleanAbs := filepath.Clean(abs)
	cleanRoot := filepath.Clean(r.dir)
	realRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		return channel.Blob{}, err
	}
	realRoot = filepath.Clean(realRoot)
	if localimage.SensitivePath(cleanAbs, r.home, cleanRoot, realRoot) {
		return channel.Blob{}, errSensitivePath
	}
	rel, ok := strictRelUnderRoot(cleanRoot, realRoot, cleanAbs)
	if !ok {
		return channel.Blob{}, errOutsideRoot
	}
	if localimage.SensitivePath(filepath.Join(realRoot, rel), r.home, cleanRoot, realRoot) {
		return channel.Blob{}, errSensitivePath
	}

	dirRoot, err := os.OpenRoot(realRoot)
	if err != nil {
		return channel.Blob{}, err
	}
	defer dirRoot.Close()

	if err := rejectSymlinkComponents(dirRoot, rel); err != nil {
		return channel.Blob{}, err
	}
	fi, err := dirRoot.Lstat(rel)
	if err != nil {
		return channel.Blob{}, err
	}
	if !fi.Mode().IsRegular() {
		return channel.Blob{}, errNotRegular
	}
	if fi.Size() <= 0 {
		return channel.Blob{}, errEmpty
	}
	if fi.Size() > channel.FileOutMost {
		return channel.Blob{}, errTooLarge
	}

	f, err := openRootFile(dirRoot, rel)
	if err != nil {
		return channel.Blob{}, err
	}
	defer f.Close()

	// Post-open fstat eliminates TOCTOU swaps to FIFOs, device nodes, or oversize files.
	ofi, err := f.Stat()
	if err != nil {
		return channel.Blob{}, err
	}
	if !ofi.Mode().IsRegular() {
		return channel.Blob{}, errNotRegular
	}
	if ofi.Size() <= 0 {
		return channel.Blob{}, errEmpty
	}
	if ofi.Size() > channel.FileOutMost {
		return channel.Blob{}, errTooLarge
	}

	data, err := io.ReadAll(io.LimitReader(f, channel.FileOutMost+1))
	if err != nil {
		return channel.Blob{}, err
	}
	if len(data) == 0 {
		return channel.Blob{}, errEmpty
	}
	if len(data) > channel.FileOutMost {
		return channel.Blob{}, errTooLarge
	}
	if err := rejectSymlinkComponents(dirRoot, rel); err != nil {
		return channel.Blob{}, err
	}

	name := filepath.Base(rel)
	return channel.Blob{
		Name: name,
		MIME: detectMIME(name, data),
		Data: data,
	}, nil
}

// CollectAll collects channel-supported images and local files for a channel reply,
// enforcing the private-answer and local-machine boundaries in one place.
func CollectAll(ctx context.Context, id, text, replyKind string, v channel.View, lang i18n.Lang, isLocal bool, dir, home, machineName string, fetcher *remoteimage.Fetcher, get func(context.Context, string, string, int) (*remoteimage.Image, error), logf func(string, ...any)) (string, []channel.Blob, []channel.Blob) {
	var images, files []channel.Blob
	privateAnswer := replyKind == channel.OutAnswer && v.Kind != channel.KindMention
	if v.Capabilities.ImagesOut && (replyKind == channel.OutAnswer || replyKind == channel.OutPush) {
		var imgRoot channelimages.Root
		if privateAnswer && isLocal {
			imgRoot = channelimages.NewRoot(dir, home)
		}
		text, images = channelimages.Collect(ctx, id, text, lang, imgRoot, fetcher, get, logf)
	}
	if privateAnswer {
		var fileRoot Root
		if isLocal {
			fileRoot = NewRoot(dir, home)
		}
		text, files = Collect(id, text, lang, v.Capabilities.FilesOut, fileRoot, machineName, logf)
	}
	return text, images, files
}

// Collect extracts standalone local file links from text. When filesOut is true and local.Reads()
// holds, up to channel.FilesOutMost valid files are read and returned for delivery while their
// lines leave text. Any link that is over the limit, disallowed, on a non-files_out channel, on
// a non-local machine, in a non-private reply, or unreadable is replaced by a localized fallback
// line naming the file, computer (when known), and path.
func Collect(id, text string, lang i18n.Lang, filesOut bool, local Root, machineName string, logf func(string, ...any)) (string, []channel.Blob) {
	return Take(text, func(_, address string) (channel.Blob, bool) {
		if !filesOut || !local.Reads() {
			return channel.Blob{}, false
		}
		blob, err := local.Read(address)
		if err != nil {
			if logf != nil {
				logf("channels: %s: a file of the answer on this computer was not sent: %v", id, err)
			}
			return channel.Blob{}, false
		}
		return blob, true
	}, func(label, address string) string {
		return FallbackLine(lang, label, machineName, address)
	})
}

// FallbackLine formats the localized plain-text location note for a local file link that was
// not attached as a file.
func FallbackLine(lang i18n.Lang, label, machineName, address string) string {
	name := strings.TrimSpace(label)
	if name == "" {
		name = filepath.Base(address)
	}
	if machine := strings.TrimSpace(machineName); machine != "" {
		return i18n.T(lang, "assistant-channels_plugin.file_link_machine", i18n.Args{
			"name":    i18n.Verbatim(name),
			"machine": i18n.Verbatim(machine),
			"path":    i18n.Verbatim(address),
		})
	}
	return i18n.T(lang, "assistant-channels_plugin.file_link", i18n.Args{
		"name": i18n.Verbatim(name),
		"path": i18n.Verbatim(address),
	})
}

// Take scans text using CommonMark block rules (skipping fenced/indented code blocks and inline
// prose, respecting list item indentation) and extracts standalone local file link lines.
// send is called for each link while fewer than channel.FilesOutMost files have been accepted.
// Any link not sent is replaced with fallback(label, address).
func Take(text string, send func(label, address string) (channel.Blob, bool), fallback func(label, address string) string) (string, []channel.Blob) {
	lines := strings.Split(text, "\n")
	gone := make([]bool, len(lines))
	var blobs []channel.Blob
	changed := false
	fence := ""
	para, code := false, false
	var items []int
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		indent := indentOf(line)
		base := 0
		if len(items) > 0 {
			base = items[len(items)-1]
		}
		if fence != "" {
			if indent < base+4 && strings.HasPrefix(trimmed, fence) && strings.TrimLeft(trimmed, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if trimmed == "" {
			para = false
			continue
		}
		if !para {
			for len(items) > 0 && indent < items[len(items)-1] {
				items = items[:len(items)-1]
			}
			base = 0
			if len(items) > 0 {
				base = items[len(items)-1]
			}
		}
		if indent >= base+4 && (!para || code) {
			code = true
			continue
		}
		code, para = false, true
		if content, ok := listItem(line); ok {
			for len(items) > 0 && indent < items[len(items)-1] {
				items = items[:len(items)-1]
			}
			items = append(items, content)
			continue
		}
		if mark := fenceOf(trimmed); mark != "" && indent < base+4 {
			fence, para = mark, false
			continue
		}
		links, ok := blockLinks(trimmed)
		if !ok {
			continue
		}
		var kept []string
		for _, link := range links {
			if len(blobs) >= channel.FilesOutMost {
				kept = append(kept, fallback(link.label, link.address))
				continue
			}
			blob, ok := send(link.label, link.address)
			if !ok {
				kept = append(kept, fallback(link.label, link.address))
				continue
			}
			blobs = append(blobs, blob)
		}
		lines[i], gone[i], changed = strings.Join(kept, "\n"), len(kept) == 0, true
	}
	if !changed {
		return text, nil
	}
	return withoutLines(lines, gone), blobs
}

// blockLinks parses a trimmed line that holds only Markdown local-file links (and spaces).
// Image syntax (![...](...)), web URLs, relative links, and lines with surrounding prose return false.
func blockLinks(line string) ([]blockLink, bool) {
	if !strings.HasPrefix(line, "[") {
		return nil, false
	}
	matches := markdownLink.FindAllStringSubmatchIndex(line, -1)
	if len(matches) == 0 {
		return nil, false
	}
	var links []blockLink
	at := 0
	for _, m := range matches {
		if strings.TrimSpace(line[at:m[0]]) != "" {
			return nil, false
		}
		var address string
		if m[4] >= 0 {
			address = strings.TrimSpace(line[m[4]:m[5]])
		} else {
			address = line[m[6]:m[7]]
		}
		if !IsLocal(address) {
			return nil, false
		}
		links = append(links, blockLink{label: strings.TrimSpace(line[m[2]:m[3]]), address: address})
		at = m[1]
	}
	if strings.TrimSpace(line[at:]) != "" {
		return nil, false
	}
	return links, true
}

func hasParent(path string) bool {
	for _, part := range strings.FieldsFunc(path, func(c rune) bool { return c == '/' || c == filepath.Separator }) {
		if part == ".." {
			return true
		}
	}
	return false
}

// strictRelUnderRoot resolves cleanAbs as a strict relative path under realRoot without resolving
// any path segment inside the root directory itself. Ancestor aliases above the root (such as
// /var -> /private/var or a symlinked home directory) are matched by resolving only the ancestor.
func strictRelUnderRoot(cleanRoot, realRoot, cleanAbs string) (string, bool) {
	isStrictRel := func(rel string) bool {
		return rel != "" && rel != "." && rel != ".." &&
			!strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
			!filepath.IsAbs(rel)
	}
	if rel, err := filepath.Rel(realRoot, cleanAbs); err == nil && isStrictRel(rel) {
		return rel, true
	}
	if cleanRoot != realRoot {
		if rel, err := filepath.Rel(cleanRoot, cleanAbs); err == nil && isStrictRel(rel) {
			return rel, true
		}
	}
	anc := filepath.Dir(cleanAbs)
	for {
		if ancReal, err := filepath.EvalSymlinks(anc); err == nil && filepath.Clean(ancReal) == realRoot {
			if rel, err := filepath.Rel(anc, cleanAbs); err == nil && isStrictRel(rel) {
				return rel, true
			}
			return "", false
		}
		parent := filepath.Dir(anc)
		if parent == anc {
			return "", false
		}
		anc = parent
	}
}

// rejectSymlinkComponents walks every component of rel inside dirRoot with Lstat and refuses any symlink.
func rejectSymlinkComponents(dirRoot *os.Root, rel string) error {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	prefix := ""
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return errors.New("invalid relative file path")
		}
		if i == 0 {
			prefix = part
		} else {
			prefix = filepath.Join(prefix, part)
		}
		fi, err := dirRoot.Lstat(prefix)
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return errSymlink
		}
	}
	return nil
}

// extMIME maps common media, document, and archive file extensions to canonical MIME types.
var extMIME = map[string]string{
	".mp3":  "audio/mpeg",
	".m4a":  "audio/mp4",
	".wav":  "audio/wav",
	".flac": "audio/flac",
	".ogg":  "audio/ogg",
	".aac":  "audio/aac",
	".opus": "audio/opus",
	".mp4":  "video/mp4",
	".mov":  "video/quicktime",
	".webm": "video/webm",
	".mkv":  "video/x-matroska",
	".pdf":  "application/pdf",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".doc":  "application/msword",
	".xls":  "application/vnd.ms-excel",
	".ppt":  "application/vnd.ms-powerpoint",
	".zip":  "application/zip",
	".tar":  "application/x-tar",
	".gz":   "application/gzip",
	".7z":   "application/x-7z-compressed",
	".csv":  "text/csv",
	".txt":  "text/plain",
	".md":   "text/markdown",
	".json": "application/json",
	".xml":  "application/xml",
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
}

func detectMIME(name string, data []byte) string {
	if m, ok := extMIME[strings.ToLower(filepath.Ext(name))]; ok {
		return m
	}
	detected := http.DetectContentType(data)
	if mediaType, _, err := mime.ParseMediaType(detected); err == nil && mediaType != "" {
		return mediaType
	}
	return "application/octet-stream"
}

func indentOf(line string) int {
	n := 0
	for _, c := range line {
		switch c {
		case ' ':
			n++
		case '\t':
			n += 4 - n%4
		default:
			return n
		}
	}
	return n
}

func listItem(line string) (int, bool) {
	col, rest := 0, line
	for rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
		if rest[0] == '\t' {
			col += 4 - col%4
		} else {
			col++
		}
		rest = rest[1:]
	}
	if thematicBreak(rest) {
		return 0, false
	}
	n := 0
	switch {
	case rest != "" && strings.IndexByte("-*+", rest[0]) >= 0:
		n = 1
	default:
		for n < len(rest) && n < 9 && rest[n] >= '0' && rest[n] <= '9' {
			n++
		}
		if n == 0 || n >= len(rest) || (rest[n] != '.' && rest[n] != ')') {
			return 0, false
		}
		n++
	}
	marker := col + n
	rest = rest[n:]
	if rest == "" || strings.TrimSpace(rest) == "" {
		return marker + 1, true
	}
	if rest[0] != ' ' && rest[0] != '\t' {
		return 0, false
	}
	end := marker
	for rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
		if rest[0] == '\t' {
			end += 4 - end%4
		} else {
			end++
		}
		rest = rest[1:]
	}
	if end-marker > 4 {
		return marker + 1, true
	}
	return end, true
}

func thematicBreak(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || strings.IndexByte("-*_", s[0]) < 0 {
		return false
	}
	n := 0
	for _, c := range s {
		switch {
		case byte(c) == s[0]:
			n++
		case c != ' ' && c != '\t':
			return false
		}
	}
	return n >= 3
}

func fenceOf(trimmed string) string {
	for _, c := range []string{"`", "~"} {
		if strings.HasPrefix(trimmed, c+c+c) {
			n := len(trimmed) - len(strings.TrimLeft(trimmed, c))
			return trimmed[:n]
		}
	}
	return ""
}

func withoutLines(lines []string, gone []bool) string {
	var out []string
	dropBlank := false
	for i, line := range lines {
		if gone[i] {
			dropBlank = len(out) == 0 || strings.TrimSpace(out[len(out)-1]) == ""
			continue
		}
		if dropBlank && strings.TrimSpace(line) == "" {
			continue
		}
		dropBlank = false
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
