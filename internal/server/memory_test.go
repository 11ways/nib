package server

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestMemoryIsGivenBackOnceForABurstOfCallsAndAgainForLaterOnes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rounds atomic.Int32
		g := &givingBack{after: 15 * time.Second, give: func() { rounds.Add(1) }}
		after := func(d time.Duration, want int32) {
			t.Helper()
			time.Sleep(d)
			synctest.Wait()
			if got := rounds.Load(); got != want {
				t.Errorf("%d rounds, want %d", got, want)
			}
		}
		g.soon()
		after(10*time.Second, 0)
		// A call in between does not put the round off.
		g.soon()
		after(6*time.Second, 1)
		after(time.Hour, 1)
		g.soon()
		after(16*time.Second, 2)
	})
}
