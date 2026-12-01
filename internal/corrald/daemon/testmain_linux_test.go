//go:build linux

package daemon

import (
	"os"
	"testing"
)

// The integration binaries are built once into a directory shared by the
// whole run (see getTestBinaries); remove it when the run ends.
func TestMain(m *testing.M) {
	code := m.Run()
	if testBinDir != "" {
		_ = os.RemoveAll(testBinDir)
	}
	os.Exit(code)
}
