package bitget

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

const (
	spotPlacePath = "/api/v2/spot/trade/place-order"
	spotQueryPath = "/api/v2/spot/trade/orderInfo"
	mixPlacePath  = "/api/v2/mix/order/place-order"
	mixQueryPath  = "/api/v2/mix/order/detail"
	placedOK      = `{"code":"00000","msg":"success","data":{"orderId":"1001","clientOid":"c1"}}`
	transportFail = "TRANSPORT-ERROR"
)

func spotQ(status, base string) string {
	return `{"code":"00000","msg":"success","data":[{"orderId":"1001","status":"` + status + `","priceAvg":"100.5","baseVolume":"` + base + `"}]}`
}

func mixQ(state, base string) string {
	return `{"code":"00000","msg":"success","data":{"orderId":"1001","state":"` + state + `","priceAvg":"100.5","baseVolume":"` + base + `"}}`
}

// fillTransport 발주는 place 로 응답하고, 조회는 script 를 순서대로 (마지막 항목 반복) 응답한다.
type fillTransport struct {
	mu      sync.Mutex
	place   string
	script  []string
	bodies  []string        // 발주 body
	queries []*http.Request // 상태조회 요청
	onQuery func(n int, r *http.Request)
}

func (f *fillTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	var body string
	switch r.URL.Path {
	case spotPlacePath, mixPlacePath:
		b, _ := io.ReadAll(r.Body)
		f.bodies = append(f.bodies, string(b))
		body = f.place
	case spotQueryPath, mixQueryPath:
		f.queries = append(f.queries, r)
		n := len(f.queries)
		body = f.script[min(n, len(f.script))-1]
		if f.onQuery != nil {
			hook := f.onQuery
			f.mu.Unlock()
			hook(n, r)
			f.mu.Lock()
		}
	default:
		f.mu.Unlock()
		return nil, fmt.Errorf("unexpected endpoint %s", r.URL.Path)
	}
	f.mu.Unlock()
	if body == transportFail {
		return nil, errors.New("connection reset")
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
}

func (f *fillTransport) queryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queries)
}

func newFillAdapter(ft *fillTransport) *Adapter {
	a := NewAdapter("fixture", "fixture", "fixture")
	a.client.client.Transport = ft
	return a
}

// setPoll 은 package var 를 바꾸므로 이 파일의 테스트는 t.Parallel 을 쓰지 않는다 (C8).
func setPoll(t *testing.T, interval, timeout time.Duration) {
	oldI, oldT := fillPollInterval, fillPollTimeout
	fillPollInterval, fillPollTimeout = interval, timeout
	t.Cleanup(func() { fillPollInterval, fillPollTimeout = oldI, oldT })
}

func limitReq(tif string) *exchange.OrderRequest {
	return &exchange.OrderRequest{Symbol: "BTC", Side: "sell", OrderType: exchange.OrderTypeLimit, Amount: 0.5, Price: 100, TimeInForce: tif}
}

func place(a *Adapter, spot bool, ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	if spot {
		return a.PlaceSpotOrder(ctx, req)
	}
	return a.PlaceFuturesOrder(ctx, req)
}

func assertUnknown(t *testing.T, res *exchange.OrderResult, err error) {
	t.Helper()
	if !errors.Is(err, exchange.ErrOrderOutcomeUnknown) {
		t.Fatalf("want ErrOrderOutcomeUnknown, got %v", err)
	}
	if !strings.Contains(err.Error(), "1001") {
		t.Fatalf("error must contain orderId: %v", err)
	}
	if res == nil || res.OrderID != "1001" || res.Success || res.Filled != 0 {
		t.Fatalf("unknown result must keep OrderID with Success=false Filled=0: %+v", res)
	}
}

// AC-3: 발주 후 상태조회 bounded poll → 종료 상태면 Filled=baseVolume, 아니면 sentinel.
func TestPlaceOrderFillPoll(t *testing.T) {
	cases := []struct {
		name        string
		spot        bool
		script      []string
		wantFilled  float64
		wantStatus  string
		wantUnknown bool
		minQueries  int
	}{
		{"spot immediate filled", true, []string{spotQ("filled", "0.5")}, 0.5, "filled", false, 1},
		{"mix immediate filled", false, []string{mixQ("filled", "0.5")}, 0.5, "filled", false, 1},
		{"spot live then partially_filled then filled", true, []string{spotQ("live", "0"), spotQ("partially_filled", "0.2"), spotQ("filled", "0.5")}, 0.5, "filled", false, 3},
		{"mix canceled with partial baseVolume", false, []string{mixQ("canceled", "0.3")}, 0.3, "canceled", false, 1},
		{"spot cancelled with partial baseVolume", true, []string{spotQ("cancelled", "0.3")}, 0.3, "cancelled", false, 1},
		{"spot cancelled zero is confirmed not unknown", true, []string{spotQ("cancelled", "0")}, 0, "cancelled", false, 1},
		{"mix canceled zero is confirmed not unknown", false, []string{mixQ("canceled", "0")}, 0, "canceled", false, 1},
		{"spot pending through bound", true, []string{spotQ("partially_filled", "0.2")}, 0, "", true, 2},
		{"mix pending through bound", false, []string{mixQ("live", "0")}, 0, "", true, 2},
		{"spot query code error through bound", true, []string{`{"code":"43001","msg":"order does not exist","data":null}`}, 0, "", true, 2},
		{"mix query code error through bound", false, []string{`{"code":"40109","msg":"order not found","data":null}`}, 0, "", true, 2},
		{"spot query transport error through bound", true, []string{transportFail}, 0, "", true, 2},
		{"spot empty data through bound", true, []string{`{"code":"00000","msg":"success","data":[]}`}, 0, "", true, 2},
		{"spot not found then filled", true, []string{`{"code":"00000","msg":"success","data":[]}`, spotQ("filled", "0.5")}, 0.5, "filled", false, 2},
		{"spot filled unparsable baseVolume through bound", true, []string{spotQ("filled", "abc")}, 0, "", true, 2},
		{"spot filled empty baseVolume through bound", true, []string{spotQ("filled", "")}, 0, "", true, 2},
		{"mix filled unparsable baseVolume through bound", false, []string{mixQ("filled", "abc")}, 0, "", true, 2},
		{"mix filled empty baseVolume through bound", false, []string{mixQ("filled", "")}, 0, "", true, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setPoll(t, time.Millisecond, 40*time.Millisecond)
			ft := &fillTransport{place: placedOK, script: tc.script}
			res, err := place(newFillAdapter(ft), tc.spot, context.Background(), limitReq(""))
			if tc.wantUnknown {
				assertUnknown(t, res, err)
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !res.Success || res.OrderID != "1001" || res.Filled != tc.wantFilled || res.Status != tc.wantStatus || res.AvgPrice != 100.5 {
					t.Fatalf("want Success Filled=%v Status=%s AvgPrice=100.5, got %+v", tc.wantFilled, tc.wantStatus, res)
				}
			}
			if n := ft.queryCount(); n < tc.minQueries {
				t.Fatalf("queries=%d want >=%d", n, tc.minQueries)
			}
		})
	}
}

// 조회 요청 파라미터 (G1): spot orderId; mix symbol + productType + orderId.
func TestPlaceOrderFillQueryParams(t *testing.T) {
	setPoll(t, time.Millisecond, 40*time.Millisecond)
	ft := &fillTransport{place: placedOK, script: []string{spotQ("filled", "0.5")}}
	if _, err := newFillAdapter(ft).PlaceSpotOrder(context.Background(), limitReq("")); err != nil {
		t.Fatal(err)
	}
	if len(ft.queries) == 0 || ft.queries[0].URL.Query().Get("orderId") != "1001" {
		t.Fatalf("spot query must carry orderId=1001: %v", ft.queries)
	}

	ft = &fillTransport{place: placedOK, script: []string{mixQ("filled", "0.5")}}
	if _, err := newFillAdapter(ft).PlaceFuturesOrder(context.Background(), limitReq("")); err != nil {
		t.Fatal(err)
	}
	if len(ft.queries) == 0 {
		t.Fatal("mix order detail not queried")
	}
	if q := ft.queries[0].URL.Query(); q.Get("symbol") != "BTCUSDT" || q.Get("productType") != "USDT-FUTURES" || q.Get("orderId") != "1001" {
		t.Fatalf("mix query params: %v", q)
	}
}

// C4: poll 중 ctx cancel → 다음 간격을 기다리지 않고 반환, 추가 조회 없음, sentinel.
func TestPlaceOrderFillContextCancelledMidPoll(t *testing.T) {
	setPoll(t, time.Second, 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ft := &fillTransport{place: placedOK, script: []string{spotQ("live", "0")}}
	ft.onQuery = func(n int, _ *http.Request) { time.AfterFunc(20*time.Millisecond, cancel) }
	start := time.Now()
	res, err := newFillAdapter(ft).PlaceSpotOrder(ctx, limitReq(""))
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("did not return promptly after cancel: %v", elapsed)
	}
	assertUnknown(t, res, err)
	if n := ft.queryCount(); n != 1 {
		t.Fatalf("queries after cancel: %d want 1", n)
	}
}

// C4: 조회가 hang 해도 ctx deadline 직후 반환 (10 s client timeout 대기 안 함).
func TestPlaceOrderFillHangingQueryHonoursDeadline(t *testing.T) {
	for _, spot := range []bool{true, false} {
		t.Run(fmt.Sprintf("spot=%v", spot), func(t *testing.T) {
			setPoll(t, 250*time.Millisecond, 5*time.Second)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			ft := &fillTransport{place: placedOK, script: []string{spotQ("live", "0")}}
			if !spot {
				ft.script = []string{mixQ("live", "0")}
			}
			ft.onQuery = func(_ int, r *http.Request) { <-r.Context().Done() }
			start := time.Now()
			res, err := place(newFillAdapter(ft), spot, ctx, limitReq(""))
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("hanging query not bounded by ctx deadline: %v", elapsed)
			}
			assertUnknown(t, res, err)
		})
	}
}

// 발주 자체 실패 → 기존 plain error (sentinel 아님), 조회 0회.
func TestPlaceOrderFillPlacementFailure(t *testing.T) {
	setPoll(t, time.Millisecond, 40*time.Millisecond)
	for _, spot := range []bool{true, false} {
		ft := &fillTransport{place: `{"code":"43012","msg":"Insufficient balance","data":null}`, script: []string{spotQ("filled", "0.5")}}
		res, err := place(newFillAdapter(ft), spot, context.Background(), limitReq(""))
		if err == nil || errors.Is(err, exchange.ErrOrderOutcomeUnknown) || res == nil || res.Success {
			t.Fatalf("spot=%v: want plain placement error, got %+v %v", spot, res, err)
		}
		if n := ft.queryCount(); n != 0 {
			t.Fatalf("spot=%v: queries=%d want 0", spot, n)
		}
	}
}

// D3: limit 주문 TimeInForce → G1 force 값, 미지원 값은 발주 전 에러 (HTTP 0).
func TestPlaceOrderForceMapping(t *testing.T) {
	setPoll(t, time.Millisecond, 40*time.Millisecond)
	for _, spot := range []bool{true, false} {
		for tif, want := range map[string]string{"": "gtc", "GTC": "gtc", "IOC": "ioc", "FOK": "fok"} {
			final := spotQ("filled", "0.5")
			if !spot {
				final = mixQ("filled", "0.5")
			}
			ft := &fillTransport{place: placedOK, script: []string{final}}
			if _, err := place(newFillAdapter(ft), spot, context.Background(), limitReq(tif)); err != nil {
				t.Fatalf("spot=%v tif=%q: %v", spot, tif, err)
			}
			if len(ft.bodies) != 1 || !strings.Contains(ft.bodies[0], `"force":"`+want+`"`) {
				t.Fatalf("spot=%v tif=%q: want force %s in %v", spot, tif, want, ft.bodies)
			}
		}

		calls := 0
		a := NewAdapter("fixture", "fixture", "fixture")
		a.client.client.Transport = positionsTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			return nil, errors.New("must not send")
		})
		if _, err := place(a, spot, context.Background(), limitReq("GTX")); err == nil || calls != 0 {
			t.Fatalf("spot=%v: unsupported TimeInForce must fail before send (err=%v calls=%d)", spot, err, calls)
		}
	}
}
