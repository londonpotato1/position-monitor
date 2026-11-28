package upbit

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// T3.4: 한 번의 /v1/ticker/all?quote_currencies=KRW 요청, 응답 순서와 무관하게 market 으로 매핑.
func TestGetKRWPricesOneRequestByMarket(t *testing.T) {
	a := NewAdapter("", "")
	var urls []string
	a.client.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		urls = append(urls, r.URL.String())
		body := `[{"market":"KRW-XRP","trade_price":800,"timestamp":1},` +
			`{"market":"KRW-ETH","trade_price":5000000,"timestamp":1},` +
			`{"market":"KRW-BTC","trade_price":100000000,"timestamp":1}]`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})

	prices, err := a.GetKRWPrices(t.Context())
	if err != nil {
		t.Fatalf("GetKRWPrices: %v", err)
	}
	if len(urls) != 1 || urls[0] != "https://api.upbit.com/v1/ticker/all?quote_currencies=KRW" {
		t.Fatalf("requests = %v, want exactly one to /v1/ticker/all?quote_currencies=KRW", urls)
	}
	if prices["BTC"] != 100000000 || prices["ETH"] != 5000000 || prices["XRP"] != 800 {
		t.Fatalf("prices = %v", prices)
	}
}
