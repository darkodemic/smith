//go:build !unix

package client_test

// setTestUmask has nothing to set where there is no umask.
func setTestUmask() {}
