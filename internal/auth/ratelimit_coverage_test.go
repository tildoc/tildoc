package auth

import (
	"testing"
	"time"
)

func TestLimiterBlocksAtBurst(t *testing.T) {
	l := NewLimiter(3, time.Hour)
	for i := 0; i < 3; i++ {
		if !l.Allowed("ip") {
			t.Fatalf("blocked after %d failures, burst is 3", i)
		}
		l.Fail("ip")
	}
	if l.Allowed("ip") {
		t.Fatal("allowed after 3 failures")
	}
	if !l.Allowed("other") {
		t.Fatal("a failure of one key blocked another")
	}
}

func TestLimiterAnyKeyBlocks(t *testing.T) {
	l := NewLimiter(1, time.Hour)
	l.Fail("login:alice")
	if l.Allowed("ip:1.2.3.4", "login:alice") {
		t.Fatal("blocked login allowed through a fresh ip")
	}
	if l.Allowed("login:alice", "ip:1.2.3.4") {
		t.Fatal("the order of the keys matters")
	}
}

func TestLimiterFailCountsEveryKey(t *testing.T) {
	l := NewLimiter(1, time.Hour)
	l.Fail("a", "b")
	if l.Allowed("a") || l.Allowed("b") {
		t.Fatal("a failure must count for all keys")
	}
}

func TestLimiterSuccessClearsOnlyItsKeys(t *testing.T) {
	l := NewLimiter(1, time.Hour)
	l.Fail("a", "b")
	l.Success("a")
	if !l.Allowed("a") {
		t.Fatal("success did not clear")
	}
	if l.Allowed("b") {
		t.Fatal("success cleared a key it was not given")
	}
}

func TestLimiterWindowSlides(t *testing.T) {
	l := NewLimiter(2, time.Minute)
	now := time.Now()
	l.fails["k"] = []time.Time{now.Add(-2 * time.Minute), now.Add(-10 * time.Second)}
	if !l.Allowed("k") {
		t.Fatal("a failure older than the window still counts")
	}
	l.Fail("k")
	if l.Allowed("k") {
		t.Fatal("two failures inside the window must block")
	}
}

func TestLimiterForgetsStaleKeys(t *testing.T) {
	l := NewLimiter(2, time.Minute)
	old := time.Now().Add(-time.Hour)
	l.fails["stale"] = []time.Time{old}
	l.last = old
	l.Allowed("unrelated")
	if _, ok := l.fails["stale"]; ok {
		t.Fatal("expired keys stay in memory for ever")
	}
}
