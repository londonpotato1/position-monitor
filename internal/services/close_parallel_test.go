package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/londonpotato1/position-monitor/internal/config"
	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/internal/services/close_walk"

	"github.com/rs/zerolog"
)

type fakeCloseNotifier struct {
	mu   sync.Mutex
	msgs []string
}

func (f *fakeCloseNotifier) SendAsync(msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, msg)
}

func (f *fakeCloseNotifier) contains(substr string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, msg := range f.msgs {
		if strings.Contains(msg, substr) {
			return true
		}
	}
	return false
}

func (f *fakeCloseNotifier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.msgs)
}

type parallelFakeOverseasExchange struct {
	spotOrder    func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error)
	futuresOrder func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error)
}

func (f *parallelFakeOverseasExchange) Connect(context.Context) error { return nil }
func (f *parallelFakeOverseasExchange) IsConnected() bool             { return true }
func (f *parallelFakeOverseasExchange) GetSpotTicker(context.Context, string) (*exchange.Ticker, error) {
	return nil, errors.New("not implemented")
}
func (f *parallelFakeOverseasExchange) GetSpotOrderbook(context.Context, string) (*exchange.Orderbook, error) {
	return nil, errors.New("not implemented")
}
func (f *parallelFakeOverseasExchange) GetFuturesTicker(context.Context, string) (*exchange.Ticker, error) {
	return nil, errors.New("not implemented")
}
func (f *parallelFakeOverseasExchange) GetFuturesOrderbook(context.Context, string) (*exchange.Orderbook, error) {
	return nil, errors.New("not implemented")
}
func (f *parallelFakeOverseasExchange) GetSpotBalance(context.Context, string) (*exchange.Balance, error) {
	return &exchange.Balance{Free: 1_000_000}, nil
}
func (f *parallelFakeOverseasExchange) GetAllBalances(context.Context) (map[string]*exchange.Balance, error) {
	return nil, errors.New("not implemented")
}
func (f *parallelFakeOverseasExchange) GetFuturesBalance(context.Context) (*exchange.Balance, error) {
	return nil, errors.New("not implemented")
}
func (f *parallelFakeOverseasExchange) PlaceSpotOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	if f.spotOrder != nil {
		return f.spotOrder(ctx, req)
	}
	return &exchange.OrderResult{Success: true, Filled: req.Amount}, nil
}
func (f *parallelFakeOverseasExchange) PlaceFuturesOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	if f.futuresOrder != nil {
		return f.futuresOrder(ctx, req)
	}
	return &exchange.OrderResult{Success: true, Filled: req.Amount}, nil
}
func (f *parallelFakeOverseasExchange) GetPosition(context.Context, string) (*exchange.Position, error) {
	return nil, errors.New("not implemented")
}
func (f *parallelFakeOverseasExchange) GetAllPositions(context.Context) ([]*exchange.Position, error) {
	return nil, errors.New("not implemented")
}
func (f *parallelFakeOverseasExchange) ClosePosition(string, exchange.PositionSide) error { return nil }
func (f *parallelFakeOverseasExchange) IsUnifiedAccount() bool                            { return false }

func newParallelCloseTestService(n asyncNotifier) *CloseService {
	return &CloseService{
		logger:   zerolog.Nop(),
		notifier: n,
		cfg:      &config.Config{MarketOrderTimeoutMs: 1},
	}
}

func newParallelCloseParams(spotEx, futEx exchange.OverseasExchange) parallelCloseParams {
	return parallelCloseParams{
		spotExName: "spotex",
		spotEx:     spotEx,
		spotCoin:   "BTC",
		spotQty:    10,
		futExName:  "futex",
		futEx:      futEx,
		futSymbol:  "BTCUSDT",
		futQty:     10,
		futSide:    "buy",
	}
}

func TestExecuteParallelClose_NormalAck_BothSucceed(t *testing.T) {
	cs := newParallelCloseTestService(nil)
	ex := &parallelFakeOverseasExchange{}

	res := cs.executeParallelClose(context.Background(), newParallelCloseParams(ex, ex))

	if !res.SpotOk || !res.FutOk {
		t.Fatalf("expected both legs ok, got spot=%t fut=%t spotErr=%v futErr=%v", res.SpotOk, res.FutOk, res.SpotErr, res.FutErr)
	}
	if res.SpotFilled != 10 || res.FutFilled != 10 {
		t.Fatalf("unexpected fills: spot=%v fut=%v", res.SpotFilled, res.FutFilled)
	}
}

func TestExecuteParallelClose_DrainTimeout_PartialFillBlocked(t *testing.T) {
	n := &fakeCloseNotifier{}
	cs := newParallelCloseTestService(n)
	blocked := &parallelFakeOverseasExchange{
		spotOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
			time.Sleep(1500 * time.Millisecond)
			return &exchange.OrderResult{Success: true, Filled: 10}, nil
		},
		futuresOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
			time.Sleep(1500 * time.Millisecond)
			return &exchange.OrderResult{Success: true, Filled: 10}, nil
		},
	}

	res := cs.executeParallelClose(context.Background(), newParallelCloseParams(blocked, blocked))

	if !cs.IsPartialFillBlocked() {
		t.Fatal("expected partialFillBlocked=true after drain timeout")
	}
	if !strings.Contains(res.Message, "[CRITICAL][MANUAL]") {
		t.Fatalf("expected critical manual message, got %q", res.Message)
	}
	if !n.contains("partialFillBlocked 활성화") {
		t.Fatalf("expected critical Telegram alert, got %d messages", n.count())
	}
}

func TestExecuteParallelClose_OnePanic_OtherSucceeds(t *testing.T) {
	cs := newParallelCloseTestService(nil)
	spot := &parallelFakeOverseasExchange{
		spotOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
			panic("spot boom")
		},
	}
	fut := &parallelFakeOverseasExchange{}

	res := cs.executeParallelClose(context.Background(), newParallelCloseParams(spot, fut))

	if res.SpotErr == nil || !strings.Contains(res.SpotErr.Error(), "panic in spot leg") {
		t.Fatalf("expected recovered spot panic, got %v", res.SpotErr)
	}
	if !res.FutOk {
		t.Fatalf("expected futures leg ok, got err=%v", res.FutErr)
	}
	if cs.IsPartialFillBlocked() {
		t.Fatal("panic recovery should not enable partialFillBlocked")
	}
}

func TestExecuteParallelClose_BothPanic_NoBlock(t *testing.T) {
	cs := newParallelCloseTestService(nil)
	ex := &parallelFakeOverseasExchange{
		spotOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
			panic("spot boom")
		},
		futuresOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
			panic("futures boom")
		},
	}

	res := cs.executeParallelClose(context.Background(), newParallelCloseParams(ex, ex))

	if res.SpotErr == nil || res.FutErr == nil {
		t.Fatalf("expected both panics recovered, got spot=%v fut=%v", res.SpotErr, res.FutErr)
	}
	if cs.IsPartialFillBlocked() {
		t.Fatal("both-panic result should not enable partialFillBlocked")
	}
}

func TestExecuteParallelClose_5PctMismatch_Alert(t *testing.T) {
	n := &fakeCloseNotifier{}
	cs := newParallelCloseTestService(n)
	spot := &parallelFakeOverseasExchange{}
	fut := &parallelFakeOverseasExchange{
		futuresOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
			return &exchange.OrderResult{Success: true, Filled: 9.4}, nil
		},
	}

	res := cs.executeParallelClose(context.Background(), newParallelCloseParams(spot, fut))

	if !res.SpotOk || !res.FutOk {
		t.Fatalf("expected both legs ok, got spot=%t fut=%t", res.SpotOk, res.FutOk)
	}
	if !n.contains("체결비율 차이") {
		t.Fatalf("expected mismatch Telegram alert, got %d messages", n.count())
	}
}

func TestExecuteParallelClose_LessThan5Pct_NoAlert(t *testing.T) {
	n := &fakeCloseNotifier{}
	cs := newParallelCloseTestService(n)
	spot := &parallelFakeOverseasExchange{}
	fut := &parallelFakeOverseasExchange{
		futuresOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
			return &exchange.OrderResult{Success: true, Filled: 9.6}, nil
		},
	}

	res := cs.executeParallelClose(context.Background(), newParallelCloseParams(spot, fut))

	if !res.SpotOk || !res.FutOk {
		t.Fatalf("expected both legs ok, got spot=%t fut=%t", res.SpotOk, res.FutOk)
	}
	if n.count() != 0 {
		t.Fatalf("expected no Telegram alert below threshold, got %d", n.count())
	}
}

// QA-3 A2: Success=true && Filled=0 (IOC 미체결) 은 phantom-fill 처리하지 않는다.
// 양쪽 leg 모두 Success=true Filled=0 이면 양쪽 leg 모두 ok=false → "[MANUAL] 모두 실패" 분기.
func TestExecuteParallelClose_BothSuccessFilledZero_NoPhantomFill(t *testing.T) {
	cs := newParallelCloseTestService(nil)
	ex := &parallelFakeOverseasExchange{
		spotOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
			return &exchange.OrderResult{Success: true, Filled: 0}, nil
		},
		futuresOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
			return &exchange.OrderResult{Success: true, Filled: 0}, nil
		},
	}

	res := cs.executeParallelClose(context.Background(), newParallelCloseParams(ex, ex))

	if res.SpotOk || res.FutOk {
		t.Fatalf("phantom-fill 차단 실패: Filled=0 인데 Ok=true 반환. spot=%t fut=%t", res.SpotOk, res.FutOk)
	}
	if res.SpotFilled != 0 || res.FutFilled != 0 {
		t.Fatalf("phantom fill detected: spot=%v fut=%v (expected 0/0)", res.SpotFilled, res.FutFilled)
	}
}

// QA-3 A2: spot Success+Filled=0, fut Success+Filled>0 → rollback 발동 (fut leg).
func TestExecuteParallelClose_SpotFilledZero_TriggersRollback(t *testing.T) {
	n := &fakeCloseNotifier{}
	cs := newParallelCloseTestService(n)
	rollbackCalls := 0
	ex := &parallelFakeOverseasExchange{
		spotOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
			return &exchange.OrderResult{Success: true, Filled: 0}, nil
		},
		futuresOrder: func(_ context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
			rollbackCalls++
			return &exchange.OrderResult{Success: true, Filled: req.Amount}, nil
		},
	}

	res := cs.executeParallelClose(context.Background(), newParallelCloseParams(ex, ex))

	if res.SpotOk {
		t.Fatalf("spot Filled=0 인데 SpotOk=true")
	}
	if !res.FutOk {
		t.Fatalf("fut leg 정상 체결인데 FutOk=false")
	}
	// rollbackOverseas 가 ovsEx.PlaceFuturesOrder 한번 더 호출 → rollbackCalls >= 2.
	if rollbackCalls < 2 {
		t.Fatalf("expected futures leg called for original + rollback, got %d", rollbackCalls)
	}
	if !n.contains("한쪽만 체결됨, 롤백 실행 중") {
		t.Fatalf("expected rollback-start Telegram alert, got %v", n.msgs)
	}
}

// QA-3 A1: walk-path 일 때 spot/fut OrderRequest 가 IOC 로 발주되는지 검증.
func TestExecuteParallelClose_WalkPath_UsesIOC(t *testing.T) {
	cs := newParallelCloseTestService(nil)
	var spotReq, futReq *exchange.OrderRequest
	ex := &parallelFakeOverseasExchange{
		spotOrder: func(_ context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
			spotReq = req
			return &exchange.OrderResult{Success: true, Filled: req.Amount}, nil
		},
		futuresOrder: func(_ context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
			futReq = req
			return &exchange.OrderResult{Success: true, Filled: req.Amount}, nil
		},
	}
	params := newParallelCloseParams(ex, ex)
	// walk-path 활성화: WorstKr/Fr 모두 유효한 양수 (CalcCloseDomesticFloor / Cap 가 양수 반환).
	params.walkResult = &close_walk.CloseWalkResult{Qty: 10, WorstKrPrice: 100, WorstFrPrice: 100, AvgKrPrice: 100, AvgFrPrice: 100}
	params.closeSide = "sell"

	res := cs.executeParallelClose(context.Background(), params)

	if !res.SpotOk || !res.FutOk {
		t.Fatalf("walk-path 양 leg ok=true 기대, got spot=%t fut=%t", res.SpotOk, res.FutOk)
	}
	if spotReq == nil || futReq == nil {
		t.Fatal("spot/fut 요청 캡처 실패")
	}
	if spotReq.OrderType != exchange.OrderTypeLimit || spotReq.TimeInForce != exchange.TimeInForceIOC {
		t.Fatalf("walk spot leg: type=%s TIF=%s, want limit/IOC", spotReq.OrderType, spotReq.TimeInForce)
	}
	if futReq.OrderType != exchange.OrderTypeLimit || futReq.TimeInForce != exchange.TimeInForceIOC {
		t.Fatalf("walk fut leg: type=%s TIF=%s, want limit/IOC", futReq.OrderType, futReq.TimeInForce)
	}
}

// 비교군: walk-path 아닐 때는 시장가 + TIF 빈 값.
func TestExecuteParallelClose_LegacyPath_NoIOC(t *testing.T) {
	cs := newParallelCloseTestService(nil)
	var spotReq, futReq *exchange.OrderRequest
	ex := &parallelFakeOverseasExchange{
		spotOrder: func(_ context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
			spotReq = req
			return &exchange.OrderResult{Success: true, Filled: req.Amount}, nil
		},
		futuresOrder: func(_ context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
			futReq = req
			return &exchange.OrderResult{Success: true, Filled: req.Amount}, nil
		},
	}

	res := cs.executeParallelClose(context.Background(), newParallelCloseParams(ex, ex))

	if !res.SpotOk || !res.FutOk {
		t.Fatalf("expected both legs ok, got spot=%t fut=%t", res.SpotOk, res.FutOk)
	}
	if spotReq.OrderType != exchange.OrderTypeMarket || spotReq.TimeInForce != "" {
		t.Fatalf("legacy spot leg: type=%s TIF=%q, want market/empty", spotReq.OrderType, spotReq.TimeInForce)
	}
	if futReq.OrderType != exchange.OrderTypeMarket || futReq.TimeInForce != "" {
		t.Fatalf("legacy fut leg: type=%s TIF=%q, want market/empty", futReq.OrderType, futReq.TimeInForce)
	}
}

// AC-4: 어느 leg 든 결과 확인 불가 (unknown) 면 다른 leg 결과와 무관하게 rollback 발주 0,
// partialFillBlocked 없음, unknown leg 당 [MANUAL] 알림 1건 (거래소/심볼/orderId), 호출자가 errors.Is 로 판정.
func TestExecuteParallelClose_UnknownLeg_NoRollbackNoLock(t *testing.T) {
	type leg func(*exchange.OrderRequest) (*exchange.OrderResult, error)
	filled := func(req *exchange.OrderRequest) (*exchange.OrderResult, error) {
		return &exchange.OrderResult{Success: true, OrderID: "ok", Filled: req.Amount}, nil
	}
	filledZero := func(*exchange.OrderRequest) (*exchange.OrderResult, error) {
		return &exchange.OrderResult{Success: true, OrderID: "zero", Filled: 0}, nil
	}
	unknown := func(oid string) leg {
		return func(*exchange.OrderRequest) (*exchange.OrderResult, error) {
			return &exchange.OrderResult{OrderID: oid}, fmt.Errorf("order %s not final after poll bound: %w", oid, exchange.ErrOrderOutcomeUnknown)
		}
	}
	cases := []struct {
		name        string
		spot, fut   leg
		unknownLegs [][3]string // exchange, symbol, orderId
	}{
		{"futures unknown + spot filled", filled, unknown("fut-oid-1"), [][3]string{{"futex", "BTCUSDT", "fut-oid-1"}}},
		{"spot unknown + futures filled", unknown("spot-oid-1"), filled, [][3]string{{"spotex", "BTC", "spot-oid-1"}}},
		{"both unknown", unknown("spot-oid-2"), unknown("fut-oid-2"), [][3]string{{"spotex", "BTC", "spot-oid-2"}, {"futex", "BTCUSDT", "fut-oid-2"}}},
		{"futures unknown + spot confirmed 0", filledZero, unknown("fut-oid-3"), [][3]string{{"futex", "BTCUSDT", "fut-oid-3"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n := &fakeCloseNotifier{}
			cs := newParallelCloseTestService(n)
			spotCalls, futCalls := 0, 0
			spot := &parallelFakeOverseasExchange{spotOrder: func(_ context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
				spotCalls++
				return tc.spot(req)
			}}
			fut := &parallelFakeOverseasExchange{futuresOrder: func(_ context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
				futCalls++
				return tc.fut(req)
			}}

			res := cs.executeParallelClose(context.Background(), newParallelCloseParams(spot, fut))

			if spotCalls != 1 || futCalls != 1 {
				t.Fatalf("orders spot/fut=%d/%d, want 1/1 (rollback 발주 0)", spotCalls, futCalls)
			}
			if cs.IsPartialFillBlocked() {
				t.Fatal("unknown 에 partialFillBlocked=true (D1: lock 없음)")
			}
			if res.SpotOk || res.FutOk || !strings.Contains(res.Message, "[MANUAL]") {
				t.Fatalf("result spot=%t fut=%t msg=%q, want both false + [MANUAL]", res.SpotOk, res.FutOk, res.Message)
			}
			if !errors.Is(res.UnknownErr, exchange.ErrOrderOutcomeUnknown) {
				t.Fatalf("UnknownErr=%v, want errors.Is ErrOrderOutcomeUnknown", res.UnknownErr)
			}
			if n.count() != len(tc.unknownLegs) {
				t.Fatalf("alerts=%d, want %d: %v", n.count(), len(tc.unknownLegs), n.msgs)
			}
			for _, want := range tc.unknownLegs {
				found := false
				for _, msg := range n.msgs {
					if strings.Contains(msg, "[MANUAL]") && strings.Contains(msg, want[0]) && strings.Contains(msg, want[1]) && strings.Contains(msg, want[2]) {
						found = true
					}
				}
				if !found {
					t.Fatalf("no [MANUAL] alert with %v: %v", want, n.msgs)
				}
				if !strings.Contains(res.Message, want[2]) {
					t.Fatalf("result message lacks orderId %s: %q", want[2], res.Message)
				}
			}
		})
	}
}

// 회귀 (OD-3): 확인된 단방향 (현물 체결 + 선물 일반 에러) 은 기존대로 현물 rollback, unknown 아님.
func TestExecuteParallelClose_SpotFilledFuturesPlainError_StillRollsBack(t *testing.T) {
	cs := newParallelCloseTestService(&fakeCloseNotifier{})
	spotCalls := 0
	spot := &parallelFakeOverseasExchange{spotOrder: func(_ context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
		spotCalls++
		return &exchange.OrderResult{Success: true, Filled: req.Amount}, nil
	}}
	fut := &parallelFakeOverseasExchange{futuresOrder: func(context.Context, *exchange.OrderRequest) (*exchange.OrderResult, error) {
		return nil, errors.New("futures rejected")
	}}

	res := cs.executeParallelClose(context.Background(), newParallelCloseParams(spot, fut))

	if spotCalls != 2 {
		t.Fatalf("spot orders=%d, want 2 (original + rollback)", spotCalls)
	}
	if res.UnknownErr != nil {
		t.Fatalf("plain error reported as unknown: %v", res.UnknownErr)
	}
}

// OD-3: 확인된 단방향 rollback 주문 자체가 unknown → 재시도 없음, lock 없음, 호출자가 errors.Is 로 판정.
// 결과 메시지는 "수동 청산 필요" 대신 거래소/심볼/orderId 를 담아 재발주 전 확인을 요구한다.
func TestExecuteParallelClose_RollbackUnknown_PropagatedNoLock(t *testing.T) {
	type leg func(*exchange.OrderRequest) (*exchange.OrderResult, error)
	filled := func(req *exchange.OrderRequest) (*exchange.OrderResult, error) {
		return &exchange.OrderResult{Success: true, Filled: req.Amount}, nil
	}
	rejected := func(*exchange.OrderRequest) (*exchange.OrderResult, error) {
		return nil, errors.New("rejected")
	}
	cases := []struct {
		name               string
		spot, fut          leg
		rbSpot             bool // true: 현물 rollback (buy), false: 선물 rollback (ReduceOnly sell)
		rbEx, rbSym, rbOID string
	}{
		{"spot rollback unknown", filled, rejected, true, "spotex", "BTC", "rb-oid-1"},
		{"futures rollback unknown", rejected, filled, false, "futex", "BTCUSDT", "rb-oid-2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withRollbackTestTiming(t)
			n := &fakeCloseNotifier{}
			cs := newParallelCloseTestService(n)
			rollbackCalls := 0
			rbUnknown := func() (*exchange.OrderResult, error) {
				rollbackCalls++
				return &exchange.OrderResult{OrderID: tc.rbOID}, fmt.Errorf("order %s not final: %w", tc.rbOID, exchange.ErrOrderOutcomeUnknown)
			}
			spot := &parallelFakeOverseasExchange{spotOrder: func(_ context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
				if tc.rbSpot && req.Side == "buy" {
					return rbUnknown()
				}
				return tc.spot(req)
			}}
			fut := &parallelFakeOverseasExchange{futuresOrder: func(_ context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
				if !tc.rbSpot && req.Side == "sell" {
					return rbUnknown()
				}
				return tc.fut(req)
			}}

			res := cs.executeParallelClose(context.Background(), newParallelCloseParams(spot, fut))

			if rollbackCalls != 1 {
				t.Fatalf("rollback orders=%d, want 1 (no retry)", rollbackCalls)
			}
			if cs.IsPartialFillBlocked() {
				t.Fatal("rollback unknown 에 partialFillBlocked=true (OD-3)")
			}
			if !errors.Is(res.UnknownErr, exchange.ErrOrderOutcomeUnknown) {
				t.Fatalf("UnknownErr=%v, want errors.Is ErrOrderOutcomeUnknown", res.UnknownErr)
			}
			if !n.contains(tc.rbOID) {
				t.Fatalf("no unknown alert with rollback orderId: %v", n.msgs)
			}
			for _, want := range []string{"[MANUAL]", tc.rbEx, tc.rbSym, tc.rbOID} {
				if !strings.Contains(res.Message, want) {
					t.Fatalf("result message lacks %q: %q", want, res.Message)
				}
			}
			if strings.Contains(res.Message, "수동 청산 필요") {
				t.Fatalf("rollback unknown 메시지가 수동 청산을 지시: %q", res.Message)
			}
		})
	}
}
