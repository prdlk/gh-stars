// Command gh-stars is a GitHub CLI extension that keeps a local, searchable
// copy of the repositories you starred.
package main

import (
	"os"

	"github.com/prdlk/gh-stars/internal/cli"
)

func main() { os.Exit(cli.Execute()) }
