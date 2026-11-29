//go:build !windows

package main

import (
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

// Console version for non-Windows systems, used for testing the core.
func main() {
	dir := AppDir()
	_ = os.MkdirAll(dir, 0o755)
	log := NewLogger(filepath.Join(dir, "recorder.log"))
	e := NewEngine(filepath.Join(dir, "config.json"), log)
	e.Start()
	log.Printf("Arena Recorder running (console mode). Ctrl+C to quit.")
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	e.Shutdown()
}
