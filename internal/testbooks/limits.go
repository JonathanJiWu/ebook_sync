package testbooks

import (
	"runtime"
	"runtime/debug"
	"testing"
	"time"
)

// Within runs f and fails the test if it does not finish in the given time.
func Within(t testing.TB, limit time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("still working after %v", limit)
	}
}

// PeakMB runs f and returns by how many megabytes the memory in use grew
// meanwhile, at most.
func PeakMB(f func()) int {
	defer debug.SetGCPercent(debug.SetGCPercent(10))
	runtime.GC()
	used := func() uint64 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := used()
	top := before
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
				top = max(top, used())
			}
		}
	}()
	f()
	close(stop)
	<-stopped
	return int(max(top, used())-before) >> 20
}
