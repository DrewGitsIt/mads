package engine

import (
	"sync"
	"testing"
	"time"
)

// waitQueued waits until q holds n tickets (taken and waiting).
func waitQueued(t *testing.T, q *landQueue, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		q.mu.Lock()
		got := len(q.waiters)
		q.mu.Unlock()
		if got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue holds %d tickets, want %d", got, n)
		}
		time.Sleep(time.Millisecond)
	}
}

// landQueue must serialize land attempts in stable FIFO order (spec:
// "Exactly one land attempt at a time; queue order is stable FIFO") — a bare
// sync.Mutex doesn't guarantee arrival order under contention, which is why
// landQueue exists instead of one.
func TestLandQueueFIFO(t *testing.T) {
	var q landQueue
	release0 := q.acquire() // takes the queue first; every other ticket below queues up behind it

	const n = 8
	var mu sync.Mutex
	var order []int
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			release := q.acquire()
			mu.Lock()
			order = append(order, i)
			mu.Unlock()
			release()
		}(i)
		// Arrival order is the order tickets join the queue, so wait until
		// this one has joined before starting the next (ticket 0 plus i+1).
		// A sleep between starts only made that likely: on a loaded runner
		// goroutine 4 enqueued before 3.
		waitQueued(t, &q, i+2)
	}

	release0()
	wg.Wait()

	if len(order) != n {
		t.Fatalf("order: %v, want %d entries", order, n)
	}
	for i, got := range order {
		if got != i {
			t.Fatalf("order: %v, want [0..%d] in order", order, n-1)
		}
	}
}
