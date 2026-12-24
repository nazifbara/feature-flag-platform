package envbroadcaster

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

func expectWakeup(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for wakeup")
	}
}

func expectNoWakeup(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("got unexpected wakeup")
	case <-time.After(20 * time.Millisecond):
	}
}

// Subscribers for an environment are woken by Notify, while subscribers for
// other environments are untouched.
func TestNotify(t *testing.T) {
	b := New()
	chA1 := make(chan struct{}, 1)
	chA2 := make(chan struct{}, 1)
	chB := make(chan struct{}, 1)

	b.Subscribe("env-a", chA1)
	b.Subscribe("env-a", chA2)
	b.Subscribe("env-b", chB)

	b.Notify("env-a")

	expectWakeup(t, chA1)
	expectWakeup(t, chA2)
	expectNoWakeup(t, chB)

	// Notifying an environment with no subscribers is a no-op.
	b.Notify("env-missing")
}

// NotifyAll wakes every subscriber across all environments without deadlocking.
func TestNotifyAll(t *testing.T) {
	b := New()
	chA := make(chan struct{}, 1)
	chB := make(chan struct{}, 1)

	b.Subscribe("env-a", chA)
	b.Subscribe("env-b", chB)

	done := make(chan struct{})
	go func() {
		b.NotifyAll()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("NotifyAll deadlocked")
	}

	expectWakeup(t, chA)
	expectWakeup(t, chB)
}

// A subscriber whose 1-slot buffer already holds a wakeup must not block
// Notify or NotifyAll—extra wakeups coalesce instead of stalling other callers.
func TestNotifyCoalescesWithoutBlocking(t *testing.T) {
	b := New()
	slow := make(chan struct{}, 1)
	fast := make(chan struct{}, 1)

	b.Subscribe("env-a", slow)
	b.Subscribe("env-a", fast)

	done := make(chan struct{})
	go func() {
		for range 5 {
			b.Notify("env-a")
		}
		b.NotifyAll()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Notify blocked on a full subscriber channel")
	}

	expectWakeup(t, slow)
	expectNoWakeup(t, slow)
	expectWakeup(t, fast)
}

// Unsubscribe stops future wakeups, is safe to call repeatedly, and drops the
// environment entry once its last subscriber leaves so empty maps don't leak.
func TestUnsubscribe(t *testing.T) {
	b := New()
	ch1 := make(chan struct{}, 1)
	ch2 := make(chan struct{}, 1)

	b.Subscribe("env-a", ch1)
	b.Subscribe("env-a", ch2)

	b.Unsubscribe("env-a", ch1)
	b.Notify("env-a")
	expectNoWakeup(t, ch1)
	expectWakeup(t, ch2)

	b.Unsubscribe("env-a", ch2)
	// Removing the last subscriber cleans up the outer map entry.
	if _, exists := b.subscribers["env-a"]; exists {
		t.Error("empty subscriber map for env-a was not removed")
	}

	// Unsubscribing an unknown env or already-removed channel is a no-op.
	b.Unsubscribe("env-a", ch2)
	b.Unsubscribe("env-unknown", ch1)
}

// Concurrent Subscribe, Unsubscribe, Notify, and NotifyAll across multiple
// environments are race-free.
func TestConcurrentAccess(t *testing.T) {
	b := New()
	var wg sync.WaitGroup
	for i := range 10 {
		envID := fmt.Sprintf("env-%d", i)
		wg.Go(func() {
			ch := make(chan struct{}, 1)
			for range 50 {
				b.Subscribe(envID, ch)
				b.Notify(envID)
				b.NotifyAll()
				select {
				case <-ch:
				default:
				}
				b.Unsubscribe(envID, ch)
			}
		})
	}
	wg.Wait()
}

// BenchmarkNotify measures how long Notify takes to fan out a wakeup to N
// subscribers on the same environment (all channels coalescing without
// blocking).
func BenchmarkNotify(b *testing.B) {
	for _, n := range []int{1, 10, 100, 1_000, 10_000} {
		b.Run(fmt.Sprintf("subs=%d", n), func(b *testing.B) {
			eb := New()
			for range n {
				eb.Subscribe("env-a", make(chan struct{}, 1))
			}
			b.ResetTimer()
			for b.Loop() {
				eb.Notify("env-a")
			}
		})
	}
}

// BenchmarkWakeupLatency measures end-to-end latency from calling Notify until
// a waiting subscriber goroutine wakes up from its channel, reporting p50/p95/p99.
func BenchmarkWakeupLatency(b *testing.B) {
	eb := New()
	ch := make(chan struct{}, 1)
	ack := make(chan time.Time, 1)
	done := make(chan struct{})
	eb.Subscribe("env-a", ch)

	go func() {
		for {
			select {
			case <-ch:
				ack <- time.Now()
			case <-done:
				return
			}
		}
	}()
	defer close(done)

	samples := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for b.Loop() {
		start := time.Now()
		eb.Notify("env-a")
		woke := <-ack
		samples = append(samples, woke.Sub(start))
	}
	b.StopTimer()

	if len(samples) > 0 {
		slices.Sort(samples)
		pct := func(p float64) float64 {
			idx := min(int(float64(len(samples))*p), len(samples)-1)
			return float64(samples[idx].Nanoseconds())
		}
		b.ReportMetric(pct(0.50), "p50-ns")
		b.ReportMetric(pct(0.95), "p95-ns")
		b.ReportMetric(pct(0.99), "p99-ns")
	}
}
