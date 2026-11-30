//go:build !windows

package main

// Elsewhere (tests, the console build) secrets are stored as they are, in a
// file only this user can read.

func protectSecret(plain []byte) ([]byte, error) { return append([]byte(nil), plain...), nil }

func unprotectSecret(enc []byte) ([]byte, error) { return append([]byte(nil), enc...), nil }
