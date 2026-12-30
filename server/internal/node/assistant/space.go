package assistant

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
)

// A track's directory (#13472, nodeproto.TrackSpaces, docs/assistant/health.md "Tracks and kinds"): the manager
// names it on assistant.prepare with space; the node keeps its folders, writes its SPACE.md once, and writes CLAUDE.md
// and AGENTS.md as the instructions given followed by the SPACE.md it reads, so an edit of SPACE.md reaches the next
// conversation without the manager reading the file.

// SpacePrepare is assistant.prepare's space.
type SpacePrepare struct {
	// Slug is the track's: the directory must be that track's (tracks/<slug>).
	Slug string `json:"slug"`
	// InitialSpaceMD is the SPACE.md written when there is none; an existing one is never overwritten.
	InitialSpaceMD string `json:"initial_space_md"`
}

// SpaceFolders are the folders every track's directory has: what the user files into it, its recordings, and the
// platform's own (the SPACE.md history).
var SpaceFolders = []string{"inbox", "recordings", filepath.Join(".space", "history")}

// SpaceMDLimit bounds the SPACE.md that goes into the instructions; a longer one is cut there, saying so.
const SpaceMDLimit = 64 << 10

// PrepareSpaceDir keeps track directory dir (made already) as sp names it and answers its SPACE.md.
func PrepareSpaceDir(dir string, sp SpacePrepare) (string, error) {
	if err := CheckSpaceDir(dir, sp.Slug); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	for _, sub := range SpaceFolders {
		p := filepath.Join(dir, sub)
		if err := os.MkdirAll(p, 0o700); err != nil {
			return "", err
		}
		if fi, err := os.Lstat(p); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("%s: not a folder", p)
		}
	}
	md := filepath.Join(dir, "SPACE.md")
	if f, err := os.OpenFile(md, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		_, err = io.WriteString(f, sp.InitialSpaceMD)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return "", err
	}
	return ReadSpaceMD(md)
}

// CheckSpaceDir: dir is track slug's own directory (tracks/<slug> in a state directory), told from the path alone.
func CheckSpaceDir(dir, slug string) error {
	if !identity.ValidTrackSlug(slug) || !identity.IsAssistantDir(dir) || identity.SpaceOf(dir) != slug {
		return fmt.Errorf("%s is not the directory of track %q", dir, slug)
	}
	return nil
}

// ReadSpaceMD reads a track's SPACE.md: a plain file (never a link, nor one put in its place meanwhile: localpath.OpenNoBlock),
// cut at SpaceMDLimit.
func ReadSpaceMD(path string) (string, error) {
	f, err := localpath.OpenNoBlock(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s: not a plain file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, SpaceMDLimit+1))
	if err != nil {
		return "", err
	}
	if len(b) > SpaceMDLimit {
		b = append(bytes.ToValidUTF8(b[:SpaceMDLimit], nil), []byte("\n\n[SPACE.md is longer than 64 KB: the rest is not shown here]\n")...)
	}
	return string(b), nil
}

// SpaceInstructions are a track's CLAUDE.md and AGENTS.md: the instructions the manager gave, then its SPACE.md.
func SpaceInstructions(claudeMD, spaceMD string) string {
	return strings.TrimRight(claudeMD, "\n") + "\n\n" + spaceMD
}
