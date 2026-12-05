package gap

import (
	"context"
	"fmt"
)

// PairType 페어 분류.
type PairType int

const (
	// PairKimchi 국내 spot + 해외 futures (환율 필요)
	PairKimchi PairType = iota
	// PairSpotFutures 해외 spot + 해외 futures (환율 불필요)
	PairSpotFutures
)

// directionCloseSpotLong 현물 매도 + 선물 매수 (short close) 의 direction 문자열.
const directionCloseSpotLong = "close_spot_long"

// GapCalculator 갭 계산기. 페어 타입 자동 분기 + 호가 absorption VWAP.
type GapCalculator struct {
	wsManager         *Manager
	rateManager       *ExchangeRateManager
	domesticExchanges map[string]bool
}

// NewGapCalculator 새 갭 계산기. 국내 거래소는 upbit/bithumb 고정.
func NewGapCalculator(ws *Manager, rate *ExchangeRateManager) *GapCalculator {
	return &GapCalculator{
		wsManager:   ws,
		rateManager: rate,
		domesticExchanges: map[string]bool{
			"upbit":   true,
			"bithumb": true,
		},
	}
}

// DetectPairType spotEx 가 국내거래소면 Kimchi, 아니면 SpotFutures.
func (g *GapCalculator) DetectPairType(spotEx, futEx string) PairType {
	if g.domesticExchanges[spotEx] {
		return PairKimchi
	}
	return PairSpotFutures
}

// CalculateGap 현재 갭 (%) 계산. 보수적 (close_spot_long = spot bid vs fut ask).
//
// direction:
//   - "close_spot_long": 현물 매도(bid) + 선물 매수(ask) — short close 청산 방향
//
// 수식:
//   - PairKimchi:       (spotBid - futAsk*rate) / (futAsk*rate) * 100
//   - PairSpotFutures:  (spotBid - futAsk)       / futAsk        * 100
func (g *GapCalculator) CalculateGap(
	ctx context.Context,
	spotEx, spotSymbol string,
	futEx, futSymbol string,
	direction string,
) (float64, error) {
	if direction != directionCloseSpotLong {
		return 0, fmt.Errorf("unsupported direction: %q", direction)
	}

	spotBid, _, ok := g.wsManager.GetPrice(spotEx, spotSymbol, MarketSpot)
	if !ok || spotBid <= 0 {
		return 0, fmt.Errorf("spot price unavailable: %s/%s", spotEx, spotSymbol)
	}
	_, futAsk, ok := g.wsManager.GetPrice(futEx, futSymbol, MarketFutures)
	if !ok || futAsk <= 0 {
		return 0, fmt.Errorf("futures price unavailable: %s/%s", futEx, futSymbol)
	}

	switch g.DetectPairType(spotEx, futEx) {
	case PairKimchi:
		rate := g.rateManager.GetRate(ctx)
		if rate <= 0 {
			return 0, fmt.Errorf("exchange rate unavailable")
		}
		futKRW := futAsk * rate
		return (spotBid - futKRW) / futKRW * 100, nil

	case PairSpotFutures:
		return (spotBid - futAsk) / futAsk * 100, nil
	}
	return 0, fmt.Errorf("unknown pair type")
}

// TradableDepth 갭 충족 누적 체결 물량 결과.
// 양쪽 오더북을 동시에 walk 하며 cumulative VWAP 기준 갭 threshold 유지 구간까지 누적.
type TradableDepth struct {
	EligibleQty    float64 // 임계값 유지하는 최대 누적 수량
	AvgSpotPrice   float64 // VWAP (spot side)
	AvgFutPrice    float64 // VWAP (fut side)
	AvgGap         float64 // 전체 체결의 평균 갭%
	WorstSpotPrice float64 // 마지막 사용된 level 의 spot 가격
	WorstFutPrice  float64 // 마지막 사용된 level 의 fut 가격
	Levels         int     // 사용된 level 수
	RejectReason   string  // EligibleQty=0 시 사유
	L1SpotPrice    float64 // L1 spot bid (임계값 미달 시에도 실시간 표시용)
	L1FutPrice     float64 // L1 fut ask (임계값 미달 시에도 실시간 표시용)
	L1Premium      float64 // L1 현재 프리미엄% (임계값 미달 시에도 실시간 표시용)
}

// CalculateGapEligibleVolume 갭이 임계값 이상인 동안 오더북의 누적 체결 가능 물량 계산.
// 양쪽 오더북을 동시에 walk 하며 레벨별 premium 재계산 → threshold 미달 시점에 중단.
// 현재는 "close_spot_long" 방향만 지원 (spot bids 소비 + fut asks 소비).
//
// 반환되는 EligibleQty 는 오더북에서 임계값을 유지하는 전체 물량 (경쟁자 고려 전).
// 호출자가 40% 적용 + 남은 청산량으로 cap 해서 chunk 결정.
// thresholdPct: 유지해야 할 최소 갭 % (0 이면 오더북 전체 depth 반환)
func (g *GapCalculator) CalculateGapEligibleVolume(
	ctx context.Context,
	spotEx, spotSymbol string,
	futEx, futSymbol string,
	thresholdPct float64,
	direction string,
) (*TradableDepth, error) {
	if direction != directionCloseSpotLong {
		return nil, fmt.Errorf("unsupported direction: %q", direction)
	}

	spotBids, _, ok := g.wsManager.GetOrderbook(spotEx, spotSymbol, MarketSpot)
	if !ok || len(spotBids) == 0 {
		return nil, fmt.Errorf("spot orderbook unavailable or delayed: %s/%s", spotEx, spotSymbol)
	}
	_, futAsks, ok := g.wsManager.GetOrderbook(futEx, futSymbol, MarketFutures)
	if !ok || len(futAsks) == 0 {
		return nil, fmt.Errorf("fut orderbook unavailable or delayed: %s/%s", futEx, futSymbol)
	}

	// 환율 (Kimchi 페어만)
	rate := 1.0
	pairType := g.DetectPairType(spotEx, futEx)
	if pairType == PairKimchi {
		rate = g.rateManager.GetRate(ctx)
		if rate <= 0 {
			return nil, fmt.Errorf("exchange rate unavailable")
		}
	}

	// L1 스냅샷 (임계값 미달 시에도 실시간 프리미엄 표시용)
	l1SpotPx := spotBids[0][0]
	l1FutPx := futAsks[0][0]
	l1FutConv := l1FutPx
	if pairType == PairKimchi {
		l1FutConv = l1FutPx * rate
	}
	var l1Premium float64
	if l1FutConv > 0 {
		l1Premium = (l1SpotPx - l1FutConv) / l1FutConv * 100
	}

	var cumQty, spotNotional, futNotional float64
	var worstSpot, worstFut float64
	levels := 0
	reject := ""

	spotIdx, futIdx := 0, 0
	spotLeftQty := spotBids[0][1]
	futLeftQty := futAsks[0][1]

	for spotIdx < len(spotBids) && futIdx < len(futAsks) {
		spotPx := spotBids[spotIdx][0]
		futPx := futAsks[futIdx][0]
		if spotPx <= 0 || futPx <= 0 {
			reject = fmt.Sprintf("invalid price L%d: spot=%.6f fut=%.6f", levels+1, spotPx, futPx)
			break
		}

		// 레벨별 premium 재계산
		futPxConverted := futPx
		if pairType == PairKimchi {
			futPxConverted = futPx * rate
		}
		premium := (spotPx - futPxConverted) / futPxConverted * 100

		// 임계값 미달 → 중단
		if thresholdPct > 0 && premium < thresholdPct {
			reject = fmt.Sprintf("premMiss L%d: prem=%.4f%% < req=%.4f%%", levels+1, premium, thresholdPct)
			break
		}

		// step = 양쪽 오더북 중 작은 쪽 (remaining 으로 cap 하지 않음 — 오더북 전체 depth 반환)
		step := spotLeftQty
		if futLeftQty < step {
			step = futLeftQty
		}
		if step <= 0 {
			break
		}

		cumQty += step
		spotNotional += step * spotPx
		futNotional += step * futPx
		worstSpot = spotPx
		worstFut = futPx
		levels++

		spotLeftQty -= step
		futLeftQty -= step
		if spotLeftQty <= 0 {
			spotIdx++
			if spotIdx < len(spotBids) {
				spotLeftQty = spotBids[spotIdx][1]
			}
		}
		if futLeftQty <= 0 {
			futIdx++
			if futIdx < len(futAsks) {
				futLeftQty = futAsks[futIdx][1]
			}
		}
	}

	result := &TradableDepth{
		EligibleQty:    cumQty,
		Levels:         levels,
		WorstSpotPrice: worstSpot,
		WorstFutPrice:  worstFut,
		L1SpotPrice:    l1SpotPx,
		L1FutPrice:     l1FutPx,
		L1Premium:      l1Premium,
	}
	if cumQty > 0 {
		result.AvgSpotPrice = spotNotional / cumQty
		result.AvgFutPrice = futNotional / cumQty
		futAvgConv := result.AvgFutPrice
		if pairType == PairKimchi {
			futAvgConv *= rate
		}
		result.AvgGap = (result.AvgSpotPrice - futAvgConv) / futAvgConv * 100
	} else {
		if reject == "" {
			reject = "no levels satisfy threshold"
		}
		result.RejectReason = reject
	}
	return result, nil
}
