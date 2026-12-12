package upbit

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// T3.4: 한 번의 /v1/ticker/all?quote_currencies=KRW,BTC 요청, 응답 순서와 무관하게 market 으로 매핑.
// 원화 마켓 없는 BTC 마켓 전용 코인(INIT)은 BTC 가격 × KRW-BTC 로 원화 환산, 원화 마켓 있으면 원화 가격 우선.
func TestGetKRWPricesOneRequestByMarket(t *testing.T) {
	a := NewAdapter("", "")
	var urls []string
	a.client.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		urls = append(urls, r.URL.String())
		body := `[{"market":"BTC-INIT","trade_price":0.000002,"timestamp":1},` +
			`{"market":"BTC-XRP","trade_price":0.0000099,"timestamp":1},` +
			`{"market":"KRW-XRP","trade_price":800,"timestamp":1},` +
			`{"market":"KRW-ETH","trade_price":5000000,"timestamp":1},` +
			`{"market":"KRW-BTC","trade_price":100000000,"timestamp":1}]`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})

	prices, err := a.GetKRWPrices(t.Context())
	if err != nil {
		t.Fatalf("GetKRWPrices: %v", err)
	}
	if len(urls) != 1 || urls[0] != "https://api.upbit.com/v1/ticker/all?quote_currencies=KRW,BTC" {
		t.Fatalf("requests = %v, want exactly one to /v1/ticker/all?quote_currencies=KRW,BTC", urls)
	}
	if prices["BTC"] != 100000000 || prices["ETH"] != 5000000 || prices["XRP"] != 800 || prices["INIT"] != 200 {
		t.Fatalf("prices = %v", prices)
	}
}
