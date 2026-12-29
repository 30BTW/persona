//go:build linux || darwin

package codec

import (
	"fmt"

	"github.com/ebitengine/purego"
)

func (l *Library) Close() error {
	if l == nil || l.handle == 0 {
		return nil
	}
	h := l.handle
	l.handle = 0
	return purego.Dlclose(h)
}

func open(path string) (*Library, error) {
	h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("cannot load OpenH264 (check the system C++ runtime): %w", err)
	}
	l := &Library{handle: h}
	for name, dst := range map[string]any{"WelsCreateSVCEncoder": &l.create, "WelsDestroySVCEncoder": &l.destroy} {
		addr, err := purego.Dlsym(h, name)
		if err != nil {
			purego.Dlclose(h)
			return nil, err
		}
		purego.RegisterFunc(dst, addr)
	}
	return l, nil
}
