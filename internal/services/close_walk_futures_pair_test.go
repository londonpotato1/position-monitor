package services

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/internal/services/close_walk"

	"github.com/rs/zerolog"
)

func newFuturesPairTestService(fw *fakeCloseWalkProvider, enabled bool, longBook, shortBook *exchange.Orderbook) (*CloseService, *gradualFakeOverseas, *gradualFakeOverseas) {
	logger := zerolog.Nop()
	em := NewExchangeManager(logger)
	longEx := &gradualFakeOverseas{
		futOrderbook: longBook,
		position:     &exchange.Position{Symbol: "BTCUSDT", Side: "long", Size: 2},
	}
	shortEx := &gradualFakeOverseas{
		futOrderbook: shortBook,
		position:     &exchange.Position{Symbol: "BTCUSDT", Side: "short", Size: 2},
	}
	em.overseasExchanges["longex"] = longEx
	em.overseasExchanges["shortex"] = shortEx
	cs := NewCloseService(em, logger)
	cfg := DefaultCloseWalkConfig()
	cfg.Enabled = enabled
	cfg.ImmediateSlippageCapPct = 0.5
	cfg.StaleThresholdMs = 2000
	var calc func(close_walk.CloseWalkParams) (*close_walk.CloseWalkResult, error)
	var apply func(float64, float64) float64
	if fw != nil {
		calc = fw.calc
		apply = fw.applyAbsorption
	}
	cs.SetCloseWalkProvider(calc, apply, cfg)
	return cs, longEx, shortEx
}

func futuresPairBook(symbol string, bidPx, bidQty, askPx, askQty float64) *exchange.Orderbook {
	return &exchange.Orderbook{Symbol: symbol, UpdatedAt: time.Now(),
		Bids: []exchange.OrderbookEntry{{Price: bidPx, Quantity: bidQty}},
		Asks: []exchange.OrderbookEntry{{Price: askPx, Quantity: askQty}},
	}
}

func runFuturesPairTestClose(cs *CloseService, targetQty float64) {
	cs.runGradualFuturesPairClose(context.Background(), gradualFuturesPairParams{
		longExName: "longex", shortExName: "shortex", coin: "BTC", futuresCoin: "BTC",
		factor: 1, targetQty: targetQty, targetSpotQty: targetQty,
		absorptionRate: gradualAbsorptionRate, orderInterval: time.Millisecond,
		maxSlippagePct: gradualMaxSlippagePct, maxSpreadPct: gradualMaxSpreadPct,
		logKey:   "test-futures-pair",
		longPos:  &exchange.Position{Symbol: "BTCUSDT", Side: "long", Size: 2},
		shortPos: &exchange.Position{Symbol: "BTCUSDT", Side: "short", Size: 2},
	})
}

func TestFuturesPair_Walk_NormalChunk(t *testing.T) {
	longBook := futuresPairBook("BTCUSDT", 100.5, 2, 100.6, 2)
	shortBook := futuresPairBook("BTCUSDT", 100.0, 2, 100.0, 2)
	fw := &fakeCloseWalkProvider{result: &close_walk.CloseWalkResult{Qty: 0.25, AvgKrPrice: 100.5, AvgFrPrice: 100.0, AvgSlippagePct: 0, Levels: 1}}
	cs, longEx, shortEx := newFuturesPairTestService(fw, true, longBook, shortBook)

	runFuturesPairTestClose(cs, 0.25)

	if fw.called == 0 {
		t.Fatal("futures-pair gradual에서 walk가 호출되지 않음")
	}
	if fw.params.Fx != 1.0 || fw.params.CloseSide != "sell" || fw.params.Mode != close_walk.ModeImmediate {
		t.Fatalf("walk params mismatch: fx=%.1f side=%s mode=%v", fw.params.Fx, fw.params.CloseSide, fw.params.Mode)
	}
	if fw.params.KrBook != longBook || fw.params.FrBook != shortBook {
		t.Fatal("walk book 매핑 오류: KrBook=long, FrBook=short 여야 함")
	}
	if len(longEx.futOrders) != 1 || len(shortEx.futOrders) != 1 {
		t.Fatalf("orders long=%d short=%d, want 1/1", len(longEx.futOrders), len(shortEx.futOrders))
	}
	if longEx.futOrders[0].Side != "sell" || shortEx.futOrders[0].Side != "buy" {
		t.Fatalf("청산 방향 오류: long=%s short=%s", longEx.futOrders[0].Side, shortEx.futOrders[0].Side)
	}
	if math.Abs(longEx.futOrders[0].Amount-0.25) > 1e-9 || math.Abs(shortEx.futOrders[0].Amount-0.25) > 1e-9 {
		t.Fatalf("chunk mismatch: long=%.8f short=%.8f", longEx.futOrders[0].Amount, shortEx.futOrders[0].Amount)
	}
}

func TestFuturesPair_Walk_NegativeBasis(t *testing.T) {
	longBook := futuresPairBook("BTCUSDT", 99.5, 0.4, 99.6, 0.4)
	shortBook := futuresPairBook("BTCUSDT", 100.0, 0.4, 100.0, 0.4)
	cs, longEx, shortEx := newFuturesPairTestService(nil, true, longBook, shortBook)

	runFuturesPairTestClose(cs, 0.4)

	if len(longEx.futOrders) != 1 || len(shortEx.futOrders) != 1 {
		t.Fatalf("negative basis immediate walk orders long=%d short=%d, want 1/1", len(longEx.futOrders), len(shortEx.futOrders))
	}
	if math.Abs(longEx.futOrders[0].Amount-0.4) > 1e-9 || math.Abs(shortEx.futOrders[0].Amount-0.4) > 1e-9 {
		t.Fatalf("negative basis chunk mismatch: long=%.8f short=%.8f", longEx.futOrders[0].Amount, shortEx.futOrders[0].Amount)
	}
}

func TestFuturesPair_Walk_QtyZero_Skip(t *testing.T) {
	fw := &fakeCloseWalkProvider{result: &close_walk.CloseWalkResult{Qty: 0, RejectReason: "cap"}}
	longBook := futuresPairBook("BTCUSDT", 100.5, 2, 100.6, 2)
	shortBook := futuresPairBook("BTCUSDT", 100.0, 2, 100.0, 2)
	cs, _, _ := newFuturesPairTestService(fw, true, longBook, shortBook)

	walk, err := cs.calcCloseWalk(close_walk.CloseWalkParams{
		KrBook: longBook, FrBook: shortBook, Remaining: 0.4, Fx: 1.0,
		CloseSide: "sell", Mode: close_walk.ModeImmediate, SlippageCapPct: cs.closeWalkConfig.ImmediateSlippageCapPct,
	})

	if err != nil || walk == nil || walk.Qty != 0 || walk.RejectReason != "cap" {
		t.Fatalf("qty zero walk mismatch: walk=%+v err=%v", walk, err)
	}
}

func TestFuturesPair_PartialFail_BlocksNext(t *testing.T) {
	longBook := futuresPairBook("BTCUSDT", 100.5, 2, 100.6, 2)
	shortBook := futuresPairBook("BTCUSDT", 100.0, 2, 100.0, 2)
	fw := &fakeCloseWalkProvider{result: &close_walk.CloseWalkResult{Qty: 0.25, AvgKrPrice: 100.5, AvgFrPrice: 100.0, AvgSlippagePct: 0, Levels: 1}}
	cs, longEx, shortEx := newFuturesPairTestService(fw, true, longBook, shortBook)
	n := &recordingNotifier{}
	cs.notifier = n
	shortEx.failFutures = true

	runFuturesPairTestClose(cs, 0.4)

	if !cs.partialFillBlocked.Load() {
		t.Fatal("short fail partial 체결 후 partialFillBlocked=false")
	}
	// QA-3 A3: 한쪽만 체결 시 rollback 시도가 추가됨. long leg 은 청산(sell) 1번 + rollback(buy) 1번 = 2회.
	// short leg 은 실패 1번. 후속 chunk 는 차단되어 한 라운드만.
	if len(longEx.futOrders) != 2 || len(shortEx.futOrders) != 1 {
		t.Fatalf("partial fail should attempt one chunk + rollback: long=%d (sell+rollback) short=%d (failed)",
			len(longEx.futOrders), len(shortEx.futOrders))
	}
	if longEx.futOrders[0].Side != "sell" || longEx.futOrders[1].Side != "buy" {
		t.Fatalf("rollback direction wrong: long[0]=%s long[1]=%s, expected sell+buy",
			longEx.futOrders[0].Side, longEx.futOrders[1].Side)
	}
	if !strings.Contains(strings.Join(n.messages, " "), "후속 chunk 차단") {
		t.Fatalf("critical notifier mismatch: %+v", n.messages)
	}
}

func TestFuturesPair_BothFail_NoBlock(t *testing.T) {
	longBook := futuresPairBook("BTCUSDT", 100.5, 2, 100.6, 2)
	shortBook := futuresPairBook("BTCUSDT", 100.0, 2, 100.0, 2)
	fw := &fakeCloseWalkProvider{result: &close_walk.CloseWalkResult{Qty: 0.25, AvgKrPrice: 100.5, AvgFrPrice: 100.0, AvgSlippagePct: 0, Levels: 1}}
	cs, longEx, shortEx := newFuturesPairTestService(fw, true, longBook, shortBook)
	longEx.failFutures = true
	shortEx.failFutures = true

	runFuturesPairTestClose(cs, 0.4)

	if cs.partialFillBlocked.Load() {
		t.Fatal("both fail에서 partialFillBlocked=true")
	}
	if len(longEx.futOrders) != 1 || len(shortEx.futOrders) != 1 {
		t.Fatalf("both fail should attempt one chunk: long=%d short=%d", len(longEx.futOrders), len(shortEx.futOrders))
	}
}

// AC-4: 선선분할 — 롱/숏 어느 leg 든 unknown 이면 rollback 0, block 없음, 중단, 알림 1건.
// OD-5: 최종 합계는 확인 체결된 leg 만 (unknown leg 0).
func TestFuturesPair_UnknownLeg_NoRollbackNoBlock(t *testing.T) {
	for _, longUnknown := range []bool{true, false} {
		name, exName, totalsLine := "short unknown", "shortex", "롱청산: 0.2500, 숏청산: 0.0000"
		if longUnknown {
			name, exName, totalsLine = "long unknown", "longex", "롱청산: 0.0000, 숏청산: 0.2500"
		}
		t.Run(name, func(t *testing.T) {
			longBook := futuresPairBook("BTCUSDT", 100.5, 2, 100.6, 2)
			shortBook := futuresPairBook("BTCUSDT", 100.0, 2, 100.0, 2)
			fw := &fakeCloseWalkProvider{result: &close_walk.CloseWalkResult{Qty: 0.25, AvgKrPrice: 100.5, AvgFrPrice: 100.0, AvgSlippagePct: 0, Levels: 1}}
			cs, longEx, shortEx := newFuturesPairTestService(fw, true, longBook, shortBook)
			n := &recordingNotifier{}
			cs.notifier = n
			var logs []string
			cs.SetEventCallback(func(eventType string, data interface{}) {
				if ev, ok := data.(GradualLogEvent); ok {
					logs = append(logs, ev.Message)
				}
			})
			longEx.unknownFutures = longUnknown
			shortEx.unknownFutures = !longUnknown

			runFuturesPairTestClose(cs, 0.4)

			if len(longEx.futOrders) != 1 || len(shortEx.futOrders) != 1 {
				t.Fatalf("orders long=%d short=%d, want 1/1 (rollback 0, 다음 chunk 0)", len(longEx.futOrders), len(shortEx.futOrders))
			}
			if cs.partialFillBlocked.Load() {
				t.Fatal("unknown 에 partialFillBlocked=true (D1: lock 없음)")
			}
			assertSingleUnknownAlert(t, n.messages, exName, "BTC", "fut-unk-1")
			if !strings.Contains(strings.Join(logs, "\n"), totalsLine) {
				t.Fatalf("logs=%q, want confirmed-leg totals %q", logs, totalsLine)
			}
		})
	}
}
