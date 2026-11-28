package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestConnectWithRetry(t *testing.T) {
	calls := map[string]int{}
	attempts := map[string]func() error{
		"ok": func() error { calls["ok"]++; return nil },
		"flaky": func() error {
			calls["flaky"]++
			if calls["flaky"] < 3 {
				return errors.New("dial tcp: no route to host")
			}
			return nil
		},
		"down": func() error { calls["down"]++; return errors.New("down") },
	}

	failed := connectWithRetry(context.Background(), attempts, 4, 20*time.Millisecond, zerolog.Nop())

	if calls["ok"] != 1 || calls["flaky"] != 3 || calls["down"] != 5 {
		t.Fatalf("calls = %v, want ok=1 flaky=3 down=5", calls)
	}
	if _, ok := failed["down"]; !ok || len(failed) != 1 {
		t.Fatalf("failed = %v, want only down", failed)
	}
}

func TestConnectWithRetryCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	attempts := map[string]func() error{
		"down": func() error { calls++; return errors.New("down") },
	}

	start := time.Now()
	failed := connectWithRetry(ctx, attempts, 12, time.Hour, zerolog.Nop())

	if time.Since(start) > time.Second || calls != 1 {
		t.Fatalf("elapsed=%v calls=%d, want prompt return after 1 call", time.Since(start), calls)
	}
	if _, ok := failed["down"]; !ok {
		t.Fatalf("failed = %v, want down", failed)
	}
}

func TestConnectWithRetryDeadline(t *testing.T) {
	calls := 0
	attempts := map[string]func() error{
		"hang": func() error { calls++; time.Sleep(60 * time.Millisecond); return errors.New("timeout") },
	}

	// 상한 = 5*10ms = 50ms, 첫 시도 이후부터 계산. 접속 1번(60ms)이 상한보다 길어도
	// 재시도 1회는 해야 하고, 그 뒤 마감 → 첫 시도 + 재시도 1회 = 2회.
	failed := connectWithRetry(context.Background(), attempts, 5, 10*time.Millisecond, zerolog.Nop())

	if calls < 2 || calls > 3 {
		t.Fatalf("calls = %d, want 2..3 (one retry after slow first pass, then deadline)", calls)
	}
	if _, ok := failed["hang"]; !ok {
		t.Fatalf("failed = %v, want hang", failed)
	}
}
