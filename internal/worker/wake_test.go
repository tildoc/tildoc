package worker

import "testing"

// One notification wakes each loop once; nothing keeps an idle worker busy.
func TestWakeAllWakesEachLoopOnce(t *testing.T) {
	wakes := []chan struct{}{make(chan struct{}, 1), make(chan struct{}, 1)}
	wakeAll(wakes)
	wakeAll(wakes) // a second notification before anyone looked changes nothing
	for i, c := range wakes {
		select {
		case <-c:
		default:
			t.Fatalf("loop %d was not woken", i)
		}
		select {
		case <-c:
			t.Fatalf("loop %d was woken twice", i)
		default:
		}
	}
}
