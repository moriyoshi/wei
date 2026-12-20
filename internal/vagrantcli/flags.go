package vagrantcli

import "fmt"

// usageError is a mistake in the command line that only the command can see
// (the wrong number of arguments, two options that exclude each other): the
// caller prints the command's usage after it.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error { return &usageError{fmt.Sprintf(format, a...)} }
