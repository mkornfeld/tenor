//go:build !unix

package server

// wireLeanChecker does nothing: the research toolchain image is Linux-only, so
// there is no Lean to run and submit_lean_proof reports the checker as missing.
func wireLeanChecker(p ExecPrivilege) {}
