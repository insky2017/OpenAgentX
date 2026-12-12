// Package router contains the built-in role for the stateless routing model.
package router

import _ "embed"

//go:embed ROLE.md
var instructions string

func Instructions() string { return instructions }
