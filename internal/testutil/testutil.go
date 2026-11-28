// Package testutil holds helpers shared by adhoc's tests.
package testutil

import (
	"os"
	"testing"
)

// socketRoom is how many bytes a test may append to ShortTempDir's result
// (e.g. "/h/state/run/ctl.sock") and stay under the 107-byte unix socket
// path limit.
const socketRoom = 40

// ShortTempDir returns t.TempDir(), or a fresh directory under /tmp
// (removed at cleanup) when t.TempDir() is too long to hold a unix socket,
// as happens with a long TMPDIR.
func ShortTempDir(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	if len(dir)+socketRoom <= 107 {
		return dir
	}
	dir, err := os.MkdirTemp("/tmp", "adhoc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}
