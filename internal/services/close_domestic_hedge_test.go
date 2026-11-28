package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"

	"github.com/rs/zerolog"
)

// restDomestic 운영 경로 국내 fake — 인터페이스 임베딩으로 fakeDomesticExchange 의 SubscribeFill 을 숨겨
// FillSubscriber 를 구현하지 않는다 (Upbit/Bithumb 어댑터와 같음). 상태 조회는 호출 순번별 스크립트.
type restDomestic struct {
	exchange.DomesticExchange
	fake      *fakeDomesticExchange
	status    func(call int) (*exchange.OrderResult, error)
	calls     int
	cancelErr error
	cancels   int
}

func (r *restDomestic) GetOrderStatus(context.Context, string, string) (*exchange.OrderResult, error) {
	r.calls++
	return r.status(r.calls - 1)
}

func (r *restDomestic) CancelOrder(context.Context, string, string) error {
	r.cancels++
	return r.cancelErr
}

func domStatus(status string, filled float64) func(int) (*exchange.OrderResult, error) {
	return func(int) (*exchange.OrderResult, error) {
		return &exchange.OrderResult{Success: status == "done" || status == "cancel", Status: status, Filled: filled}, nil
	}
}

// C8: package var 변경 — t.Parallel 금지.
func withDomesticHedgeTiming(t *testing.T) {
	t.Helper()
	origWait, origBound, origInterval := domesticFillWait, domesticRequeryBound, domesticRequeryInterval
	domesticFillWait, domesticRequeryBound, domesticRequeryInterval = time.Millisecond, 30*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() {
		domesticFillWait, domesticRequeryBound, domesticRequeryInterval = origWait, origBound, origInterval
	})
}

func newDomesticHedgeTest(t *testing.T, status func(int) (*exchange.OrderResult, error)) (*CloseService, *restDomestic, *fakeCloseNotifier) {
	t.Helper()
	withDomesticHedgeTiming(t)
	kr, fr := freshOrderbooks()
	cs, fake, _ := newWalkTestService(nil, false, kr, fr)
	dom := &restDomestic{DomesticExchange: fake, fake: fake, status: status}
	cs.exchangeMgr.domesticExchanges["upbit"] = dom
	n := &fakeCloseNotifier{}
	cs.notifier = n
	return cs, dom, n
}

// futuresScript 선물 발주 결과 스크립트 + 발주 기록.
func futuresScript(result func(req *exchange.OrderRequest) (*exchange.OrderResult, error)) (*parallelFakeOverseasExchange, *[]*exchange.OrderRequest) {
	var orders []*exchange.OrderRequest
	return &parallelFakeOverseasExchange{futuresOrder: func(_ context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
		orders = append(orders, req)
		return result(req)
	}}, &orders
}

// 국내 1 BTC 매도 (quantity=1, 부분 청산), 선물 short 2 → 선물 buy.
func runDomesticHedge(cs *CloseService, futExName string, futEx exchange.OverseasExchange, factor float64) (string, error) {
	return cs.closeDomesticHedge(context.Background(), "upbit", futExName, "BTC", "BTCUSDT", factor, 1, false,
		&exchange.Position{Symbol: "BTCUSDT", Side: "short", Size: 2}, futEx, nil, "")
}

func assertUnknownAlert(t *testing.T, n *fakeCloseNotifier, exName, symbol, orderID string) {
	t.Helper()
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.msgs) != 1 || !strings.Contains(n.msgs[0], "[MANUAL]") || !strings.Contains(n.msgs[0], exName) ||
		!strings.Contains(n.msgs[0], symbol) || !strings.Contains(n.msgs[0], orderID) {
		t.Fatalf("alerts=%q, want exactly 1 [MANUAL] alert with %s/%s/%s", n.msgs, exName, symbol, orderID)
	}
}

// AC-5: 선물 Success 인데 Filled=0 → 체결 아님 → 기존 국내 rollback 경로.
func TestCloseDomesticHedge_FuturesConfirmedZero_RollsBackDomestic(t *testing.T) {
	cs, dom, _ := newDomesticHedgeTest(t, domStatus("done", 1))
	futEx, futOrders := futuresScript(func(*exchange.OrderRequest) (*exchange.OrderResult, error) {
		return &exchange.OrderResult{Success: true, OrderID: "fut-0"}, nil
	})

	msg, err := runDomesticHedge(cs, "binance", futEx, 1)

	if err == nil || strings.Contains(msg, "청산 완료") {
		t.Fatalf("confirmed 0 futures fill reported as success: msg=%q err=%v", msg, err)
	}
	if len(*futOrders) != 1 || len(dom.fake.orders) != 2 || dom.fake.orders[1].Side != "buy" {
		t.Fatalf("want 1 futures order + domestic sell and rollback buy, got fut=%d dom=%+v", len(*futOrders), dom.fake.orders)
	}
}

// AC-4/AC-5: 선물 unknown → 국내 rollback 없음, 알림 1건, 에러 sentinel, lock 없음.
func TestCloseDomesticHedge_FuturesUnknown_NoRollback(t *testing.T) {
	cs, dom, n := newDomesticHedgeTest(t, domStatus("done", 1))
	futEx, _ := futuresScript(func(*exchange.OrderRequest) (*exchange.OrderResult, error) {
		return &exchange.OrderResult{OrderID: "fut-unk-1"}, fmt.Errorf("not final after poll bound: %w", exchange.ErrOrderOutcomeUnknown)
	})

	_, err := runDomesticHedge(cs, "binance", futEx, 1)

	if !errors.Is(err, exchange.ErrOrderOutcomeUnknown) {
		t.Fatalf("err=%v, want errors.Is ErrOrderOutcomeUnknown", err)
	}
	if len(dom.fake.orders) != 1 {
		t.Fatalf("domestic orders=%d, want 1 (no rollback)", len(dom.fake.orders))
	}
	if cs.partialFillBlocked.Load() {
		t.Fatal("unknown must not set partialFillBlocked")
	}
	assertUnknownAlert(t, n, "binance", "BTCUSDT", "fut-unk-1")
}

// OD-8: 선물 부분체결 (tol 초과 부족) → rollback 없음, [MANUAL] 알림 1건, 문구/기록은 실제 체결량, status partial.
// tol 이내 부족 (step truncation) → 알림 없음, 실제 체결량 기록, status success.
func TestCloseDomesticHedge_FuturesPartialFill(t *testing.T) {
	cases := []struct {
		name       string
		futFilled  float64
		wantAlerts int
		wantStatus string
	}{
		{"below tol", 0.4, 1, "partial"},
		{"within tol", 0.995, 0, "success"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs, dom, n := newDomesticHedgeTest(t, domStatus("done", 1))
			hs, err := NewHistoryService(filepath.Join(t.TempDir(), "history.db"), zerolog.Nop())
			if err != nil {
				t.Fatalf("history: %v", err)
			}
			t.Cleanup(func() { hs.Close() })
			cs.SetHistoryService(hs)
			futEx, futOrders := futuresScript(func(*exchange.OrderRequest) (*exchange.OrderResult, error) {
				return &exchange.OrderResult{Success: true, OrderID: "fut-p1", Filled: tc.futFilled}, nil
			})

			msg, err := runDomesticHedge(cs, "binance", futEx, 1)

			if err != nil {
				t.Fatalf("err=%v", err)
			}
			if len(dom.fake.orders) != 1 || len(*futOrders) != 1 {
				t.Fatalf("domestic orders=%d futures orders=%d, want 1/1 (no rollback, no futures retry)", len(dom.fake.orders), len(*futOrders))
			}
			if want := fmt.Sprintf("선물 %.4f", tc.futFilled); !strings.Contains(msg, want) {
				t.Fatalf("msg=%q, want actual futures fill %q", msg, want)
			}
			if n.count() != tc.wantAlerts {
				t.Fatalf("alerts=%q, want %d", n.msgs, tc.wantAlerts)
			}
			if tc.wantAlerts == 1 && (!n.contains("[MANUAL]") || !n.contains("binance") || !n.contains("BTCUSDT") ||
				!n.contains("fut-p1") || !n.contains("0.6000")) {
				t.Fatalf("partial alert missing identifiers/residual: %q", n.msgs)
			}
			recs, err := hs.GetHistory(HistoryFilter{})
			if err != nil || len(recs) != 1 || recs[0].Status != tc.wantStatus || recs[0].Size != 1 {
				t.Fatalf("history=%+v err=%v, want 1 record status=%s size=1", recs, err, tc.wantStatus)
			}
		})
	}
}

// AC-6 + OD-4: 국내 확인 체결량은 종료 상태에서만 (Status 판정), 선물 = 확인 체결량/factor.
func TestCloseDomesticHedge_DomesticFillConfirmation(t *testing.T) {
	wait := &exchange.OrderResult{Status: "wait", Filled: 0.4}
	cases := []struct {
		name         string
		status       func(int) (*exchange.OrderResult, error)
		cancelErr    error
		factor       float64
		wantFutQty   float64 // 0 = 선물 발주 없음
		wantCancels  int
		wantUnknown  bool
		wantObserved string // OD-5 (NB-V1): unknown 알림/에러에 마지막 관측 체결량 (체결 보고 아님)
	}{
		{name: "terminal full fill", status: domStatus("done", 1), factor: 10, wantFutQty: 0.1},
		{name: "bithumb mapped filled", status: domStatus("filled", 1), factor: 1, wantFutQty: 1},
		{name: "non-terminal then cancel terminal", factor: 2, wantFutQty: 0.3, wantCancels: 1,
			status: func(call int) (*exchange.OrderResult, error) {
				if call == 0 {
					return wait, nil
				}
				return &exchange.OrderResult{Success: true, Status: "cancel", Filled: 0.6}, nil
			}},
		{name: "bithumb cancelled partial", status: domStatus("cancelled", 0.6), factor: 2, wantFutQty: 0.3},
		{name: "terminal only on requery poll 2", factor: 2, wantFutQty: 0.3, wantCancels: 1,
			status: func(call int) (*exchange.OrderResult, error) {
				if call < 2 {
					return wait, nil
				}
				return &exchange.OrderResult{Success: true, Status: "cancel", Filled: 0.6}, nil
			}},
		{name: "cancel then still wait", status: domStatus("wait", 0.4), factor: 1, wantCancels: 1, wantUnknown: true,
			wantObserved: "observed filled=0.4"},
		{name: "bithumb shaped success=true wait", factor: 1, wantCancels: 1, wantUnknown: true,
			status: func(int) (*exchange.OrderResult, error) {
				return &exchange.OrderResult{Success: true, Status: "wait", Filled: 1}, nil
			}},
		{name: "cancel error then requery done", cancelErr: errors.New("order_not_ready"), factor: 1, wantFutQty: 1, wantCancels: 1,
			status: func(call int) (*exchange.OrderResult, error) {
				if call == 0 {
					return wait, nil
				}
				return &exchange.OrderResult{Success: true, Status: "done", Filled: 1}, nil
			}},
		{name: "cancel error then requery error", cancelErr: errors.New("order_not_ready"), factor: 1, wantCancels: 1, wantUnknown: true,
			status: func(call int) (*exchange.OrderResult, error) {
				if call == 0 {
					return wait, nil
				}
				return nil, errors.New("http 500")
			}},
		{name: "first status query error", factor: 1, wantCancels: 1, wantUnknown: true,
			status: func(int) (*exchange.OrderResult, error) { return nil, errors.New("http 500") }},
		{name: "terminal zero fill", status: domStatus("cancel", 0), factor: 1},
		// NB-1: done/filled 인데 체결 0 은 자기모순 → 확인 불가.
		{name: "terminal done zero fill", status: domStatus("done", 0), factor: 1, wantUnknown: true},
		{name: "bithumb mapped filled zero fill", status: domStatus("filled", 0), factor: 1, wantUnknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs, dom, n := newDomesticHedgeTest(t, tc.status)
			dom.cancelErr = tc.cancelErr
			futEx, futOrders := futuresScript(func(req *exchange.OrderRequest) (*exchange.OrderResult, error) {
				return &exchange.OrderResult{Success: true, OrderID: "fut-1", Filled: req.Amount}, nil
			})

			_, err := runDomesticHedge(cs, "binance", futEx, tc.factor)

			if dom.cancels != tc.wantCancels {
				t.Fatalf("CancelOrder calls=%d, want %d", dom.cancels, tc.wantCancels)
			}
			if tc.wantFutQty == 0 {
				if len(*futOrders) != 0 {
					t.Fatalf("futures orders=%+v, want none", *futOrders)
				}
				if err == nil || !strings.Contains(err.Error(), "[MANUAL]") {
					t.Fatalf("err=%v, want [MANUAL] error", err)
				}
				if !tc.wantUnknown && !errors.Is(err, errManualClose) {
					t.Fatalf("err=%v, want confirmed-0 error wrapping errManualClose", err)
				}
			} else if err != nil || len(*futOrders) != 1 || math.Abs((*futOrders)[0].Amount-tc.wantFutQty) > 1e-9 {
				t.Fatalf("err=%v futures=%+v, want 1 order of %.4f", err, *futOrders, tc.wantFutQty)
			}
			if errors.Is(err, exchange.ErrOrderOutcomeUnknown) != tc.wantUnknown {
				t.Fatalf("err=%v, unknown=%t want %t", err, !tc.wantUnknown, tc.wantUnknown)
			}
			if tc.wantUnknown {
				assertUnknownAlert(t, n, "upbit", "BTC", "dom-1")
			}
			if tc.wantObserved != "" && (!n.contains(tc.wantObserved) || !strings.Contains(err.Error(), tc.wantObserved)) {
				t.Fatalf("alerts=%q err=%v, want last observed qty %q", n.msgs, err, tc.wantObserved)
			}
			if cs.partialFillBlocked.Load() || len(dom.fake.orders) != 1 {
				t.Fatalf("lock=%t domestic orders=%d, want no lock and only the sell", cs.partialFillBlocked.Load(), len(dom.fake.orders))
			}
		})
	}
}

// N-1: 비종료 → 취소 → 종료 부분체결 0.6 (요청 1) 이면 이후 leg 는 요청량이 아닌 실제 국내 체결량 사용 — 선물 실패 시 rollback 매수도 0.6.
func TestCloseDomesticHedge_PartialDomesticFill_RollbackUsesActualQty(t *testing.T) {
	cs, dom, _ := newDomesticHedgeTest(t, func(call int) (*exchange.OrderResult, error) {
		if call == 0 {
			return &exchange.OrderResult{Status: "wait", Filled: 0.4}, nil
		}
		return &exchange.OrderResult{Success: true, Status: "cancel", Filled: 0.6}, nil
	})
	futEx, _ := futuresScript(func(*exchange.OrderRequest) (*exchange.OrderResult, error) {
		return &exchange.OrderResult{Success: false, Message: "futures failed"}, errors.New("futures failed")
	})

	msg, _ := runDomesticHedge(cs, "binance", futEx, 1)

	if len(dom.fake.orders) != 2 || dom.fake.orders[1].Side != "buy" || math.Abs(dom.fake.orders[1].Amount-0.6) > 1e-9 {
		t.Fatalf("domestic orders=%+v, want sell + rollback buy of actual 0.6", dom.fake.orders)
	}
	if !strings.Contains(msg, "0.6000") {
		t.Fatalf("msg=%q, want actual spot qty 0.6000", msg)
	}
}

// OD-6(c): Filled 미보고 선물 거래소 (hyperliquid: resting GTC 가 Filled 0 으로 보고) 는 국내 주문 전에 [MANUAL] 거부 (양 leg 주문 0).
func TestCloseDomesticHedge_FuturesExchangeWithoutFillReport_RefusedBeforeOrders(t *testing.T) {
	for _, futExName := range []string{"okx", "kucoin", "htx", "gate", "mexc", "lighter", "hyperliquid"} {
		t.Run(futExName, func(t *testing.T) {
			cs, dom, _ := newDomesticHedgeTest(t, domStatus("done", 1))
			futEx, futOrders := futuresScript(func(req *exchange.OrderRequest) (*exchange.OrderResult, error) {
				return &exchange.OrderResult{Success: true, Filled: req.Amount}, nil
			})

			_, err := runDomesticHedge(cs, futExName, futEx, 1)

			if err == nil || !strings.Contains(err.Error(), "[MANUAL]") || !errors.Is(err, errManualClose) {
				t.Fatalf("err=%v, want [MANUAL] refusal wrapping errManualClose", err)
			}
			if len(dom.fake.orders) != 0 || len(*futOrders) != 0 {
				t.Fatalf("orders placed: domestic=%d futures=%d, want 0/0", len(dom.fake.orders), len(*futOrders))
			}
		})
	}
}

// T2.2 전달: closeOverseasHedge 반환 에러가 병렬 결과의 unknown 을 wrap → errors.Is 가능.
func TestCloseOverseasHedge_UnknownLeg_ErrorIsSentinel(t *testing.T) {
	cs := &CloseService{logger: zerolog.Nop(), notifier: &fakeCloseNotifier{}}
	spotEx := &fakeOverseasExchange{spotBalances: map[string]*exchange.Balance{"BTC": {Currency: "BTC", Total: 1, Free: 1}}}
	futEx, _ := futuresScript(func(*exchange.OrderRequest) (*exchange.OrderResult, error) {
		return &exchange.OrderResult{OrderID: "fut-unk-1"}, fmt.Errorf("not final after poll bound: %w", exchange.ErrOrderOutcomeUnknown)
	})

	_, err := cs.closeOverseasHedge(context.Background(), "bybit", "binance", "BTC", "BTCUSDT", 1, 0, true,
		&exchange.Position{Symbol: "BTCUSDT", Side: "short", Size: 1}, futEx, spotEx, nil, "")

	if !errors.Is(err, exchange.ErrOrderOutcomeUnknown) {
		t.Fatalf("err=%v, want errors.Is ErrOrderOutcomeUnknown", err)
	}
}
