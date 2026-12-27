package kb

import (
	"errors"
	"io/fs"
	"os"
)

// The images of a meeting's photos and shared documents that the recording extension stored as assets (kbdoc_assets.go),
// where a trim or a delete is about their files.

func photoKBDocAssetID(id string) string { return "dw-photo-" + id }

// keepAssetsLocked drops recording id's assets but those keep names, with the bytes nothing names any more; whether any
// went. The manifest is written before the files go, so a crash between leaves files the next call finds unnamed. The
// caller holds recFilesMu.
func (s *Store) keepAssetsLocked(id string, keep func(assetID string) bool) (bool, error) {
	manifest, err := readAssetManifestDiskLocked(s, id)
	if err != nil {
		return false, err // nothing goes that cannot be told unnamed
	}
	named, changed := map[string]bool{}, false
	for assetID, rec := range manifest.Assets {
		if keep(assetID) {
			named[rec.Blob] = true
		} else {
			delete(manifest.Assets, assetID)
			changed = true
		}
	}
	dir := s.path(KindRecording, id, kbdocAssetBlobDir)
	if len(manifest.Assets) == 0 {
		if err := os.Remove(kbdocManifestPath(s, id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return changed, err
		}
		_, err := os.Stat(dir)
		return changed || err == nil, os.RemoveAll(dir)
	}
	if changed {
		if err := writeAssetManifestLocked(s, id, manifest); err != nil {
			return true, err
		}
	}
	files, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return changed, nil
	}
	for _, f := range files {
		if named[f.Name()] {
			continue
		}
		if err := os.RemoveAll(kbdocBlobPath(s, id, f.Name())); err != nil {
			return true, err
		}
		changed = true
	}
	return changed, err
}

// citesUnreadLocked is why the images recording id's minutes cite cannot be told, nil when they can (with no minutes,
// none). The caller holds recFilesMu.
func (s *Store) citesUnreadLocked(id string) error {
	_, _, photos := s.readPhotosLocked(id)
	_, _, artifacts := s.readArtifactsLocked(id)
	var minutes Minutes
	_, err := readJSON(s.path(KindRecording, id, "minutes.json"), &minutes)
	return errors.Join(photos, artifacts, err)
}

// trimAssetsLocked keeps the images of the photos and documents a trimmed recording still lists: those its minutes
// cite. The caller holds recFilesMu, the books trimmed already.
func (s *Store) trimAssetsLocked(id string) (bool, error) {
	photos, _, err := s.readPhotosLocked(id)
	if err != nil {
		return false, err
	}
	artifacts, _, err := s.readArtifactsLocked(id)
	if err != nil {
		return false, err
	}
	kept := map[string]bool{}
	for _, p := range photos.Photos {
		kept[photoKBDocAssetID(string(p.ID))] = true
	}
	for _, a := range artifacts.Artifacts {
		kept[artifactKBDocAssetID(string(a.ID))] = true
	}
	return s.keepAssetsLocked(id, func(assetID string) bool { return kept[assetID] })
}

// dropDeletedPhotos removes the image of every photo recording id's book has as deleted, whose number and id no other
// photo gets; its words leave the search index with the next update.
func (s *Store) dropDeletedPhotos(id string) error {
	s.recFilesMu.Lock()
	defer s.recFilesMu.Unlock()
	book, _, err := s.readPhotosLocked(id)
	if err != nil || len(book.Deleted) == 0 {
		return err
	}
	gone, dropped := map[string]bool{}, false
	for _, ref := range book.Deleted {
		gone[photoKBDocAssetID(string(ref.ID))] = true
		for _, mime := range []string{PhotoJPEG, PhotoPNG} {
			switch err := os.Remove(s.path(KindRecording, id, photosDir, storedPhoto{N: ref.N, Mime: mime}.FileName())); {
			case err == nil:
				dropped = true
			case !errors.Is(err, fs.ErrNotExist):
				return err
			}
		}
	}
	assets, err := s.keepAssetsLocked(id, func(assetID string) bool { return !gone[assetID] })
	if dropped || assets {
		s.SearchIndexPurge()
	}
	return err
}
