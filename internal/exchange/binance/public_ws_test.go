package binance

import (
	"testing"
	"time"

	"github.com/londonpotato1/position-monitor/internal/gap"
)

// 선물 depth20 은 b/a + E 로 온다 (bids/asks 아님) — 거래소 이벤트 시각이 ts 로 가야 한다.
func TestHandleDepthFutures(t *testing.T) {
	c := NewPublicWSClient()
	var gotCoin string
	var gotBids, gotAsks [][2]float64
	var gotTs time.Time
	c.SetOnOrderbook(func(symbol string, _ gap.MarketType, bids, asks [][2]float64, ts time.Time) {
		gotCoin, gotBids, gotAsks, gotTs = symbol, bids, asks, ts
	})

	payload := `{"e":"depthUpdate","E":1571889248277,"T":1571889248276,"s":"BTCUSDT","U":390497796,"u":390497878,"pu":390497794,` +
		`"b":[["7403.89","0.002"],["7403.90","3.906"]],"a":[["7405.96","3.340"],["7406.63","4.525"]]}`
	c.handleDepth([]byte(payload), "btcusdt@depth20@100ms", "futures", gap.MarketFutures)

	if gotCoin != "BTC" || len(gotBids) != 2 || len(gotAsks) != 2 {
		t.Fatalf("futures depth not parsed: coin=%q bids=%v asks=%v", gotCoin, gotBids, gotAsks)
	}
	if gotBids[0] != [2]float64{7403.89, 0.002} || gotAsks[0] != [2]float64{7405.96, 3.340} {
		t.Fatalf("wrong levels: bids=%v asks=%v", gotBids, gotAsks)
	}
	if !gotTs.Equal(time.UnixMilli(1571889248277)) {
		t.Fatalf("ts = %v, want event time E", gotTs)
	}
}

// 현물 depth20 은 이벤트 시각이 없다 — 기존 bids/asks 파싱 + 로컬 시각 폴백.
func TestHandleDepthSpotFallsBackToNow(t *testing.T) {
	c := NewPublicWSClient()
	var gotBids [][2]float64
	var gotTs time.Time
	c.SetOnOrderbook(func(_ string, _ gap.MarketType, bids, _ [][2]float64, ts time.Time) {
		gotBids, gotTs = bids, ts
	})

	before := time.Now()
	c.handleDepth([]byte(`{"lastUpdateId":160,"bids":[["0.0024","10"]],"asks":[["0.0026","100"]]}`),
		"bnbusdt@depth20@100ms", "spot", gap.MarketSpot)

	if len(gotBids) != 1 {
		t.Fatalf("spot depth not parsed: bids=%v", gotBids)
	}
	if gotTs.Before(before) || gotTs.After(time.Now()) {
		t.Fatalf("ts = %v, want local now", gotTs)
	}
}

// 선물 bookTicker 는 E 를 ts 로, B/A(수량) 가 b/a(가격) 를 덮어쓰지 않아야 한다.
func TestHandleBookTickerFuturesEventTime(t *testing.T) {
	c := NewPublicWSClient()
	var gotBid, gotAsk float64
	var gotTs time.Time
	c.SetOnTicker(func(_ string, _ gap.MarketType, bid, ask float64, ts time.Time) {
		gotBid, gotAsk, gotTs = bid, ask, ts
	})

	c.handleBookTicker([]byte(`{"e":"bookTicker","u":400900217,"E":1568014460893,"T":1568014460891,"s":"BNBUSDT",`+
		`"b":"25.35190000","B":"31.21000000","a":"25.36520000","A":"40.66000000"}`), gap.MarketFutures)

	if gotBid != 25.3519 || gotAsk != 25.3652 {
		t.Fatalf("bid/ask = %v/%v, want 25.3519/25.3652", gotBid, gotAsk)
	}
	if !gotTs.Equal(time.UnixMilli(1568014460893)) {
		t.Fatalf("ts = %v, want event time E", gotTs)
	}
}
