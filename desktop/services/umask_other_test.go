//go:build !unix

package services

// setTestUmask has nothing to set where there is no umask.
func setTestUmask() {}
