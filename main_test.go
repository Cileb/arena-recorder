package main

import (
	"os"
	"testing"
)

// TestMain keeps tests away from the real OBS settings on this machine.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "arenarec-cfg")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	os.Setenv("APPDATA", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
