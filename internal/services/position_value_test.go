package services

import (
	"math"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestFillSpotValuesDomesticPnl(t *testing.T) {
	pc := NewPositionCache(nil, 0, zerolog.Nop())
	now := time.Now()
	pc.priceCache = map[string]usdPriceEntry{
		// 현재가 1,500원, 환율 1,500 → 1 USD
		"bithumb|ZETA": {price: 1, krwPrice: 1500, usdtKRW: 1500, at: now},
		// 평균 매수가를 모르는 국내 코인
		"bithumb|KAIA": {price: 1, krwPrice: 1500, usdtKRW: 1500, at: now},
		// 해외 현물: KRW 정보 없음
		"binance|BTC": {price: 100000, at: now},
	}
	pc.avgBuyKRW = map[string]float64{"bithumb|ZETA": 1200, "bithumb|KAIA": 0}

	resp := HedgedPositionsResponse{
		Pairs: []HedgedPositionPair{{
			PairType: "spot_futures",
			SpotLeg:  &HedgedPositionLeg{Exchange: "bithumb", MarketType: "spot", Symbol: "ZETA", Size: 3000},
		}, {
			PairType: "spot_futures",
			SpotLeg:  &HedgedPositionLeg{Exchange: "binance", MarketType: "spot", Symbol: "BTC", Size: 1},
		}},
		Unmatched: []HedgedPositionLeg{
			{Exchange: "bithumb", MarketType: "spot", Symbol: "KAIA", Size: 10},
		},
	}
	pc.fillSpotValues(&resp)

	// (1500-1200) * 3000 / 1500 = 600
	z := resp.Pairs[0].SpotLeg
	if z.SpotPnlUSD == nil || math.Abs(*z.SpotPnlUSD-600) > 1e-9 {
		t.Errorf("ZETA 현물 PnL 은 600 이어야 한다, got %v", z.SpotPnlUSD)
	}
	if z.ValueUSD != 3000 {
		t.Errorf("ZETA 가치 3000, got %v", z.ValueUSD)
	}
	if resp.Pairs[1].SpotLeg.SpotPnlUSD != nil {
		t.Errorf("해외 현물은 PnL 을 모른다(nil), got %v", *resp.Pairs[1].SpotLeg.SpotPnlUSD)
	}
	if resp.Unmatched[0].SpotPnlUSD != nil {
		t.Errorf("평균 매수가 0 이면 PnL 은 nil, got %v", *resp.Unmatched[0].SpotPnlUSD)
	}
}
