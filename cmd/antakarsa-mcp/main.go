// Command antakarsa-mcp is the host-spawned sibling of antakarsa: it
// serves MCP (with or without the "mcp" subcommand), streams events,
// lists tasks and answers --version, through the shared internal/cli
// entrypoint.
//
// Build it with -H=windowsgui on Windows (release.mjs and the local
// rebuild commands in docs/development.md do): a GUI-subsystem binary
// gets no console window and therefore no paired conhost window when a
// host that ignores windowsHide spawns it. A plain `go build` produces a
// console binary with identical behaviour; only the subsystem differs.
package main

import (
	"os"

	"github.com/hamzahraihan/antakarsa/internal/cli"
)

func main() {
	cli.RunMCP(os.Args[1:])
}
