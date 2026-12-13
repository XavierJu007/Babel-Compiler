package main

import (
	"github.com/XavierJu007/Babel-Compiler/internal/verification"
)

// All quoted-literal and JSON container guards live in internal/verification.
func jsonContainerSpans(s string) [][2]int      { return verification.JSONContainerSpans(s) }
func protectedQuotedLiterals(s string) []string { return verification.ProtectedQuotedLiterals(s) }
