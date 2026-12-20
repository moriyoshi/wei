//go:build linux

package journal

// What the tests of package journal_test need of the runner's insides.
var ChildEnv = childEnv

func ProgramOf(r *ExecRunner) string { return r.program() }
