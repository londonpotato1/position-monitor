package services

import (
	"context"
	"strings"
	"sync"
	"time"
)

// 현물 레그의 USD 가치 계산 — UI 의 "소액 가리기" 가 수량이 아니라 달러 가치(1$ 미만)로 판단하도록
// 레그에 ValueUSD 를 채운다. 가격은 거래소·코인별로 TTL 캐시한다 (5초 갱신마다 티커를 부르지 않기 위해).

const (
	spotPriceTTL     = 60 * time.Second
	domesticPriceTTL = 10 * time.Second
	spotPriceTimeout = 4 * time.Second // rebuild 를 오래 붙잡지 않도록 가격 조회 전체에 거는 상한
	spotPriceWorkers = 8
)

type usdPriceEntry struct {
	price    float64 // USD
	krwPrice float64 // 국내 현물만: KRW 현재가 (PnL 계산용). 0 = 해당 없음
	usdtKRW  float64 // 국내 현물만: price 를 만들 때 쓴 USDT/KRW
	at       time.Time
}

func spotPriceKey(exchangeName, coin string) string {
	return exchangeName + "|" + strings.ToUpper(coin)
}

// refreshSpotPrices 방금 수집한 현물의 USD 가격 중 캐시에 없거나 오래된 것만 조회해 캐시에 넣는다.
// 조회에 실패한 코인은 캐시에 넣지 않는다 (그 레그는 ValueUSD=0 = "모름" 이라 UI 가 숨기지 않는다).
func (pc *PositionCache) refreshSpotPrices(ctx context.Context, spots []spotHolding) {
	if pc.exchangeMgr == nil || len(spots) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, spotPriceTimeout)
	defer cancel()

	now := time.Now()
	var stale []spotHolding
	pc.priceMu.Lock()
	for _, s := range spots {
		// 평균 매수가는 매 수집마다 갱신 (추가 매수로 바뀔 수 있다). 0 = 모름이라 지운다.
		if s.isDomestic {
			if pc.avgBuyKRW == nil {
				pc.avgBuyKRW = make(map[string]float64)
			}
			pc.avgBuyKRW[spotPriceKey(s.exchange, s.coin)] = s.avgBuyKRW
		}
		ttl := spotPriceTTL
		if s.isDomestic {
			ttl = domesticPriceTTL // 국내 현물 PnL 이 1분씩 늦지 않게
		}
		if e, ok := pc.priceCache[spotPriceKey(s.exchange, s.coin)]; !ok || now.Sub(e.at) > ttl {
			stale = append(stale, s)
		}
	}
	pc.priceMu.Unlock()
	if len(stale) == 0 {
		return
	}

	// 국내 현물이 있을 때만 USDT/KRW 환율 조회
	usdtKRW := 0.0
	for _, s := range stale {
		if s.isDomestic {
			usdtKRW = pc.usdtKRWRate(ctx)
			break
		}
	}

	sem := make(chan struct{}, spotPriceWorkers)
	var wg sync.WaitGroup
	for _, s := range stale {
		s := s
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			price, krw := pc.fetchSpotPrice(ctx, s, usdtKRW)
			if price <= 0 {
				return
			}
			e := usdPriceEntry{price: price, at: time.Now()}
			if s.isDomestic {
				e.krwPrice, e.usdtKRW = krw, usdtKRW
			}
			pc.priceMu.Lock()
			if pc.priceCache == nil {
				pc.priceCache = make(map[string]usdPriceEntry)
			}
			pc.priceCache[spotPriceKey(s.exchange, s.coin)] = e
			pc.priceMu.Unlock()
		}()
	}
	wg.Wait()
}

// fetchSpotPrice 현물 USD 가격과 (국내 현물이면) KRW 가격을 돌려준다. 실패하면 0.
func (pc *PositionCache) fetchSpotPrice(ctx context.Context, s spotHolding, usdtKRW float64) (usd, krw float64) {
	if s.isDomestic {
		ex, ok := pc.exchangeMgr.GetDomesticExchange(s.exchange)
		if !ok || usdtKRW <= 0 {
			return 0, 0
		}
		t, err := ex.GetTicker(ctx, s.coin)
		if err != nil || t == nil || t.Price <= 0 {
			return 0, 0
		}
		return t.Price / usdtKRW, t.Price
	}
	ex, ok := pc.exchangeMgr.GetOverseasExchange(s.exchange)
	if !ok {
		return 0, 0
	}
	t, err := ex.GetSpotTicker(ctx, s.coin)
	if err != nil || t == nil || t.Price <= 0 {
		return 0, 0
	}
	return t.Price, 0
}

// usdtKRWRate 업비트 → 빗썸 순으로 USDT/KRW 조회 (PortfolioService.getUSDTKRWRate 와 같은 순서). 실패하면 fallback.
func (pc *PositionCache) usdtKRWRate(ctx context.Context) float64 {
	for _, name := range []string{"upbit", "bithumb"} {
		if ex, ok := pc.exchangeMgr.GetDomesticExchange(name); ok {
			if t, err := ex.GetTicker(ctx, "USDT"); err == nil && t != nil && t.Price > 0 {
				return t.Price
			}
		}
	}
	return fallbackUSDTKRW
}

// fillSpotValues 캐시된 가격으로 현물 레그의 ValueUSD 를 채운다. 가격을 모르면 0 으로 둔다.
func (pc *PositionCache) fillSpotValues(resp *HedgedPositionsResponse) {
	pc.priceMu.Lock()
	defer pc.priceMu.Unlock()
	fill := func(leg *HedgedPositionLeg) {
		if leg == nil || leg.MarketType != "spot" {
			return
		}
		key := spotPriceKey(leg.Exchange, leg.Symbol)
		e, ok := pc.priceCache[key]
		if !ok {
			return
		}
		leg.ValueUSD = leg.Size * e.price
		// 국내 현물 PnL: 평균 매수가·KRW 현재가·환율을 모두 알 때만. 하나라도 없으면 nil (UI 는 "—").
		if avg := pc.avgBuyKRW[key]; avg > 0 && e.krwPrice > 0 && e.usdtKRW > 0 {
			pnl := (e.krwPrice - avg) * leg.Size / e.usdtKRW
			leg.SpotPnlUSD = &pnl
		}
	}
	for i := range resp.Pairs {
		fill(resp.Pairs[i].SpotLeg)
	}
	for i := range resp.Unmatched {
		fill(&resp.Unmatched[i])
	}
}
