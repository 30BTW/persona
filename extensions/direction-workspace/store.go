package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

type store string

func (s store) dir(id string) (string, error) {
	if s == "" || !validID.MatchString(id) {
		return "", errors.New("extension data directory and a valid workspace ID are required")
	}
	return filepath.Join(string(s), "directions", id), nil
}

func (s store) load(id string) (workspace, error) {
	dir, err := s.dir(id)
	if err != nil {
		return workspace{}, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "workspace.json"))
	if err != nil {
		return workspace{}, err
	}
	var w workspace
	if err = json.Unmarshal(b, &w); err != nil || w.ID != id {
		return workspace{}, errors.New("invalid workspace data")
	}
	return w, nil
}

// update serializes CLI and hub writers on the directory inode. Readers see
// either complete version of the file. An unchanged import does no writes.
func (s store) update(id string, create bool, change func(*workspace) error) error {
	dir, err := s.dir(id)
	if err != nil {
		return err
	}
	if create {
		if err = os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	lock, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	w, err := s.load(id)
	if create && errors.Is(err, os.ErrNotExist) {
		w.ID = id
	} else if err != nil {
		return err
	}
	if err := change(&w); err != nil {
		if errors.Is(err, unchanged) {
			return nil
		}
		return err
	}
	f, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(w)
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, "workspace.json")); err != nil {
		return err
	}
	return lock.Sync()
}

var unchanged = errors.New("already imported")
