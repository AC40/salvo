// Command salvo starts and stops cloud machines that exist only while they work.
package main

import (
	"os"

	"github.com/AC40/salvo/internal/cli"
)

func main() { os.Exit(cli.Main()) }
