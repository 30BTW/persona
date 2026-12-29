package local

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ValidateUploadConflict validates the conflict policy of a file.upload.begin request.
func ValidateUploadConflict(conflict string) error {
	switch conflict {
	case "", proto.UploadConflictReplace, proto.UploadConflictKeep:
		return nil
	default:
		return fmt.Errorf("unknown conflict %q", conflict)
	}
}

// ValidateUploadSize checks that size is non-negative and within limit.
func ValidateUploadSize(size, limit int64) error {
	if size < 0 {
		return fmt.Errorf("size is required")
	}
	if size > limit {
		return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("file is larger than %d MB", limit>>20)}
	}
	return nil
}

// CleanUploadNameForOS sanitizes a client-supplied upload filename so it cannot escape
// the target directory or use Windows-reserved device names.
func CleanUploadNameForOS(name string, windows bool) string {
	name = strings.ToValidUTF8(name, "_")
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r < 0x20 || r == 0x7f || (windows && r == ':') {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if windows {
		name = strings.TrimRight(name, ". ")
	}
	if name == "" || strings.Trim(name, ".") == "" {
		return "file"
	}
	if windows && machinefile.IsWindowsReservedName(name) {
		return "_" + name
	}
	return name
}

var uploadPlainExt = lazyre.New(`^\.[\p{L}\p{N}]{1,12}$`)

// Compound extensions stay whole: report.tar.gz -> report-<time>.tar.gz.
var uploadCompoundExts = []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst"}

// SplitUploadName splits off the extension and shortens the stem so the full name stays well under 255 bytes.
func SplitUploadName(name string) (stem, ext string) {
	lower := strings.ToLower(name)
	for _, c := range uploadCompoundExts {
		if strings.HasSuffix(lower, c) && len(name) > len(c) {
			stem, ext = name[:len(name)-len(c)], name[len(name)-len(c):]
		}
	}
	if ext == "" {
		ext = filepath.Ext(name)
		stem = strings.TrimSuffix(name, ext)
		if stem == "" || !uploadPlainExt.MatchString(ext) { // ".env", "notes. final", "a.._b"
			stem, ext = name, ""
		}
	}
	const maxStem = 180
	for len(stem) > maxStem {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	return stem, ext
}
