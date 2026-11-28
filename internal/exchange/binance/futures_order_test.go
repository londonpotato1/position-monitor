package binance

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

// orderFixture 발주 요청 body 를 기록하고 고정 응답을 돌려준다. exchangeInfo 는 stepSize 1 로 응답.
func orderFixture(t *testing.T, orderPath, response string, sent *url.Values) displayTransport {
	return func(r *http.Request) (*http.Response, error) {
		body := `{"symbols":[{"symbol":"1000PEPEUSDT","filters":[{"filterType":"LOT_SIZE","stepSize":"1"}]}]}`
		switch r.URL.Path {
		case "/fapi/v1/exchangeInfo":
		case orderPath:
			raw, _ := io.ReadAll(r.Body)
			*sent, _ = url.ParseQuery(string(raw))
			body = response
		default:
			t.Fatalf("unexpected endpoint %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	}
}

// AC-1: 선물 발주는 RESULT 를 요청하고, 최종 상태의 executedQty 를 Filled 로 보고한다.
func TestFuturesOrderResult(t *testing.T) {
	cases := []struct {
		name, status, executedQty string
		tif                       string
		filled                    float64
	}{
		{"market filled", "FILLED", "12.5", "", 12.5},
		{"ioc expired zero", "EXPIRED", "0", exchange.TimeInForceIOC, 0},
		{"ioc expired partial", "EXPIRED", "3", exchange.TimeInForceIOC, 3},
		{"fok expired zero", "EXPIRED", "0", exchange.TimeInForceFOK, 0},
		{"canceled partial", "CANCELED", "4", "", 4},
		{"rejected zero", "REJECTED", "0", "", 0},
		{"expired in match zero", "EXPIRED_IN_MATCH", "0", exchange.TimeInForceIOC, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sent url.Values
			c := NewClient("fixture", "fixture")
			c.client.Transport = orderFixture(t, "/fapi/v1/order", `{"orderId":777,"symbol":"TESTUSDT","side":"SELL","origQty":"12.5","executedQty":"`+tc.executedQty+`","price":"0","avgPrice":"1.23","status":"`+tc.status+`"}`, &sent)
			req := &exchange.OrderRequest{Symbol: "TESTUSDT", Side: "sell", OrderType: exchange.OrderTypeMarket, Amount: 12.5, ReduceOnly: true}
			if tc.tif != "" {
				req.OrderType, req.Price, req.TimeInForce = exchange.OrderTypeLimit, 1.2, tc.tif
			}
			res, err := c.PlaceFuturesOrder(context.Background(), req)
			if got := sent.Get("newOrderRespType"); got != "RESULT" {
				t.Fatalf("newOrderRespType=%q, want RESULT", got)
			}
			if got := sent.Get("timeInForce"); tc.tif != "" && got != tc.tif {
				t.Fatalf("timeInForce=%q, want %s", got, tc.tif)
			}
			if err != nil || !res.Success || res.Filled != tc.filled || res.AvgPrice != 1.23 || res.OrderID != "777" || res.Status != tc.status {
				t.Fatalf("got %+v err=%v, want Success Filled=%v", res, err, tc.filled)
			}
		})
	}
}

// AC-1/C1: RESULT 인데 비종료 상태면 체결 결과 확인 불가 → sentinel + orderId, Filled 는 보고하지 않는다 (OD-5).
func TestFuturesOrderNonTerminalIsUnknown(t *testing.T) {
	for _, status := range []string{"NEW", "PARTIALLY_FILLED"} {
		t.Run(status, func(t *testing.T) {
			var sent url.Values
			c := NewClient("fixture", "fixture")
			c.client.Transport = orderFixture(t, "/fapi/v1/order", `{"orderId":9876543,"symbol":"TESTUSDT","side":"BUY","origQty":"10","executedQty":"4","price":"0","avgPrice":"1.5","status":"`+status+`"}`, &sent)
			res, err := c.PlaceFuturesOrder(context.Background(), &exchange.OrderRequest{Symbol: "TESTUSDT", Side: "buy", OrderType: exchange.OrderTypeMarket, Amount: 10})
			if !errors.Is(err, exchange.ErrOrderOutcomeUnknown) || !strings.Contains(err.Error(), "9876543") {
				t.Fatalf("err=%v, want ErrOrderOutcomeUnknown with orderId", err)
			}
			if res == nil || res.OrderID != "9876543" || res.Success || res.Filled != 0 {
				t.Fatalf("result=%+v, want OrderID kept, Success=false, Filled=0", res)
			}
		})
	}
}

// C6: 1000x 심볼은 선물 단위로 발주하지만 결과는 요청 (현물) 단위로 돌려준다.
func TestFuturesOrderScaledSymbolReturnsRequestUnits(t *testing.T) {
	var sent url.Values
	a := NewAdapter("fixture", "fixture")
	a.client.client.Transport = orderFixture(t, "/fapi/v1/order", `{"orderId":1,"symbol":"1000PEPEUSDT","side":"SELL","origQty":"5","executedQty":"5","price":"0","avgPrice":"12","status":"FILLED"}`, &sent)
	res, err := a.PlaceFuturesOrder(context.Background(), &exchange.OrderRequest{Symbol: "PEPE", Side: "sell", OrderType: exchange.OrderTypeMarket, Amount: 5000, ReduceOnly: true})
	if err != nil || sent.Get("quantity") != "5" || sent.Get("symbol") != "1000PEPEUSDT" {
		t.Fatalf("order sent %v err=%v, want 5 x 1000PEPEUSDT", sent, err)
	}
	if res.Filled != 5000 || res.Amount != 5000 || res.AvgPrice != 0.012 {
		t.Fatalf("result=%+v, want Filled=Amount=5000 AvgPrice=0.012", res)
	}
}

// AC-7: 현물 발주 요청/결과 무변경 (기본 FULL 응답 그대로 사용, newOrderRespType 미전송).
func TestSpotOrderUnchanged(t *testing.T) {
	var sent url.Values
	c := NewClient("fixture", "fixture")
	c.client.Transport = orderFixture(t, "/api/v3/order", `{"orderId":55,"symbol":"TESTUSDT","side":"BUY","origQty":"10","executedQty":"10","price":"0","status":"FILLED"}`, &sent)
	res, err := c.PlaceSpotOrder(context.Background(), &exchange.OrderRequest{Symbol: "TESTUSDT", Side: "buy", OrderType: exchange.OrderTypeMarket, Amount: 10})
	if sent.Has("newOrderRespType") {
		t.Fatalf("spot request changed: %v", sent)
	}
	if err != nil || !res.Success || res.Filled != 10 || res.OrderID != "55" || res.Status != "FILLED" {
		t.Fatalf("spot result changed: %+v err=%v", res, err)
	}
}
