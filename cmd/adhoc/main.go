// Command adhoc is a tmux-based manager for many interactive Claude Code
// sessions.
package main

import (
	"os"

	"github.com/ChahwanSong/adhoc/internal/cli"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(cli.Main(os.Args, version))
}
