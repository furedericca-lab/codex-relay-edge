//go:build !windows

package main

// The enclosing owner-only directory, regular-file checks and 0600 atomic writes are enforced by gateway.store.
func protectEnrollment(b []byte) (string, error)   { return string(b), nil }
func unprotectEnrollment(s string) ([]byte, error) { return []byte(s), nil }
