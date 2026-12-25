// Package skill holds the agent skill that teaches coding agents to use Salvo.
package skill

import _ "embed"

// Markdown is the content of SKILL.md.
//
//go:embed SKILL.md
var Markdown []byte

// Machine is the skill for coding agents that run on a Salvo machine. Salvo
// puts it on the machine's volume when it installs the tools.
//
//go:embed MACHINE.md
var Machine []byte
