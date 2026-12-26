package main

import (
	"testing"
	"time"
)

func TestStopPTRReturnsOnceTheEngineStops(t *testing.T) {
	calls := 0
	if !stopPTR(func() { calls++ }, 5*time.Second) {
		t.Error("stopPTR reported a timeout for an engine that stopped at once")
	}
	if calls != 1 {
		t.Errorf("disable ran %d times, want 1", calls)
	}
}

func TestStopPTRGivesUpPastTheTimeout(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	if stopPTR(func() { <-release }, 50*time.Millisecond) {
		t.Error("stopPTR reported a stop while the engine was still held")
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Errorf("stopPTR waited %s for a 50ms bound", waited)
	}
}
