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

type fakeCloseWalkProvider struct {
	result *close_walk.CloseWalkResult
	err    error
	called int
	params close_walk.CloseWalkParams
}

func (f *fakeCloseWalkProvider) calc(p close_walk.CloseWalkParams) (*close_walk.CloseWalkResult, error) {
	f.called++
	f.params = p
	return f.result, f.err
}

func (f *fakeCloseWalkProvider) applyAbsorption(walkQty, rate float64) float64 {
	return walkQty * rate / 100.0
}

type fakeDomesticExchange struct {
	balance       *exchange.Balance
	orderbook     *exchange.Orderbook
	ticker        *exchange.Ticker
	usdtTicker    *exchange.Ticker
	orders        []*exchange.OrderRequest
	statusFilled  float64
	fillDelivered bool
}

func (f *fakeDomesticExchange) Connect(ctx context.Context) error { return nil }
func (f *fakeDomesticExchange) IsConnected() bool                 { return true }
func (f *fakeDomesticExchange) GetTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	if symbol == "USDT" && f.usdtTicker != nil {
		return f.usdtTicker, nil
	}
	return f.ticker, nil
}
func (f *fakeDomesticExchange) GetOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	return f.orderbook, nil
}
func (f *fakeDomesticExchange) GetBalance(ctx context.Context, currency string) (*exchange.Balance, error) {
	return f.balance, nil
}
func (f *fakeDomesticExchange) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	return map[string]*exchange.Balance{"BTC": f.balance}, nil
}
func (f *fakeDomesticExchange) PlaceOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	f.orders = append(f.orders, req)
	filled := req.Amount
	if f.statusFilled > 0 {
		filled = f.statusFilled
	}
	return &exchange.OrderResult{Success: true, OrderID: "dom-1", Filled: filled}, nil
}
func (f *fakeDomesticExchange) CancelOrder(ctx context.Context, orderID, symbol string) error {
	return nil
}
func (f *fakeDomesticExchange) GetOrderStatus(ctx context.Context, orderID, symbol string) (*exchange.OrderResult, error) {
	filled := f.statusFilled
	if filled <= 0 && len(f.orders) > 0 {
		filled = f.orders[len(f.orders)-1].Amount
	}
	return &exchange.OrderResult{Success: true, Status: "filled", Filled: filled}, nil
}
func (f *fakeDomesticExchange) GetAvailableMarkets() []string { return []string{"BTC", "USDT"} }
func (f *fakeDomesticExchange) SubscribeFill(orderID string) <-chan *exchange.FillEvent {
	ch := make(chan *exchange.FillEvent, 1)
	filled := f.statusFilled
	if filled <= 0 && len(f.orders) > 0 {
		filled = f.orders[len(f.orders)-1].Amount
	}
	ch <- &exchange.FillEvent{OrderID: orderID, State: "done", ExecutedVolume: filled}
	return ch
}
func (f *fakeDomesticExchange) UnsubscribeFill(orderID string) {}

type fakeOverseasExchange struct {
	spotBalances  map[string]*exchange.Balance
	spotOrderbook *exchange.Orderbook
	futOrderbook  *exchange.Orderbook
	position      *exchange.Position
	spotOrders    []*exchange.OrderRequest
	futOrders     []*exchange.OrderRequest
}

func (f *fakeOverseasExchange) Connect(ctx context.Context) error { return nil }
func (f *fakeOverseasExchange) IsConnected() bool                 { return true }
func (f *fakeOverseasExchange) GetSpotTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	return &exchange.Ticker{Symbol: symbol, Price: 70000, Bid: 69990, Ask: 70010}, nil
}
func (f *fakeOverseasExchange) GetSpotOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	return f.spotOrderbook, nil
}
func (f *fakeOverseasExchange) GetFuturesTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	return &exchange.Ticker{Symbol: symbol, Price: 70000, Bid: 69990, Ask: 70010}, nil
}
func (f *fakeOverseasExchange) GetFuturesOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	return f.futOrderbook, nil
}
func (f *fakeOverseasExchange) GetSpotBalance(ctx context.Context, currency string) (*exchange.Balance, error) {
	return f.spotBalances[currency], nil
}
func (f *fakeOverseasExchange) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	return f.spotBalances, nil
}
func (f *fakeOverseasExchange) GetFuturesBalance(ctx context.Context) (*exchange.Balance, error) {
	return &exchange.Balance{Currency: "USDT", Free: 1000, Total: 1000}, nil
}
func (f *fakeOverseasExchange) PlaceSpotOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	f.spotOrders = append(f.spotOrders, req)
	return &exchange.OrderResult{Success: true, OrderID: "spot-1", Filled: req.Amount}, nil
}
func (f *fakeOverseasExchange) PlaceFuturesOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	f.futOrders = append(f.futOrders, req)
	return &exchange.OrderResult{Success: true, OrderID: "fut-1", Filled: req.Amount}, nil
}
func (f *fakeOverseasExchange) GetPosition(ctx context.Context, symbol string) (*exchange.Position, error) {
	return f.position, nil
}
func (f *fakeOverseasExchange) GetAllPositions(ctx context.Context) ([]*exchange.Position, error) {
	return []*exchange.Position{f.position}, nil
}
func (f *fakeOverseasExchange) ClosePosition(symbol string, side exchange.PositionSide) error {
	return nil
}
func (f *fakeOverseasExchange) IsUnifiedAccount() bool { return false }

func newWalkTestService(fw *fakeCloseWalkProvider, enabled bool, krBook, frBook *exchange.Orderbook) (*CloseService, *fakeDomesticExchange, *fakeOverseasExchange) {
	logger := zerolog.Nop()
	em := NewExchangeManager(logger)
	dom := &fakeDomesticExchange{
		balance:    &exchange.Balance{Currency: "BTC", Free: 2, Total: 2},
		orderbook:  krBook,
		ticker:     &exchange.Ticker{Symbol: "BTC", Price: 100_000_000, Bid: 100_000_000},
		usdtTicker: &exchange.Ticker{Symbol: "USDT", Price: 1400, Bid: 1400},
	}
	ovs := &fakeOverseasExchange{
		spotBalances:  map[string]*exchange.Balance{"BTC": &exchange.Balance{Currency: "BTC", Total: 2, Free: 2}},
		spotOrderbook: krBook,
		futOrderbook:  frBook,
		position:      &exchange.Position{Symbol: "BTCUSDT", Side: "short", Size: 2},
	}
	em.domesticExchanges["upbit"] = dom
	em.overseasExchanges["binance"] = ovs
	cs := NewCloseService(em, logger)
	cfg := DefaultCloseWalkConfig()
	cfg.Enabled = enabled
	cfg.AbsorptionRate = 40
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

func freshOrderbooks() (*exchange.Orderbook, *exchange.Orderbook) {
	now := time.Now()
	kr := &exchange.Orderbook{Symbol: "BTC", UpdatedAt: now,
		Bids: []exchange.OrderbookEntry{{Price: 100_000_000, Quantity: 2}},
		Asks: []exchange.OrderbookEntry{{Price: 100_100_000, Quantity: 2}},
	}
	fr := &exchange.Orderbook{Symbol: "BTCUSDT", UpdatedAt: now,
		Bids: []exchange.OrderbookEntry{{Price: 71_000, Quantity: 2}},
		Asks: []exchange.OrderbookEntry{{Price: 71_100, Quantity: 2}},
	}
	return kr, fr
}

func walkResult(qty float64) *close_walk.CloseWalkResult {
	return &close_walk.CloseWalkResult{
		Qty: qty, AvgKrPrice: 100_000_000, AvgFrPrice: 71_100,
		WorstKrPrice: 99_900_000, WorstFrPrice: 71_200, AvgSlippagePct: 0.2, Levels: 1,
	}
}

func TestCloseHedgedPairWalk_Disabled(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: walkResult(1)}
	cs, dom, ovs := newWalkTestService(fw, false, kr, fr)

	msg, err := cs.CloseHedgedPair(context.Background(), "upbit_binance_BTC", 1, false)
	if err != nil || !strings.Contains(msg, "청산 완료") {
		t.Fatalf("legacy close err=%v msg=%q", err, msg)
	}
	if fw.called != 0 {
		t.Fatalf("enabled=false에서 walk 호출됨: %d", fw.called)
	}
	if len(dom.orders) != 1 || len(ovs.futOrders) != 1 {
		t.Fatalf("legacy orders dom=%d fut=%d", len(dom.orders), len(ovs.futOrders))
	}
}

func TestCloseHedgedPairWalk_ModePremium_Normal(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: walkResult(1)}
	cs, dom, ovs := newWalkTestService(fw, true, kr, fr)

	_, err := cs.CloseHedgedPairWithMode(context.Background(), "upbit_binance_BTC", 1, false, close_walk.ModePremium, 0.5, 0.01, close_walk.Above)
	if err != nil {
		t.Fatalf("walk premium err: %v", err)
	}
	if fw.called != 1 || fw.params.Mode != close_walk.ModePremium {
		t.Fatalf("walk mode/calls mismatch: calls=%d mode=%v", fw.called, fw.params.Mode)
	}
	if got := dom.orders[0].Amount; math.Abs(got-0.4) > 1e-9 {
		t.Fatalf("Mode A finalQty=%.8f want 0.4", got)
	}
	if ovs.futOrders[0].OrderType != exchange.OrderTypeLimit || ovs.futOrders[0].Price <= 0 {
		t.Fatalf("walk futures IOC limit 미적용: %+v", ovs.futOrders[0])
	}
}

func TestCloseHedgedPairWalk_ModeImmediate_Normal(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: walkResult(1)}
	cs, dom, _ := newWalkTestService(fw, true, kr, fr)

	_, err := cs.CloseHedgedPairWithMode(context.Background(), "upbit_binance_BTC", 1, false, close_walk.ModeImmediate, 0.5, 0, close_walk.Above)
	if err != nil {
		t.Fatalf("walk immediate err: %v", err)
	}
	if got := dom.orders[0].Amount; math.Abs(got-1) > 1e-9 {
		t.Fatalf("Mode B finalQty=%.8f want 1", got)
	}
}

func TestCloseHedgedPairWalk_ModeImmediate_PartialCap(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: walkResult(0.5)}
	cs, dom, _ := newWalkTestService(fw, true, kr, fr)
	var notified bool
	cs.SetEventCallback(func(eventType string, data interface{}) {
		if eventType == "close_walk:partial" {
			notified = true
		}
	})

	_, err := cs.CloseHedgedPairWithMode(context.Background(), "upbit_binance_BTC", 1, false, close_walk.ModeImmediate, 0.5, 0, close_walk.Above)
	if err != nil {
		t.Fatalf("walk partial err: %v", err)
	}
	if got := dom.orders[0].Amount; math.Abs(got-0.5) > 1e-9 {
		t.Fatalf("partial finalQty=%.8f want 0.5", got)
	}
	if !notified {
		t.Fatal("Mode B 부분 청산 알림 이벤트 미발행")
	}
}

func TestCloseHedgedPairWalk_StaleOrderbook_REST_Fallback(t *testing.T) {
	kr, fr := freshOrderbooks()
	kr.UpdatedAt = time.Now().Add(-10 * time.Second)
	fw := &fakeCloseWalkProvider{result: walkResult(1)}
	cs, dom, ovs := newWalkTestService(fw, true, kr, fr)

	_, err := cs.CloseHedgedPair(context.Background(), "upbit_binance_BTC", 1, false)
	if err != nil {
		t.Fatalf("stale fallback err: %v", err)
	}
	if fw.called != 0 {
		t.Fatalf("stale fallback에서 walk 호출됨: %d", fw.called)
	}
	if len(dom.orders) != 1 || len(ovs.futOrders) != 1 {
		t.Fatalf("fallback legacy orders dom=%d fut=%d", len(dom.orders), len(ovs.futOrders))
	}
}

func TestCloseHedgedPairWalk_WalkQty0_NoOrder(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: &close_walk.CloseWalkResult{Qty: 0, RejectReason: "cap"}}
	cs, dom, ovs := newWalkTestService(fw, true, kr, fr)

	msg, err := cs.CloseHedgedPair(context.Background(), "upbit_binance_BTC", 1, false)
	if err != nil || !strings.Contains(msg, "청산 조건 미달") {
		t.Fatalf("qty0 err=%v msg=%q", err, msg)
	}
	if len(dom.orders) != 0 || len(ovs.futOrders) != 0 {
		t.Fatalf("qty0 orders placed dom=%d fut=%d", len(dom.orders), len(ovs.futOrders))
	}
}

func TestCloseHedgedPairWalk_NaNGuard_SafeFail(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: walkResult(math.NaN())}
	cs, dom, ovs := newWalkTestService(fw, true, kr, fr)

	msg, err := cs.CloseHedgedPair(context.Background(), "upbit_binance_BTC", 1, false)
	if err != nil || !strings.Contains(msg, "청산 조건 미달") {
		t.Fatalf("NaN safe fail err=%v msg=%q", err, msg)
	}
	if len(dom.orders) != 0 || len(ovs.futOrders) != 0 {
		t.Fatalf("NaN orders placed dom=%d fut=%d", len(dom.orders), len(ovs.futOrders))
	}
}

func TestCloseHedgedPairWalk_MinNotional_Skip(t *testing.T) {
	kr, fr := freshOrderbooks()
	fw := &fakeCloseWalkProvider{result: &close_walk.CloseWalkResult{Qty: 0.001, AvgKrPrice: 1000, AvgFrPrice: 1, WorstKrPrice: 1000, WorstFrPrice: 1}}
	cs, dom, ovs := newWalkTestService(fw, true, kr, fr)

	msg, err := cs.CloseHedgedPair(context.Background(), "upbit_binance_BTC", 0.001, false)
	if err != nil || !strings.Contains(msg, "최소 주문금액 미달") {
		t.Fatalf("min notional err=%v msg=%q", err, msg)
	}
	if len(dom.orders) != 0 || len(ovs.futOrders) != 0 {
		t.Fatalf("minNotional orders placed dom=%d fut=%d", len(dom.orders), len(ovs.futOrders))
	}
}

// 업비트 MEME2 짝 청산: 현물 주문은 업비트 코드 MEME2 (KRW-MEME2), 선물 주문은 공통 코드 MEME (MEMEUSDT) — legacy·walk 둘 다.
func TestCloseHedgedPair_UpbitAliasSymbols(t *testing.T) {
	for _, walk := range []bool{false, true} {
		kr, fr := freshOrderbooks()
		cs, dom, ovs := newWalkTestService(&fakeCloseWalkProvider{result: walkResult(1)}, walk, kr, fr)
		ovs.position.Symbol = "MEMEUSDT"
		if _, err := cs.CloseHedgedPair(context.Background(), "upbit_binance_MEME2", 1, false); err != nil {
			t.Fatalf("walk=%v close err: %v", walk, err)
		}
		if len(dom.orders) != 1 || len(ovs.futOrders) != 1 {
			t.Fatalf("walk=%v orders dom=%d fut=%d, want 1/1", walk, len(dom.orders), len(ovs.futOrders))
		}
		if dom.orders[0].Symbol != "MEME2" || ovs.futOrders[0].Symbol != "MEME" {
			t.Fatalf("walk=%v symbols upbit=%s binance=%s, want MEME2/MEME", walk, dom.orders[0].Symbol, ovs.futOrders[0].Symbol)
		}
	}
}
