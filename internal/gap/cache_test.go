package gap

import (
	"testing"
	"time"
)

// 수신 지연(로컬 수신 - 거래소 시각)이 maxFeedLag 를 넘는 데이터는 fresh 가 아니다.
func TestGetFreshRejectsFeedLag(t *testing.T) {
	cases := []struct {
		name string
		ts   time.Time
		want bool
	}{
		{"lag 4s accepted", time.Now().Add(-4 * time.Second), true},
		{"lag 6s rejected", time.Now().Add(-6 * time.Second), false},
		{"no exchange time accepted", time.Time{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pc := NewPriceCache()
			pc.Set("binance", "BTC", MarketFutures, 100, 101, tc.ts)
			if _, _, ok := pc.GetFresh("binance", "BTC", MarketFutures); ok != tc.want {
				t.Fatalf("price GetFresh ok = %v, want %v", ok, tc.want)
			}

			oc := NewOrderbookCache()
			oc.Set("binance", "BTC", MarketFutures, [][2]float64{{100, 1}}, [][2]float64{{101, 1}}, tc.ts)
			if _, _, ok := oc.GetFresh("binance", "BTC", MarketFutures); ok != tc.want {
				t.Fatalf("orderbook GetFresh ok = %v, want %v", ok, tc.want)
			}
		})
	}
}
