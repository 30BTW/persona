//go:build !linux && !darwin

package codec

import "errors"

// OpenH264 is only shipped for linux and darwin. Other builds keep the
// package compiling and fail closed if open is reached.
func open(string) (*Library, error) {
	return nil, errors.New("OpenH264 is unavailable on this platform")
}

func (l *Library) Close() error { return nil }
