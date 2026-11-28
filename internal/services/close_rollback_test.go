package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/londonpotato1/position-monitor/internal/config"
	"github.com/londonpotato1/position-monitor/internal/exchange"

	"github.com/rs/zerolog"
)

type rollbackDomesticExchange struct {
	balance       *exchange.Balance
	balanceErr    error
	balanceCalls  int
	placeErr      error
	placeResults  []*exchange.OrderResult
	placeCalls    int
	orders        []*exchange.OrderRequest
	blockPlaceCtx bool
}

func (f *rollbackDomesticExchange) Connect(context.Context) error { return nil }
func (f *rollbackDomesticExchange) IsConnected() bool             { return true }
func (f *rollbackDomesticExchange) GetTicker(context.Context, string) (*exchange.Ticker, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackDomesticExchange) GetOrderbook(context.Context, string) (*exchange.Orderbook, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackDomesticExchange) GetBalance(context.Context, string) (*exchange.Balance, error) {
	f.balanceCalls++
	if f.balanceErr != nil {
		return nil, f.balanceErr
	}
	return f.balance, nil
}
func (f *rollbackDomesticExchange) GetAllBalances(context.Context) (map[string]*exchange.Balance, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackDomesticExchange) PlaceOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	f.placeCalls++
	f.orders = append(f.orders, req)
	if f.blockPlaceCtx {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.placeErr != nil {
		return nil, f.placeErr
	}
	if len(f.placeResults) >= f.placeCalls {
		return f.placeResults[f.placeCalls-1], nil
	}
	return &exchange.OrderResult{Success: true, OrderID: "dom-rollback", Filled: req.Amount}, nil
}
func (f *rollbackDomesticExchange) CancelOrder(context.Context, string, string) error { return nil }
func (f *rollbackDomesticExchange) GetOrderStatus(context.Context, string, string) (*exchange.OrderResult, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackDomesticExchange) GetAvailableMarkets() []string { return []string{"BTC"} }

type rollbackOverseasExchange struct {
	spotBalance      *exchange.Balance
	spotBalanceErr   error
	spotBalanceCalls int
	spotErr          error
	futuresErr       error
	spotOrders       []*exchange.OrderRequest
	futuresOrders    []*exchange.OrderRequest
}

func (f *rollbackOverseasExchange) Connect(context.Context) error { return nil }
func (f *rollbackOverseasExchange) IsConnected() bool             { return true }
func (f *rollbackOverseasExchange) GetSpotTicker(context.Context, string) (*exchange.Ticker, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackOverseasExchange) GetSpotOrderbook(context.Context, string) (*exchange.Orderbook, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackOverseasExchange) GetFuturesTicker(context.Context, string) (*exchange.Ticker, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackOverseasExchange) GetFuturesOrderbook(context.Context, string) (*exchange.Orderbook, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackOverseasExchange) GetSpotBalance(context.Context, string) (*exchange.Balance, error) {
	f.spotBalanceCalls++
	if f.spotBalanceErr != nil {
		return nil, f.spotBalanceErr
	}
	return f.spotBalance, nil
}
func (f *rollbackOverseasExchange) GetAllBalances(context.Context) (map[string]*exchange.Balance, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackOverseasExchange) GetFuturesBalance(context.Context) (*exchange.Balance, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackOverseasExchange) PlaceSpotOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	f.spotOrders = append(f.spotOrders, req)
	if f.spotErr != nil {
		return nil, f.spotErr
	}
	return &exchange.OrderResult{Success: true, OrderID: "spot-rollback", Filled: req.Amount}, nil
}
func (f *rollbackOverseasExchange) PlaceFuturesOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	f.futuresOrders = append(f.futuresOrders, req)
	if f.futuresErr != nil {
		return nil, f.futuresErr
	}
	return &exchange.OrderResult{Success: true, OrderID: "fut-rollback", Filled: req.Amount}, nil
}
func (f *rollbackOverseasExchange) GetPosition(context.Context, string) (*exchange.Position, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackOverseasExchange) GetAllPositions(context.Context) ([]*exchange.Position, error) {
	return nil, errors.New("not implemented")
}
func (f *rollbackOverseasExchange) ClosePosition(string, exchange.PositionSide) error { return nil }
func (f *rollbackOverseasExchange) IsUnifiedAccount() bool                            { return false }

func newRollbackTestService(n asyncNotifier, retries int) *CloseService {
	return &CloseService{logger: zerolog.Nop(), notifier: n, cfg: &config.Config{RollbackRetries: retries}}
}

func withRollbackTestTiming(t *testing.T) {
	t.Helper()
	origOuter := rollbackOuterTimeout
	origOrder := rollbackOrderTimeout
	origBalance := rollbackBalanceTimeout
	origBackoff := rollbackBackoffBase
	rollbackOuterTimeout = 200 * time.Millisecond
	rollbackOrderTimeout = 50 * time.Millisecond
	rollbackBalanceTimeout = 20 * time.Millisecond
	rollbackBackoffBase = 10 * time.Millisecond
	t.Cleanup(func() {
		rollbackOuterTimeout = origOuter
		rollbackOrderTimeout = origOrder
		rollbackBalanceTimeout = origBalance
		rollbackBackoffBase = origBackoff
	})
}

func TestRollbackOverseas_FuturesUsesReduceOnlyTrue(t *testing.T) {
	withRollbackTestTiming(t)
	cs := newRollbackTestService(nil, 0)
	ex := &rollbackOverseasExchange{}

	res := cs.rollbackOverseas(context.Background(), "binance", ex, "BTCUSDT", "sell", 1.25, true)

	if !res.Success {
		t.Fatalf("rollbackOverseas success=false err=%v", res.FinalErr)
	}
	if len(ex.futuresOrders) != 1 {
		t.Fatalf("futures orders=%d, want 1", len(ex.futuresOrders))
	}
	if !ex.futuresOrders[0].ReduceOnly {
		t.Fatal("futures rollback ReduceOnly=false, want true (#O4)")
	}
}

func TestRollbackDomestic_BalanceFetchFails_Aborts(t *testing.T) {
	withRollbackTestTiming(t)
	n := &fakeCloseNotifier{}
	cs := newRollbackTestService(n, 2)
	ex := &rollbackDomesticExchange{balanceErr: errors.New("balance down")}

	res := cs.rollbackDomestic(context.Background(), "upbit", ex, "BTC", "buy", 1, 100_000_000)

	if res.Success || res.FinalErr == nil || !strings.Contains(res.FinalErr.Error(), "balance fetch failed") {
		t.Fatalf("unexpected result: success=%t err=%v", res.Success, res.FinalErr)
	}
	if ex.balanceCalls != 2 || ex.placeCalls != 0 {
		t.Fatalf("calls balance/place=%d/%d, want 2/0", ex.balanceCalls, ex.placeCalls)
	}
	if !cs.IsPartialFillBlocked() {
		t.Fatal("GetBalance 2회 실패 후 partialFillBlocked=false")
	}
	if !n.contains("GetBalance 실패") {
		t.Fatalf("abort notifier 누락: %d messages", n.count())
	}
}

func TestRollbackDomestic_ZeroBalance_Aborts(t *testing.T) {
	withRollbackTestTiming(t)
	cs := newRollbackTestService(nil, 2)
	ex := &rollbackDomesticExchange{balance: &exchange.Balance{Currency: "BTC", Free: 0}}

	res := cs.rollbackDomestic(context.Background(), "upbit", ex, "BTC", "buy", 1, 100_000_000)

	if res.Success || res.FinalErr == nil || !strings.Contains(res.FinalErr.Error(), "free=0") {
		t.Fatalf("unexpected result: success=%t err=%v", res.Success, res.FinalErr)
	}
	if ex.placeCalls != 0 {
		t.Fatalf("zero balance should abort before order, placeCalls=%d", ex.placeCalls)
	}
	if !cs.IsPartialFillBlocked() {
		t.Fatal("잔고 0 abort 후 partialFillBlocked=false")
	}
}

func TestRollbackDomestic_OrderFailRetries_ExpBackoff(t *testing.T) {
	withRollbackTestTiming(t)
	cs := newRollbackTestService(nil, 1)
	ex := &rollbackDomesticExchange{
		balance: &exchange.Balance{Currency: "BTC", Free: 10},
		placeResults: []*exchange.OrderResult{
			{Success: false, Message: "first fail"},
			{Success: true, OrderID: "second", Filled: 1},
		},
	}

	start := time.Now()
	res := cs.rollbackDomestic(context.Background(), "upbit", ex, "BTC", "buy", 1, 100_000_000)
	elapsed := time.Since(start)

	if !res.Success || res.AttemptCnt != 2 {
		t.Fatalf("rollback result success=%t attempts=%d err=%v", res.Success, res.AttemptCnt, res.FinalErr)
	}
	if ex.placeCalls != 2 {
		t.Fatalf("placeCalls=%d, want 2", ex.placeCalls)
	}
	if elapsed < rollbackBackoffBase {
		t.Fatalf("backoff 미적용: elapsed=%s backoff=%s", elapsed, rollbackBackoffBase)
	}
}

func TestRollbackDomestic_AllRetriesFail_CriticalAlert(t *testing.T) {
	withRollbackTestTiming(t)
	n := &fakeCloseNotifier{}
	cs := newRollbackTestService(n, 1)
	ex := &rollbackDomesticExchange{balance: &exchange.Balance{Currency: "BTC", Free: 10}, placeErr: errors.New("order down")}

	res := cs.rollbackDomestic(context.Background(), "upbit", ex, "BTC", "buy", 1, 100_000_000)

	if res.Success || res.FinalErr == nil {
		t.Fatalf("all retry fail should return final err, got success=%t err=%v", res.Success, res.FinalErr)
	}
	if ex.placeCalls != 2 {
		t.Fatalf("placeCalls=%d, want 2", ex.placeCalls)
	}
	if !cs.IsPartialFillBlocked() {
		t.Fatal("criticalRollbackAlert 후 partialFillBlocked=false")
	}
	if !n.contains("ROLLBACK 실패") || !n.contains("ResetPartialFillBlock") {
		t.Fatalf("critical notifier mismatch: %d messages", n.count())
	}
}

func TestRollbackDomestic_OuterTimeout_StopsRetry(t *testing.T) {
	withRollbackTestTiming(t)
	rollbackOuterTimeout = 20 * time.Millisecond
	rollbackOrderTimeout = 5 * time.Millisecond
	rollbackBackoffBase = 50 * time.Millisecond
	n := &fakeCloseNotifier{}
	cs := newRollbackTestService(n, 5)
	ex := &rollbackDomesticExchange{balance: &exchange.Balance{Currency: "BTC", Free: 10}, blockPlaceCtx: true}

	start := time.Now()
	res := cs.rollbackDomestic(context.Background(), "upbit", ex, "BTC", "buy", 1, 100_000_000)
	elapsed := time.Since(start)

	if res.Success || res.FinalErr == nil {
		t.Fatalf("outer timeout should fail rollback, got success=%t err=%v", res.Success, res.FinalErr)
	}
	if ex.placeCalls > 2 {
		t.Fatalf("outer timeout should stop retries early, placeCalls=%d", ex.placeCalls)
	}
	if elapsed > 120*time.Millisecond {
		t.Fatalf("outer timeout did not stop promptly, elapsed=%s", elapsed)
	}
	if !cs.IsPartialFillBlocked() || !n.contains("ROLLBACK 실패") {
		t.Fatalf("critical path not triggered: blocked=%t messages=%d", cs.IsPartialFillBlocked(), n.count())
	}
}

// AC-4/OD-3: rollback 주문 결과가 unknown 이면 재시도 없이 즉시 종료, criticalRollbackAlert (lock) 없음,
// [MANUAL] 알림 1건, FinalErr 가 sentinel wrap. 일반 에러는 기존대로 재시도 + critical lock.
func TestRollbackOverseas_UnknownStopsWithoutRetryOrLock(t *testing.T) {
	cases := []struct {
		name        string
		orderErr    error
		wantCalls   int
		wantUnknown bool
	}{
		{"unknown", fmt.Errorf("order fut-rb-oid not final: %w", exchange.ErrOrderOutcomeUnknown), 1, true},
		{"plain error", errors.New("order down"), 3, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withRollbackTestTiming(t)
			n := &fakeCloseNotifier{}
			cs := newRollbackTestService(n, 2)
			calls := 0
			ex := &parallelFakeOverseasExchange{futuresOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
				calls++
				return &exchange.OrderResult{OrderID: "fut-rb-oid"}, tc.orderErr
			}}

			res := cs.rollbackOverseas(context.Background(), "bybit", ex, "BTCUSDT", "sell", 1.25, true)

			if res.Success || calls != tc.wantCalls {
				t.Fatalf("success=%t calls=%d, want false/%d", res.Success, calls, tc.wantCalls)
			}
			if got := errors.Is(res.FinalErr, exchange.ErrOrderOutcomeUnknown); got != tc.wantUnknown {
				t.Fatalf("FinalErr=%v errors.Is unknown=%t, want %t", res.FinalErr, got, tc.wantUnknown)
			}
			if cs.IsPartialFillBlocked() == tc.wantUnknown || n.contains("ROLLBACK 실패") == tc.wantUnknown {
				t.Fatalf("blocked=%t critical=%t for unknown=%t", cs.IsPartialFillBlocked(), n.contains("ROLLBACK 실패"), tc.wantUnknown)
			}
			if tc.wantUnknown {
				if n.count() != 1 || !n.contains("[MANUAL]") || !n.contains("bybit") || !n.contains("BTCUSDT") || !n.contains("fut-rb-oid") {
					t.Fatalf("want 1 [MANUAL] alert with bybit/BTCUSDT/fut-rb-oid: %v", n.msgs)
				}
			}
		})
	}
}
