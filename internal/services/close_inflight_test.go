package services

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func newTestCloseService() *CloseService {
	return NewCloseService(nil, zerolog.Nop())
}

func TestAcquireInFlight_FirstAcquire_Success(t *testing.T) {
	cs := newTestCloseService()
	release, err := cs.acquireInFlight("upbit_binance_BTC", "test")
	if err != nil {
		t.Fatalf("first acquire err=%v", err)
	}
	defer release()

	if !cs.IsInFlight("upbit_binance_BTC") {
		t.Fatal("first acquire 후 IsInFlight=false")
	}
}

func TestAcquireInFlight_SecondAcquire_Blocked(t *testing.T) {
	cs := newTestCloseService()
	release, err := cs.acquireInFlight("upbit_binance_BTC", "test")
	if err != nil {
		t.Fatalf("first acquire err=%v", err)
	}
	defer release()

	secondRelease, err := cs.acquireInFlight("upbit_binance_BTC", "test")
	if err == nil {
		secondRelease()
		t.Fatal("second acquire succeeded, want blocked")
	}
	if !strings.Contains(err.Error(), "[BLOCKED] pairID upbit_binance_BTC 청산 진행 중") {
		t.Fatalf("blocked error mismatch: %v", err)
	}
}

func TestAcquireInFlight_ReleaseAllowsReacquire(t *testing.T) {
	cs := newTestCloseService()
	release, err := cs.acquireInFlight("upbit_binance_BTC", "test")
	if err != nil {
		t.Fatalf("first acquire err=%v", err)
	}
	release()

	release, err = cs.acquireInFlight("upbit_binance_BTC", "test")
	if err != nil {
		t.Fatalf("reacquire after release err=%v", err)
	}
	release()
}

func TestAcquireInFlight_Concurrent_OnlyOneSucceeds(t *testing.T) {
	cs := newTestCloseService()
	start := make(chan struct{})
	releaseWinner := make(chan struct{})
	var success atomic.Int32
	var blocked atomic.Int32
	var wg sync.WaitGroup

	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			release, err := cs.acquireInFlight("upbit_binance_BTC", "test")
			if err != nil {
				blocked.Add(1)
				return
			}
			success.Add(1)
			<-releaseWinner
			release()
		}()
	}

	close(start)
	for success.Load()+blocked.Load() < 100 {
		time.Sleep(time.Millisecond)
	}
	close(releaseWinner)
	wg.Wait()

	if success.Load() != 1 {
		t.Fatalf("success=%d, want 1", success.Load())
	}
	if blocked.Load() != 99 {
		t.Fatalf("blocked=%d, want 99", blocked.Load())
	}
}

func TestCloseHedgedPair_DuplicateCall_SecondReturnsBlocked(t *testing.T) {
	cs := newTestCloseService()
	release, err := cs.acquireInFlight("upbit_binance_BTC", "manual_close")
	if err != nil {
		t.Fatalf("setup acquire err=%v", err)
	}
	defer release()

	_, err = cs.CloseHedgedPair(context.Background(), "upbit_binance_BTC", 0, true)
	if err == nil || !strings.Contains(err.Error(), "[BLOCKED] pairID upbit_binance_BTC 청산 진행 중") {
		t.Fatalf("CloseHedgedPair err=%v, want blocked", err)
	}
}

func TestGradualCloseHedgedPair_ReleaseAfterGoroutine(t *testing.T) {
	kr, fr := freshOrderbooks()
	cs, _, _ := newGradualTestService(&fakeCloseWalkProvider{result: walkResult(0.25)}, true, kr, fr)

	_, err := cs.GradualCloseHedgedPair(context.Background(), "upbit_binance_BTC", 0.25, false, 0)
	if err != nil {
		t.Fatalf("GradualCloseHedgedPair err=%v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for cs.IsInFlight("upbit_binance_BTC") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if cs.IsInFlight("upbit_binance_BTC") {
		t.Fatal("gradual goroutine 종료 후에도 in-flight가 해제되지 않음")
	}
}

func TestIsInFlight_StatusVisible(t *testing.T) {
	cs := newTestCloseService()
	if cs.IsInFlight("upbit_binance_BTC") {
		t.Fatal("acquire 전 IsInFlight=true")
	}

	release, err := cs.acquireInFlight("upbit_binance_BTC", "test")
	if err != nil {
		t.Fatalf("acquire err=%v", err)
	}
	if !cs.IsInFlight("upbit_binance_BTC") {
		t.Fatal("acquire 후 IsInFlight=false")
	}
	release()
	if cs.IsInFlight("upbit_binance_BTC") {
		t.Fatal("release 후 IsInFlight=true")
	}
}
