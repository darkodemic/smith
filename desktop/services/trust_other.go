//go:build !unix

package services

// trustedProgram checks nothing where the file modes of Unix do not apply.
func trustedProgram(string) error { return nil }
