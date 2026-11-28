package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/internal/services/close_walk"

	"github.com/rs/zerolog"
)

type gradualFakeOverseas struct {
	spotBalances  map[string]*exchange.Balance
	spotOrderbook *exchange.Orderbook
	futOrderbook  *exchange.Orderbook
	position      *exchange.Position
	spotOrders    []*exchange.OrderRequest
	futOrders     []*exchange.OrderRequest
	failSpot      bool
	failFutures   bool
	// unknown* 면 결과 확인 불가 (exchange.ErrOrderOutcomeUnknown) — orderId 는 결과에만 둔다.
	unknownSpot    bool
	unknownFutures bool
}

func (f *gradualFakeOverseas) Connect(ctx context.Context) error { return nil }
func (f *gradualFakeOverseas) IsConnected() bool                 { return true }
func (f *gradualFakeOverseas) GetSpotTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	return &exchange.Ticker{Symbol: symbol, Price: 70000, Bid: 69990, Ask: 70010}, nil
}
func (f *gradualFakeOverseas) GetSpotOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	return f.spotOrderbook, nil
}
func (f *gradualFakeOverseas) GetFuturesTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	return &exchange.Ticker{Symbol: symbol, Price: 70000, Bid: 69990, Ask: 70010}, nil
}
func (f *gradualFakeOverseas) GetFuturesOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	return f.futOrderbook, nil
}
func (f *gradualFakeOverseas) GetSpotBalance(ctx context.Context, currency string) (*exchange.Balance, error) {
	return f.spotBalances[currency], nil
}
func (f *gradualFakeOverseas) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	return f.spotBalances, nil
}
func (f *gradualFakeOverseas) GetFuturesBalance(ctx context.Context) (*exchange.Balance, error) {
	return &exchange.Balance{Currency: "USDT", Free: 1000, Total: 1000}, nil
}
func (f *gradualFakeOverseas) PlaceSpotOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	f.spotOrders = append(f.spotOrders, req)
	if f.unknownSpot {
		return &exchange.OrderResult{OrderID: "spot-unk-1"}, fmt.Errorf("not final after poll bound: %w", exchange.ErrOrderOutcomeUnknown)
	}
	if f.failSpot {
		return &exchange.OrderResult{Success: false, Message: "spot failed"}, errors.New("spot failed")
	}
	return &exchange.OrderResult{Success: true, OrderID: "spot-1", Filled: req.Amount}, nil
}
func (f *gradualFakeOverseas) PlaceFuturesOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	f.futOrders = append(f.futOrders, req)
	if f.unknownFutures {
		return &exchange.OrderResult{OrderID: "fut-unk-1"}, fmt.Errorf("not final after poll bound: %w", exchange.ErrOrderOutcomeUnknown)
	}
	if f.failFutures {
		return &exchange.OrderResult{Success: false, Message: "futures failed"}, errors.New("futures failed")
	}
	return &exchange.OrderResult{Success: true, OrderID: "fut-1", Filled: req.Amount}, nil
}
func (f *gradualFakeOverseas) GetPosition(ctx context.Context, symbol string) (*exchange.Position, error) {
	return f.position, nil
}
func (f *gradualFakeOverseas) GetAllPositions(ctx context.Context) ([]*exchange.Position, error) {
	return []*exchange.Position{f.position}, nil
}
func (f *gradualFakeOverseas) ClosePosition(symbol string, side exchange.PositionSide) error {
	return nil
}
func (f *gradualFakeOverseas) IsUnifiedAccount() bool { return false }

type recordingNotifier struct{ messages []string }

func (r *recordingNotifier) SendAsync(message string) { r.messages = append(r.messages, message) }

func newGradualTestService(fw *fakeCloseWalkProvider, enabled bool, krBook, frBook *exchange.Orderbook) (*CloseService, *fakeDomesticExchange, *gradualFakeOverseas) {
	logger := zerolog.Nop()
	em := NewExchangeManager(logger)
	dom := &fakeDomesticExchange{
		balance:    &exchange.Balance{Currency: "BTC", Free: 2, Total: 2},
		orderbook:  krBook,
		ticker:     &exchange.Ticker{Symbol: "BTC", Price: 100_000_000, Bid: 100_000_000},
		usdtTicker: &exchange.Ticker{Symbol: "USDT", Price: 1400, Bid: 1400},
	}
	ovs := &gradualFakeOverseas{
		spotBalances:  map[string]*exchange.Balance{"BTC": {Currency: "BTC", Total: 2, Free: 2}},
		spotOrderbook: krBook,
		futOrderbook:  frBook,
		position:      &exchange.Position{Symbol: "BTCUSDT", Side: "short", Size: 2},
	}
	em.domesticExchanges["upbit"] = dom
	em.overseasExchanges["binance"] = ovs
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
	return cs, dom, ovs
}

func TestGradualHedge_Walk_NormalChunk(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: walkResult(0.25)}
	cs, dom, ovs := newGradualTestService(fw, true, kr, fr)

	cs.runGradualHedgeClose(context.Background(), gradualHedgeParams{
		spotExName: "upbit", futuresExName: "binance", coin: "BTC", futuresCoin: "BTC",
		factor: 1, isDomesticSpot: true, targetSpotQty: 0.25, futuresOppSide: "buy",
		absorptionRate: gradualAbsorptionRate, orderInterval: time.Millisecond,
		maxSlippagePct: gradualMaxSlippagePct, maxSpreadPct: gradualMaxSpreadPct,
		logKey: "test-gradual-hedge", ovsPos: ovs.position,
	})

	if fw.called == 0 {
		t.Fatal("gradual hedge에서 walk가 호출되지 않음")
	}
	if len(dom.orders) != 1 || math.Abs(dom.orders[0].Amount-0.25) > 1e-9 {
		t.Fatalf("domestic chunk=%.8f orders=%d, want 0.25/1", dom.orders[0].Amount, len(dom.orders))
	}
	if len(ovs.futOrders) != 1 || math.Abs(ovs.futOrders[0].Amount-0.25) > 1e-9 {
		t.Fatalf("futures chunk mismatch: %+v", ovs.futOrders)
	}
}

func TestGradualHedge_Walk_QtyZero_Skip(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: &close_walk.CloseWalkResult{Qty: 0, RejectReason: "cap"}}
	cs, _, _ := newGradualTestService(fw, true, kr, fr)

	qty, ok := cs.gradualWalkChunk(kr, fr, 1, 1400, "buy", func(string) {}, "헷지분할")
	if !ok || qty != 0 {
		t.Fatalf("qty0 walk result qty=%.8f ok=%v, want 0/true", qty, ok)
	}
}

func TestGradualHedge_PartialFail_BlocksNext(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: walkResult(0.4)}
	cs, _, ovs := newGradualTestService(fw, true, kr, fr)
	n := &recordingNotifier{}
	cs.notifier = n
	ovs.failFutures = true

	cs.runGradualHedgeClose(context.Background(), gradualHedgeParams{
		spotExName: "binance", futuresExName: "binance", coin: "BTC", futuresCoin: "BTC",
		factor: 1, isDomesticSpot: false, targetSpotQty: 1, futuresOppSide: "buy",
		absorptionRate: gradualAbsorptionRate, orderInterval: time.Millisecond,
		maxSlippagePct: gradualMaxSlippagePct, maxSpreadPct: gradualMaxSpreadPct,
		logKey: "test-partial", ovsPos: ovs.position,
	})

	if !cs.partialFillBlocked.Load() {
		t.Fatal("partial failure 후 partialFillBlocked=false")
	}
	// QA-3 A3: spot 체결 + fut 실패 시 spot rollback(buy) 추가 발주. spot=sell+buy=2, fut=실패 1.
	if len(ovs.spotOrders) != 2 || len(ovs.futOrders) != 1 {
		t.Fatalf("partial fail should attempt chunk + rollback: spot=%d (sell+rollback) fut=%d (failed)",
			len(ovs.spotOrders), len(ovs.futOrders))
	}
	if ovs.spotOrders[0].Side != "sell" || ovs.spotOrders[1].Side != "buy" {
		t.Fatalf("rollback direction wrong: spot[0]=%s spot[1]=%s, expected sell+buy",
			ovs.spotOrders[0].Side, ovs.spotOrders[1].Side)
	}
	if !strings.Contains(strings.Join(n.messages, " "), "후속 chunk 차단") {
		t.Fatalf("critical notifier mismatch: %+v", n.messages)
	}
}

func TestGradualHedge_BothFail_NoBlock(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: walkResult(0.4)}
	cs, _, ovs := newGradualTestService(fw, true, kr, fr)
	ovs.failSpot = true
	ovs.failFutures = true

	cs.runGradualHedgeClose(context.Background(), gradualHedgeParams{
		spotExName: "binance", futuresExName: "binance", coin: "BTC", futuresCoin: "BTC",
		factor: 1, isDomesticSpot: false, targetSpotQty: 1, futuresOppSide: "buy",
		absorptionRate: gradualAbsorptionRate, orderInterval: time.Millisecond,
		maxSlippagePct: gradualMaxSlippagePct, maxSpreadPct: gradualMaxSpreadPct,
		logKey: "test-both-fail", ovsPos: ovs.position,
	})

	if cs.partialFillBlocked.Load() {
		t.Fatal("both fail에서 partialFillBlocked=true")
	}
}

func TestGradualUnmatched_Walk_Integration(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: walkResult(0.3)}
	cs, _, ovs := newGradualTestService(fw, true, kr, fr)

	cs.runGradualUnmatchedClose(context.Background(), gradualUnmatchedParams{
		exchangeName: "binance", marketType: "futures", coin: "BTC", oppositeSide: "buy",
		targetQty: 0.3, positionQty: 1, absorptionRate: gradualAbsorptionRate,
		orderInterval: time.Millisecond, maxSlippagePct: gradualMaxSlippagePct,
		maxSpreadPct: gradualMaxSpreadPct, logKey: "test-unmatched",
	})

	if fw.called == 0 {
		t.Fatal("gradual unmatched에서 walk가 호출되지 않음")
	}
	if len(ovs.futOrders) != 1 || math.Abs(ovs.futOrders[0].Amount-0.3) > 1e-9 {
		t.Fatalf("unmatched futures chunk mismatch: %+v", ovs.futOrders)
	}
}

func TestGradualHedge_PartialFillBlocked_RejectsEntry(t *testing.T) {
	kr, fr := freshOrderbooks()
	cs, _, _ := newGradualTestService(&fakeCloseWalkProvider{result: walkResult(0.3)}, true, kr, fr)
	cs.partialFillBlocked.Store(true)

	_, err := cs.GradualCloseHedgedPair(context.Background(), "upbit_binance_BTC", 0.5, false, 0)
	if err == nil || !strings.Contains(err.Error(), "partialFillBlocked") {
		t.Fatalf("blocked entry err=%v, want partialFillBlocked", err)
	}
}

// assertSingleUnknownAlert AC-4 C7: 알림은 unknown leg 당 1건, [MANUAL] + 거래소/심볼/orderId. 다른 알림 (block/rollback) 없음.
func assertSingleUnknownAlert(t *testing.T, msgs []string, exName, symbol, orderID string) {
	t.Helper()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "[MANUAL]") || !strings.Contains(msgs[0], exName) ||
		!strings.Contains(msgs[0], symbol) || !strings.Contains(msgs[0], orderID) {
		t.Fatalf("alerts=%q, want exactly 1 [MANUAL] alert with %s/%s/%s", msgs, exName, symbol, orderID)
	}
}

// AC-4: 분할 헷지 국내 스텝 — 선물 결과 unknown 이면 국내 buy-back 없음, 다음 chunk 없음, lock 없음, 알림 1건.
func TestGradualHedge_Domestic_FuturesUnknown_NoRollbackNoBlock(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: walkResult(0.4)}
	cs, dom, ovs := newGradualTestService(fw, true, kr, fr)
	n := &recordingNotifier{}
	cs.notifier = n
	ovs.unknownFutures = true

	cs.runGradualHedgeClose(context.Background(), gradualHedgeParams{
		spotExName: "upbit", futuresExName: "binance", coin: "BTC", futuresCoin: "BTC",
		factor: 1, isDomesticSpot: true, targetSpotQty: 1, futuresOppSide: "buy",
		absorptionRate: gradualAbsorptionRate, orderInterval: time.Millisecond,
		maxSlippagePct: gradualMaxSlippagePct, maxSpreadPct: gradualMaxSpreadPct,
		logKey: "test-dom-unknown", ovsPos: ovs.position,
	})

	if len(dom.orders) != 1 || len(ovs.futOrders) != 1 {
		t.Fatalf("orders domestic=%d fut=%d, want 1/1 (buy-back 0, 다음 chunk 0)", len(dom.orders), len(ovs.futOrders))
	}
	if cs.partialFillBlocked.Load() {
		t.Fatal("unknown 에 partialFillBlocked=true (D1: lock 없음)")
	}
	assertSingleUnknownAlert(t, n.messages, "binance", "BTC", "fut-unk-1")
}

// OD-3: 분할 헷지 국내 스텝 — 선물 확인된 실패 (unknown 아님) 는 기존대로 국내 rollback 매수 + block.
func TestGradualHedge_Domestic_FuturesFail_RollbackAndBlock(t *testing.T) {
	kr, fr := freshOrderbooks()
	cs, dom, ovs := newGradualTestService(&fakeCloseWalkProvider{result: walkResult(0.4)}, true, kr, fr)
	n := &recordingNotifier{}
	cs.notifier = n
	ovs.failFutures = true

	cs.runGradualHedgeClose(context.Background(), gradualHedgeParams{
		spotExName: "upbit", futuresExName: "binance", coin: "BTC", futuresCoin: "BTC",
		factor: 1, isDomesticSpot: true, targetSpotQty: 1, futuresOppSide: "buy",
		absorptionRate: gradualAbsorptionRate, orderInterval: time.Millisecond,
		maxSlippagePct: gradualMaxSlippagePct, maxSpreadPct: gradualMaxSpreadPct,
		logKey: "test-dom-fail", ovsPos: ovs.position,
	})

	if len(dom.orders) != 2 || dom.orders[0].Side != "sell" || dom.orders[1].Side != "buy" {
		t.Fatalf("domestic orders=%d, want sell + rollback buy", len(dom.orders))
	}
	if !cs.partialFillBlocked.Load() {
		t.Fatal("확인된 단방향에 partialFillBlocked=false (OD-3: block 필요)")
	}
	if strings.Contains(strings.Join(n.messages, " "), "결과 확인 불가") {
		t.Fatalf("확인된 실패에 unknown 알림 발송: %q", n.messages)
	}
}

// AC-4 / OD-5: 분할 헷지 해외 스텝 — 어느 leg 든 unknown 이면 rollback 0, block 없음, 중단, unknown leg 수량 미합산.
func TestGradualHedge_Overseas_UnknownLeg_NoRollbackNoBlock(t *testing.T) {
	cases := []struct {
		name        string
		spotUnknown bool
		orderID     string
		totalsLine  string
	}{
		{"spot unknown", true, "spot-unk-1", "현물 체결: 0.0000, 선물 체결: 0.4000"},
		{"futures unknown", false, "fut-unk-1", "현물 체결: 0.4000, 선물 체결: 0.0000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kr, fr := freshOrderbooks()
			fw := &fakeCloseWalkProvider{result: walkResult(0.4)}
			cs, _, ovs := newGradualTestService(fw, true, kr, fr)
			n := &recordingNotifier{}
			cs.notifier = n
			var logs []string
			cs.SetEventCallback(func(eventType string, data interface{}) {
				if ev, ok := data.(GradualLogEvent); ok {
					logs = append(logs, ev.Message)
				}
			})
			ovs.unknownSpot = tc.spotUnknown
			ovs.unknownFutures = !tc.spotUnknown

			cs.runGradualHedgeClose(context.Background(), gradualHedgeParams{
				spotExName: "binance", futuresExName: "binance", coin: "BTC", futuresCoin: "BTC",
				factor: 1, isDomesticSpot: false, targetSpotQty: 1, futuresOppSide: "buy",
				absorptionRate: gradualAbsorptionRate, orderInterval: time.Millisecond,
				maxSlippagePct: gradualMaxSlippagePct, maxSpreadPct: gradualMaxSpreadPct,
				logKey: "test-ovs-unknown", ovsPos: ovs.position,
			})

			if len(ovs.spotOrders) != 1 || len(ovs.futOrders) != 1 {
				t.Fatalf("orders spot=%d fut=%d, want 1/1 (rollback 0, 다음 chunk 0)", len(ovs.spotOrders), len(ovs.futOrders))
			}
			if cs.partialFillBlocked.Load() {
				t.Fatal("unknown 에 partialFillBlocked=true (D1: lock 없음)")
			}
			assertSingleUnknownAlert(t, n.messages, "binance", "BTC", tc.orderID)
			if !strings.Contains(strings.Join(logs, "\n"), tc.totalsLine) {
				t.Fatalf("totals line %q not found (unknown leg 미합산): %v", tc.totalsLine, logs)
			}
		})
	}
}

// AC-4: 분할 unmatched (spot/futures) — unknown 이면 알림 1건 (식별자 포함), 추가 chunk 없음.
func TestGradualUnmatched_Unknown_AlertsOnceAndStops(t *testing.T) {
	for _, marketType := range []string{"spot", "futures"} {
		t.Run(marketType, func(t *testing.T) {
			kr, fr := freshOrderbooks()
			fw := &fakeCloseWalkProvider{result: walkResult(0.3)}
			cs, _, ovs := newGradualTestService(fw, true, kr, fr)
			n := &recordingNotifier{}
			cs.notifier = n
			oppositeSide, orderID := "buy", "fut-unk-1"
			if marketType == "spot" {
				oppositeSide, orderID = "sell", "spot-unk-1"
				ovs.unknownSpot = true
			} else {
				ovs.unknownFutures = true
			}

			cs.runGradualUnmatchedClose(context.Background(), gradualUnmatchedParams{
				exchangeName: "binance", marketType: marketType, coin: "BTC", oppositeSide: oppositeSide,
				targetQty: 1, positionQty: 1, absorptionRate: gradualAbsorptionRate,
				orderInterval: time.Millisecond, maxSlippagePct: gradualMaxSlippagePct,
				maxSpreadPct: gradualMaxSpreadPct, logKey: "test-unmatched-unknown",
			})

			if orders := len(ovs.spotOrders) + len(ovs.futOrders); orders != 1 {
				t.Fatalf("orders=%d, want 1 (추가 chunk 0)", orders)
			}
			if cs.partialFillBlocked.Load() {
				t.Fatal("unknown 에 partialFillBlocked=true (D1: lock 없음)")
			}
			assertSingleUnknownAlert(t, n.messages, "binance", "BTC", orderID)
		})
	}
}

// AC-4: closeUnmatchedFutures — unknown 이면 알림 1건, 반환 에러는 errors.Is 판정 가능 + orderId 포함.
func TestCloseUnmatchedFutures_Unknown_AlertsAndKeepsOrderID(t *testing.T) {
	kr, fr := freshOrderbooks()
	cs, _, ovs := newGradualTestService(nil, false, kr, fr)
	n := &recordingNotifier{}
	cs.notifier = n
	ovs.unknownFutures = true

	_, err := cs.closeUnmatchedFutures(context.Background(), "binance", "BTCUSDT", "short")

	if !errors.Is(err, exchange.ErrOrderOutcomeUnknown) || !strings.Contains(err.Error(), "fut-unk-1") {
		t.Fatalf("err=%v, want errors.Is ErrOrderOutcomeUnknown + orderId fut-unk-1", err)
	}
	if len(ovs.futOrders) != 1 {
		t.Fatalf("futures orders=%d, want 1", len(ovs.futOrders))
	}
	assertSingleUnknownAlert(t, n.messages, "binance", "BTC", "fut-unk-1")
}
