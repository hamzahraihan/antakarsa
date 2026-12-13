// Command antakarsa is the console binary: every command lives in
// internal/cli, shared with cmd/antakarsa-mcp. This file only wires
// os.Args to cli.Run so the package stays a thin front-end.
package main

import (
	"os"

	"github.com/hamzahraihan/antakarsa/internal/cli"
)

func main() {
	cli.Run(os.Args[1:])
}
