package hub

import (
	"context"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/store"
)

// careInterval is how often a hub that serves looks whether another day has
// begun: a computer that sleeps loses hours of a longer wait.
var careInterval = 10 * time.Minute

// startCare looks after the library now and once a day, until ctx ends or
// the function it returns is called. That one waits for the work to end.
func (h *Hub) startCare(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(careInterval)
		defer t.Stop()
		last := ""
		for {
			now := h.L.Now()
			if day := now.Format(time.DateOnly); day != last {
				last = day
				h.care(now)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

// care copies the library's database, and then deletes what is kept for a
// time only.
func (h *Hub) care(now time.Time) {
	if _, err := h.S.Copy(now); err != nil {
		h.Log.Error("the daily copy of the library failed", "err", err)
		h.L.Event("", "", "copy_failed", "%s", store.Why(err))
		h.L.Changed()
	}
	if err := h.L.CleanUp(); err != nil {
		h.Log.Error("deleting what is over failed", "err", err)
	}
	if err := h.S.Sweep(now); err != nil {
		h.Log.Error("clearing half-written files failed", "err", err)
	}
}
