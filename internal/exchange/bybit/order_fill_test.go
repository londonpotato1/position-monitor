package bybit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

// 이 파일의 테스트는 poll package var 를 바꾸므로 t.Parallel 금지 (C8).

const placeOK = `{"retCode":0,"retMsg":"OK","result":{"orderId":"oid-1","orderLinkId":""}}`
const emptyList = `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[]}}`

func realtime(status, cumExecQty, avgPrice string) string {
	return fmt.Sprintf(`{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[`+
		`{"orderId":"oid-1","symbol":"BTCUSDT","orderStatus":"%s","cumExecQty":"%s","avgPrice":"%s","leavesQty":"0"}]}}`,
		status, cumExecQty, avgPrice)
}

// fillScript /v5/order/create 에 placeBody, /v5/order/realtime 에 queryBodies 를 순서대로 (마지막 반복) 응답.
// "HTTP500" = HTTP 500, "HANG" = 요청 ctx 가 끝날 때까지 대기.
type fillScript struct {
	mu      sync.Mutex
	queries int
	params  url.Values
}

func (s *fillScript) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queries
}

func newFillAdapter(t *testing.T, placeBody string, queryBodies ...string) (*Adapter, *fillScript) {
	t.Helper()
	s := &fillScript{}
	a := NewAdapter("fixture-key", "fixture-secret")
	a.qtyStepCache.Store("BTCUSDT:spot", 0.000001)
	a.qtyStepCache.Store("BTCUSDT:linear", 0.001)
	a.qtyStepCache.Store("1000PEPEUSDT:linear", 1.0)
	a.client.client.Transport = liqTransport(func(r *http.Request) (*http.Response, error) {
		var body string
		switch r.URL.Path {
		case "/v5/order/create":
			body = placeBody
		case "/v5/order/realtime":
			s.mu.Lock()
			body = queryBodies[min(s.queries, len(queryBodies)-1)]
			s.queries++
			s.params = r.URL.Query()
			s.mu.Unlock()
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			return nil, errors.New("unexpected endpoint")
		}
		status := 200
		switch body {
		case "HTTP500":
			status, body = 500, `{"retCode":10016,"retMsg":"server error"}`
		case "HANG":
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	return a, s
}

func setPoll(t *testing.T, interval, bound time.Duration) {
	t.Helper()
	oldI, oldB := orderPollInterval, orderPollBound
	orderPollInterval, orderPollBound = interval, bound
	t.Cleanup(func() { orderPollInterval, orderPollBound = oldI, oldB })
}

func placeLeg(ctx context.Context, a *Adapter, category, symbol string, amount float64) (*exchange.OrderResult, error) {
	req := &exchange.OrderRequest{Symbol: symbol, Side: "sell", OrderType: exchange.OrderTypeMarket, Amount: amount}
	if category == "spot" {
		return a.PlaceSpotOrder(ctx, req)
	}
	req.ReduceOnly = true
	return a.PlaceFuturesOrder(ctx, req)
}

// AC-2 / C2 / C3: 조회 시퀀스별 final → Filled=cumExecQty, 그 외 → unknown sentinel (C1, OD-5).
func TestPlaceOrderFillPoll(t *testing.T) {
	cases := []struct {
		name       string
		category   string
		queries    []string
		unknown    bool
		wantFilled float64
		wantAvg    float64
		wantStatus string
		wantQ      int // 정확한 조회 횟수 (0 = unknown 케이스: ≥2 확인)
	}{
		{"spot immediate Filled", "spot", []string{realtime("Filled", "0.5", "65000.5")}, false, 0.5, 65000.5, "Filled", 1},
		{"linear immediate Filled", "linear", []string{realtime("Filled", "0.5", "65000.5")}, false, 0.5, 65000.5, "Filled", 1},
		{"linear New then PartiallyFilled then Filled", "linear",
			[]string{realtime("New", "0", ""), realtime("PartiallyFilled", "0.2", "65000"), realtime("Filled", "0.5", "65001")},
			false, 0.5, 65001, "Filled", 3},
		{"linear Cancelled with executed qty", "linear", []string{realtime("Cancelled", "0.3", "65000")}, false, 0.3, 65000, "Cancelled", 1},
		{"spot PartiallyFilledCanceled", "spot", []string{realtime("PartiallyFilledCanceled", "0.3", "65000")}, false, 0.3, 65000, "PartiallyFilledCanceled", 1},
		{"linear Cancelled zero is confirmed not unknown", "linear", []string{realtime("Cancelled", "0", "")}, false, 0, 0, "Cancelled", 1},
		{"spot Rejected", "spot", []string{realtime("Rejected", "0", "")}, false, 0, 0, "Rejected", 1},
		{"not found then Filled", "linear", []string{emptyList, realtime("Filled", "0.5", "65000")}, false, 0.5, 65000, "Filled", 2},
		{"pending through bound", "linear", []string{realtime("PartiallyFilled", "0.2", "65000")}, true, 0, 0, "", 0},
		{"HTTP error through bound", "spot", []string{"HTTP500"}, true, 0, 0, "", 0},
		{"retCode error through bound", "linear", []string{`{"retCode":10002,"retMsg":"invalid request","result":{}}`}, true, 0, 0, "", 0},
		{"empty list through bound", "spot", []string{emptyList}, true, 0, 0, "", 0},
		{"conditional Untriggered through bound", "linear", []string{realtime("Untriggered", "0", "")}, true, 0, 0, "", 0},
		{"conditional Triggered through bound", "linear", []string{realtime("Triggered", "0", "")}, true, 0, 0, "", 0},
		{"conditional Deactivated through bound", "spot", []string{realtime("Deactivated", "0", "")}, true, 0, 0, "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setPoll(t, 5*time.Millisecond, 60*time.Millisecond)
			a, s := newFillAdapter(t, placeOK, tc.queries...)

			start := time.Now()
			res, err := placeLeg(context.Background(), a, tc.category, "BTC", 0.5)
			elapsed := time.Since(start)

			if s.count() > 0 {
				s.mu.Lock()
				p := s.params
				s.mu.Unlock()
				if p.Get("orderId") != "oid-1" || p.Get("category") != tc.category || p.Get("symbol") != "BTCUSDT" {
					t.Fatalf("query params = %v, want orderId=oid-1 category=%s symbol=BTCUSDT", p, tc.category)
				}
			}

			if tc.unknown {
				if !errors.Is(err, exchange.ErrOrderOutcomeUnknown) {
					t.Fatalf("err = %v, want ErrOrderOutcomeUnknown", err)
				}
				if !strings.Contains(err.Error(), "oid-1") || strings.Contains(err.Error(), "fixture-") {
					t.Fatalf("err text must contain orderId and no credentials: %q", err.Error())
				}
				if res == nil || res.OrderID != "oid-1" || res.Success || res.Filled != 0 {
					t.Fatalf("unknown result = %+v, want OrderID=oid-1 Success=false Filled=0", res)
				}
				if s.count() < 2 {
					t.Fatalf("queries = %d, want polling (>=2)", s.count())
				}
				if elapsed > 500*time.Millisecond {
					t.Fatalf("elapsed %v exceeds bound", elapsed)
				}
				return
			}

			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if !res.Success || res.OrderID != "oid-1" || res.Filled != tc.wantFilled || res.AvgPrice != tc.wantAvg || res.Status != tc.wantStatus {
				t.Fatalf("res = %+v, want Success Filled=%v AvgPrice=%v Status=%s", res, tc.wantFilled, tc.wantAvg, tc.wantStatus)
			}
			if s.count() != tc.wantQ {
				t.Fatalf("queries = %d, want %d", s.count(), tc.wantQ)
			}
		})
	}
}

// C4/C5: poll 중 ctx cancel → 다음 간격을 기다리지 않고 반환, 추가 조회 없음, sentinel.
func TestPlaceOrderFillPollCtxCancel(t *testing.T) {
	setPoll(t, 300*time.Millisecond, 2*time.Second)
	a, s := newFillAdapter(t, placeOK, realtime("New", "0", ""))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)

	start := time.Now()
	res, err := placeLeg(ctx, a, "linear", "BTC", 0.5)
	elapsed := time.Since(start)

	if !errors.Is(err, exchange.ErrOrderOutcomeUnknown) || res == nil || res.OrderID != "oid-1" || res.Filled != 0 || res.Success {
		t.Fatalf("res=%+v err=%v, want unknown with OrderID", res, err)
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("elapsed %v, want return right after cancel (< interval)", elapsed)
	}
	if s.count() != 1 {
		t.Fatalf("queries = %d, want 1 (no query after cancel)", s.count())
	}
}

// C4: 조회가 hang 해도 ctx deadline 직후 반환 (10 s client timeout 대기 안 함).
func TestPlaceOrderFillPollHangingQueryHonorsDeadline(t *testing.T) {
	setPoll(t, 250*time.Millisecond, 2*time.Second)
	a, _ := newFillAdapter(t, placeOK, "HANG")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	res, err := placeLeg(ctx, a, "spot", "BTC", 0.5)
	elapsed := time.Since(start)

	if !errors.Is(err, exchange.ErrOrderOutcomeUnknown) || res == nil || res.OrderID != "oid-1" || res.Filled != 0 || res.Success {
		t.Fatalf("res=%+v err=%v, want unknown with OrderID", res, err)
	}
	if elapsed > 600*time.Millisecond {
		t.Fatalf("elapsed %v, want return right after ctx deadline", elapsed)
	}
}

// 발주 자체 실패 (HEDGE mode 메시지 포함) → 기존 plain error, 조회 0회.
func TestPlaceOrderFailureNoQuery(t *testing.T) {
	cases := []struct{ name, category, body string }{
		{"spot order error", "spot", `{"retCode":170131,"retMsg":"Insufficient balance.","result":{}}`},
		{"linear order error", "linear", `{"retCode":110007,"retMsg":"ab not enough for new order","result":{}}`},
		{"linear hedge mode", "linear", `{"retCode":10001,"retMsg":"position idx not match position mode","result":{}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setPoll(t, 5*time.Millisecond, 60*time.Millisecond)
			a, s := newFillAdapter(t, tc.body, realtime("Filled", "0.5", "65000"))

			_, err := placeLeg(context.Background(), a, tc.category, "BTC", 0.5)
			if err == nil || errors.Is(err, exchange.ErrOrderOutcomeUnknown) {
				t.Fatalf("err = %v, want plain placement error", err)
			}
			if s.count() != 0 {
				t.Fatalf("queries = %d, want 0", s.count())
			}
		})
	}
}

// C6: 1000x 분기 → Filled 는 요청 (현물) 단위, AvgPrice 는 현물 가격 단위.
func TestPlaceFuturesOrderFill1000x(t *testing.T) {
	setPoll(t, 5*time.Millisecond, 60*time.Millisecond)
	a, s := newFillAdapter(t, placeOK, realtime("Filled", "12", "0.0125"))

	res, err := placeLeg(context.Background(), a, "linear", "PEPE", 12000)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Filled != 12000 || res.AvgPrice != 0.0125/1000 || res.Amount != 12000 {
		t.Fatalf("res = %+v, want Filled=12000 AvgPrice=%v Amount=12000", res, 0.0125/1000)
	}
	s.mu.Lock()
	sym := s.params.Get("symbol")
	s.mu.Unlock()
	if sym != "1000PEPEUSDT" {
		t.Fatalf("query symbol = %q, want 1000PEPEUSDT", sym)
	}
}
