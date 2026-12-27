package integration_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(m *testing.M) {
	if dir := os.Getenv(nodeDirEnv); dir != "" && filepath.Base(os.Args[0]) == "ssh" {
		os.Exit(playNode(dir, os.Args[1:]))
	}
	os.Exit(dbtest.Main(m))
}
