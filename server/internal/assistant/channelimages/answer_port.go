package channelimages

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/localimage"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/remoteimage"
)

var (
	errSensitivePath = errors.New("image path is in a credential or configuration location")
	errSymlink       = errors.New("symbolic links are not allowed for answer images")
	errFeishuType    = errors.New("not a PNG, JPEG, WebP or GIF")
)

// ReadStrict reads a local answer image strictly inside r's directory with no symbolic links
// allowed anywhere inside the root, no ".." segments, no credential/config paths (SensitivePath),
// regular non-empty files at most localimage.MaxBytes, real magic bytes (PNG, JPEG, WebP or GIF),
// and full decode / downscale verification through remoteimage.
func (r Root) ReadStrict(path string, check func([]byte) error, fit func([]byte) (*remoteimage.Image, error)) (channel.Blob, error) {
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
		return channel.Blob{}, errors.New("image path escapes assistant directory")
	}
	if localimage.SensitivePath(filepath.Join(realRoot, rel), r.home, cleanRoot, realRoot) {
		return channel.Blob{}, errSensitivePath
	}
	if err := rejectSymlinkComponents(realRoot, rel); err != nil {
		return channel.Blob{}, err
	}
	_, data, _, err := localimage.Read(realRoot, rel)
	if err != nil {
		return channel.Blob{}, err
	}
	if err := rejectSymlinkComponents(realRoot, rel); err != nil {
		return channel.Blob{}, err
	}
	mime, ok := feishuImageMIME(data)
	if !ok {
		return channel.Blob{}, errFeishuType
	}
	if len(data) <= channel.ImageMost {
		if check == nil {
			return channel.Blob{}, errNoCheck
		}
		if err := check(data); err != nil {
			return channel.Blob{}, err
		}
		return channel.Blob{MIME: mime, Data: data}, nil
	}
	if fit == nil {
		return channel.Blob{}, errTooLarge
	}
	img, err := fit(data)
	if err != nil {
		return channel.Blob{}, err
	}
	mime, ok = feishuImageMIME(img.Data)
	if !ok || len(img.Data) > channel.ImageMost {
		return channel.Blob{}, errTooLarge
	}
	return channel.Blob{MIME: mime, Data: img.Data}, nil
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

// rejectSymlinkComponents walks every path component of rel inside os.OpenRoot(realRoot) with
// Lstat and refuses any symbolic link (intermediate or leaf).
func rejectSymlinkComponents(realRoot, rel string) error {
	dirRoot, err := os.OpenRoot(realRoot)
	if err != nil {
		return err
	}
	defer dirRoot.Close()

	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	prefix := ""
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return errors.New("invalid relative image path")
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

// feishuImageMIME returns the MIME type detected from magic bytes when it is one of the formats
// both remoteimage decodes and Feishu's im/v1/images API accepts: PNG, JPEG, WebP or GIF.
func feishuImageMIME(data []byte) (string, bool) {
	mime, _, ok := botcard.DetectImageMIME(data)
	if !ok {
		return "", false
	}
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return mime, true
	default:
		return "", false
	}
}

// AnswerImagePort is the constructor-built read-only port promoted through larkHost so the Lark
// module can resolve Feishu answer images (public http(s) URLs through remoteimage, and owner-DM
// local files strictly inside the local assistant directory) without growing the assistant root.
type AnswerImagePort struct {
	localRoot func(ctx context.Context, machine string) Root
	fetcher   *remoteimage.Fetcher
	get       func(ctx context.Context, caller, rawURL string, size int) (*remoteimage.Image, error)
	logf      func(format string, args ...any)
}

// NewAnswerImagePort binds the manager's local assistant root lookup and remoteimage fetcher.
func NewAnswerImagePort(localRoot func(context.Context, string) Root, fetcher *remoteimage.Fetcher, get func(context.Context, string, string, int) (*remoteimage.Image, error), logf func(string, ...any)) AnswerImagePort {
	return AnswerImagePort{localRoot: localRoot, fetcher: fetcher, get: get, logf: logf}
}

// CanSendLocalImage reports whether a conversation on machine running in sessionCwd (or starting
// fresh there) can deliver local assistant-directory images on the owner's private Feishu DM.
func (p AnswerImagePort) CanSendLocalImage(ctx context.Context, machine, sessionCwd string, isNew bool) bool {
	if p.localRoot == nil {
		return false
	}
	root := p.localRoot(ctx, machine)
	return root.Reads() && (isNew || root.IsDir(sessionCwd))
}

// ResolveAnswerImage loads one standalone Markdown block image for a Feishu card. Public http(s)
// URLs go through remoteimage (open internet only, decoded and fitted within channel.ImageMost).
// Local paths are read only when allowLocal is true (owner DM on a local machine), strictly inside
// the assistant directory with symlinks and credential paths rejected.
func (p AnswerImagePort) ResolveAnswerImage(ctx context.Context, machine string, allowLocal bool, address string) (channel.Blob, bool) {
	logf := p.logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if IsLocal(address) {
		if !allowLocal || p.localRoot == nil {
			return channel.Blob{}, false
		}
		root := p.localRoot(ctx, machine)
		var check func([]byte) error
		var fit func([]byte) (*remoteimage.Image, error)
		if p.fetcher != nil {
			check = func(data []byte) error { return p.fetcher.Check(ctx, data) }
			fit = func(data []byte) (*remoteimage.Image, error) { return p.fetcher.Fit(ctx, data, channel.ImageMost) }
		}
		blob, err := root.ReadStrict(address, check, fit)
		if err != nil {
			logf("channels: %s: local answer image skipped: %v", channel.Feishu, err)
			return channel.Blob{}, false
		}
		return blob, true
	}
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return channel.Blob{}, false
	}
	get := p.get
	if get == nil && p.fetcher != nil {
		get = p.fetcher.Get
	}
	return fetch(ctx, channel.Feishu, address, get, logf)
}
