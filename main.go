package main

import (
	"fmt"
	"os"

	"github.com/wiyw/geohunt/cmd"
)

var (
	version = "dev"
	commit  = "none"
)

func main() {
	cmd.SetVersion(version, commit)
	if err := cmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "geohunt:", err)
		os.Exit(1)
	}
}
