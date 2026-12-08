// The guide subcommand prints the instructions for agents: skill/SKILL.md,
// a ready-made agent skill.
package main

import (
	_ "embed"
)

//go:embed skill/SKILL.md
var guide string
