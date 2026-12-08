// The guide subcommand prints the instructions for agents: skill/SKILL.md,
// a ready-made agent skill.
package main

import (
	_ "embed"
	"fmt"
	"os"
)

//go:embed skill/SKILL.md
var guide string

func runGuide(args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "usage: cueticule guide")
		return 2
	}
	fmt.Print(guide)
	return 0
}
