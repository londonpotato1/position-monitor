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
	spotPriceTimeout = 4 * time.Second // rebuild 를 오래 붙잡지 않도록 가격 조회 전체에 거는 상한
	spotPriceWorkers = 8
)

type usdPriceEntry struct {
	price float64
	at    time.Time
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
		if e, ok := pc.priceCache[spotPriceKey(s.exchange, s.coin)]; !ok || now.Sub(e.at) > spotPriceTTL {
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
			price := pc.fetchSpotPriceUSD(ctx, s, usdtKRW)
			if price <= 0 {
				return
			}
			pc.priceMu.Lock()
			if pc.priceCache == nil {
				pc.priceCache = make(map[string]usdPriceEntry)
			}
			pc.priceCache[spotPriceKey(s.exchange, s.coin)] = usdPriceEntry{price: price, at: time.Now()}
			pc.priceMu.Unlock()
		}()
	}
	wg.Wait()
}

func (pc *PositionCache) fetchSpotPriceUSD(ctx context.Context, s spotHolding, usdtKRW float64) float64 {
	if s.isDomestic {
		ex, ok := pc.exchangeMgr.GetDomesticExchange(s.exchange)
		if !ok || usdtKRW <= 0 {
			return 0
		}
		t, err := ex.GetTicker(ctx, s.coin)
		if err != nil || t == nil || t.Price <= 0 {
			return 0
		}
		return t.Price / usdtKRW
	}
	ex, ok := pc.exchangeMgr.GetOverseasExchange(s.exchange)
	if !ok {
		return 0
	}
	t, err := ex.GetSpotTicker(ctx, s.coin)
	if err != nil || t == nil || t.Price <= 0 {
		return 0
	}
	return t.Price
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
		if e, ok := pc.priceCache[spotPriceKey(leg.Exchange, leg.Symbol)]; ok {
			leg.ValueUSD = leg.Size * e.price
		}
	}
	for i := range resp.Pairs {
		fill(resp.Pairs[i].SpotLeg)
	}
	for i := range resp.Unmatched {
		fill(&resp.Unmatched[i])
	}
}
