package importer

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildRejectsOverflowingRect(t *testing.T) {
	dir := t.TempDir()
	sprites, rects := impReferenceFixture(t, dir, true)
	doc := fmt.Sprintf(`{"eyes":{"rect":[%d,0,1,1]},"mouth":{"rect":[221,286,64,48]}}`, math.MaxInt)
	if err := os.WriteFile(rects, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Build(Options{
		Base: filepath.Join(dir, "base.png"), Sprites: sprites, Rects: rects, Out: filepath.Join(dir, "out"),
	})
	if err == nil {
		t.Fatal("Build accepted a rect whose end overflows")
	}
	if !strings.Contains(err.Error(), "eyes.rect") {
		t.Fatalf("error does not name the overflowing rect: %v", err)
	}
}
