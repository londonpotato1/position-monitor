// Package close_walk — CalcCloseDepth 구현.
//
// 알고리즘:
//  1. CloseSide에 따라 호가 매핑 (close-sell: kr Bids + fr Asks, close-buy: kr Asks + fr Bids).
//  2. 매 레벨 step = min(krQty, frQty, remaining-qty).
//  3. Mode 분기:
//     - ModePremium: premium = (krPx / (frPx*fx)) - 1, condition.Check(premium, threshold) 미달 → STOP.
//     - ModeImmediate: 누적 평균가 deviation = |firstKr - avgKr| / firstKr, deviation > cap → STOP.
//  4. 누적 + 다음 레벨 advance.
package close_walk

import (
	"errors"
	"fmt"
	"math"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

// KimchiAbsorptionRate ModePremium 전용 흡수율 (%, 다른 봇 walk 기본값과 동일).
// 시장가 경쟁 방어 safety factor — walk 결과 qty에 후단 적용한다.
// ModeImmediate에는 적용하지 않는다 ("즉시청산" 의도 보존).
const KimchiAbsorptionRate = 40.0

// CalcCloseDepth 청산용 walk. 두 모드 분기.
//
// 보장:
//   - ModeImmediate: 누적 평균가 deviation ≤ SlippageCapBps.
//   - ModePremium: 매 레벨 premium이 Condition을 만족.
//
// Qty == 0이면 RejectReason 채워서 반환 (에러는 입력 invalid 시에만).
func CalcCloseDepth(p CloseWalkParams) (*CloseWalkResult, error) {
	if p.KrBook == nil || p.FrBook == nil {
		return nil, errors.New("CalcCloseDepth: KrBook 또는 FrBook이 nil")
	}
	if p.Fx <= 0 {
		return nil, errors.New("CalcCloseDepth: Fx는 0보다 커야 함")
	}
	if p.CloseSide != "sell" && p.CloseSide != "buy" {
		return nil, fmt.Errorf("CalcCloseDepth: CloseSide must be sell|buy, got %q", p.CloseSide)
	}
	if p.Mode == ModeImmediate && p.SlippageCapPct <= 0 {
		return nil, errors.New("CalcCloseDepth: ModeImmediate는 SlippageCapPct > 0 필요")
	}

	result := &CloseWalkResult{Mode: p.Mode}

	if p.Remaining <= 0 {
		result.RejectReason = "remaining<=0"
		return result, nil
	}

	// 호가 매핑: close-sell이면 국내 매도(Bids 소진) + 해외 매수(Asks 소진).
	// close-buy면 그 반대. 호가창은 원본 변경 방지를 위해 로컬 슬라이스로 복사.
	var krLevels, frLevels []exchange.OrderbookEntry
	if p.CloseSide == "sell" {
		krLevels = make([]exchange.OrderbookEntry, len(p.KrBook.Bids))
		copy(krLevels, p.KrBook.Bids)
		frLevels = make([]exchange.OrderbookEntry, len(p.FrBook.Asks))
		copy(frLevels, p.FrBook.Asks)
	} else {
		krLevels = make([]exchange.OrderbookEntry, len(p.KrBook.Asks))
		copy(krLevels, p.KrBook.Asks)
		frLevels = make([]exchange.OrderbookEntry, len(p.FrBook.Bids))
		copy(frLevels, p.FrBook.Bids)
	}

	result.KrLen = len(krLevels)
	result.FrLen = len(frLevels)

	if len(krLevels) == 0 || len(frLevels) == 0 {
		result.RejectReason = fmt.Sprintf("emptyBook: krLevels=%d frLevels=%d", len(krLevels), len(frLevels))
		return result, nil
	}

	firstKrPx := krLevels[0].Price
	firstFrPx := frLevels[0].Price
	if firstKrPx <= 0 || firstFrPx <= 0 {
		result.RejectReason = fmt.Sprintf("invalidFirstPx: kr=%.6f fr=%.6f", firstKrPx, firstFrPx)
		return result, nil
	}

	var krNotional, frNotional float64
	krIdx, frIdx := 0, 0
	skipCount := 0
	var firstSkipInfo string

	for krIdx < len(krLevels) && frIdx < len(frLevels) && result.Qty < p.Remaining {
		krPx := krLevels[krIdx].Price
		frPx := frLevels[frIdx].Price

		if krPx <= 0 || frPx <= 0 {
			break
		}

		// step 결정: 양쪽 잔여 수량 + Remaining 잔여분 중 최소.
		canTake := p.Remaining - result.Qty
		step := minF(krLevels[krIdx].Quantity, minF(frLevels[frIdx].Quantity, canTake))

		if step <= 0 {
			// qty=0 레벨은 advance만 하고 다음 레벨 시도. 무한루프 방지용 advanced 플래그.
			if skipCount == 0 {
				firstSkipInfo = fmt.Sprintf("L%d krQ=%.6f frQ=%.6f",
					result.Levels+1, krLevels[krIdx].Quantity, frLevels[frIdx].Quantity)
			}
			skipCount++
			advanced := false
			if krLevels[krIdx].Quantity <= 0 {
				krIdx++
				advanced = true
			}
			if frLevels[frIdx].Quantity <= 0 {
				frIdx++
				advanced = true
			}
			if !advanced {
				result.RejectReason = fmt.Sprintf("stepZeroStuck L%d", result.Levels+1)
				break
			}
			continue
		}

		// 이번 레벨 추가 시 누적값 시뮬레이션. STOP 조건 체크 후 실제 누적.
		nextQty := result.Qty + step
		nextKrNotional := krNotional + krPx*step
		nextFrNotional := frNotional + frPx*step

		switch p.Mode {
		case ModePremium:
			// 매 레벨 premium 재계산. condition 미달 시 STOP.
			premium := (krPx / (frPx * p.Fx)) - 1
			if !p.Condition.Check(premium, p.RequiredPremium) {
				result.RejectReason = fmt.Sprintf(
					"premMiss L%d: krPx=%.6f frPx=%.6f prem=%+.4f%% req=%+.4f%%",
					result.Levels+1, krPx, frPx, premium*100, p.RequiredPremium*100)
				if result.Qty == 0 {
					result.AvgKrPrice = krPx
					result.AvgFrPrice = frPx
					result.AvgPremium = premium
				}
				return finalize(result, p.Mode, firstKrPx, krNotional, frNotional, p.Fx, skipCount, firstSkipInfo), nil
			}

		case ModeImmediate:
			// 누적 평균가 deviation 계산 (% 단위). cap 초과 시 STOP.
			nextAvgKr := nextKrNotional / nextQty
			deviation := math.Abs(nextAvgKr-firstKrPx) / firstKrPx
			deviationPct := deviation * 100
			if deviationPct > p.SlippageCapPct {
				result.RejectReason = fmt.Sprintf(
					"slipExceed L%d: avgKr=%.6f firstKr=%.6f dev=%.4f%% cap=%.4f%%",
					result.Levels+1, nextAvgKr, firstKrPx, deviationPct, p.SlippageCapPct)
				if result.Qty == 0 {
					result.AvgKrPrice = krPx
					result.AvgFrPrice = frPx
					result.AvgSlippagePct = deviationPct
				}
				return finalize(result, p.Mode, firstKrPx, krNotional, frNotional, p.Fx, skipCount, firstSkipInfo), nil
			}
		}

		// STOP 조건 통과 — 실제 누적.
		result.Qty = nextQty
		krNotional = nextKrNotional
		frNotional = nextFrNotional
		result.Levels++
		result.WorstKrPrice = krPx
		result.WorstFrPrice = frPx

		krLevels[krIdx].Quantity -= step
		frLevels[frIdx].Quantity -= step
		if krLevels[krIdx].Quantity <= 0 {
			krIdx++
		}
		if frLevels[frIdx].Quantity <= 0 {
			frIdx++
		}
	}

	return finalize(result, p.Mode, firstKrPx, krNotional, frNotional, p.Fx, skipCount, firstSkipInfo), nil
}

// finalize 가중평균 + RejectReason 마무리.
func finalize(
	r *CloseWalkResult,
	mode WalkMode,
	firstKrPx float64,
	krNotional, frNotional, fx float64,
	skipCount int,
	firstSkipInfo string,
) *CloseWalkResult {
	if r.Qty > 0 {
		r.AvgKrPrice = krNotional / r.Qty
		r.AvgFrPrice = frNotional / r.Qty
		switch mode {
		case ModePremium:
			r.AvgPremium = (r.AvgKrPrice / (r.AvgFrPrice * fx)) - 1
		case ModeImmediate:
			r.AvgSlippagePct = math.Abs(r.AvgKrPrice-firstKrPx) / firstKrPx * 100
		}
		return r
	}

	// Qty == 0 — 자연 종료 케이스
	if r.RejectReason == "" {
		if skipCount > 0 {
			r.RejectReason = fmt.Sprintf("allSkipped: cnt=%d first=[%s]", skipCount, firstSkipInfo)
		} else {
			r.RejectReason = "unknown"
		}
	}
	return r
}

// CalcCloseOverseasPriceCap 해외 측 IOC limit price (방향별 버퍼 적용).
//
// close-buy (해외 매수, asks 소진): cap = WorstFrPrice × 1.0005 (이 가격까지 살 의향).
// close-sell (해외 매도, bids 소진): cap = WorstFrPrice × 0.9995 (이 가격 이상 받아야 함).
//
// worstFrPrice == 0이면 0 반환 (시장가 fallback).
//
// NOTE(tick-size): 버퍼 적용 후 가격이 거래소 tick에서 벗어날 수 있으나
// 대부분 거래소가 non-aligned 지정가를 자동 round 처리. Phase 4에서 심볼별 tick round 검토.
func CalcCloseOverseasPriceCap(worstFrPrice float64, closeSide string) float64 {
	if worstFrPrice <= 0 {
		return 0
	}
	switch closeSide {
	case "sell":
		// 국내 sell + 해외 buy → buy cap × 1.0005
		return worstFrPrice * 1.0005
	case "buy":
		// 국내 buy + 해외 sell → sell cap × 0.9995
		return worstFrPrice * 0.9995
	default:
		return 0
	}
}

// CalcCloseDomesticFloor 국내 측 IOC limit price (close-sell의 lowest 받을 가격).
//
// close-sell: floor = WorstKrPrice × 0.9995 (이 가격 이상 받아야 함).
// close-buy: ceiling = WorstKrPrice × 1.0005 (이 가격 이하로만 살 의향).
//
// 다른 봇은 placeDomesticOrder에서 "이상한 시장가" 0.98/1.02를 기본 사용하지만
// walk가 정확한 worst를 계산하므로 더 좁은 cap 적용 가능 (Phase 2.3에서 활용).
func CalcCloseDomesticFloor(worstKrPrice float64, closeSide string) float64 {
	if worstKrPrice <= 0 {
		return 0
	}
	switch closeSide {
	case "sell":
		return worstKrPrice * 0.9995
	case "buy":
		return worstKrPrice * 1.0005
	default:
		return 0
	}
}

// minF 두 float64 중 작은 값.
func minF(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

// ApplyAbsorptionRate Walk 결과 qty에 흡수율 후처리 (Mode A — Premium 청산 전용).
//
// 다른 봇 walk 의 applyAbsorptionRate 패턴 + NaN/Inf 가드 추가 (자금 직접 코드).
// 비활성 가드:
//   - walkQty <= 0 또는 NaN/Inf → 0 반환
//   - absorptionRate <= 0 또는 >= 100 또는 NaN/Inf → 원본 qty 반환 (다른 봇 패턴)
//
// 호출 시점: walk가 raw qty 계산 → Mode A는 이 함수로 후처리 → 최소금액 게이트 → 발주.
// Mode B (Immediate)는 호출하지 않는다 (전량 사용 — "즉시청산" 의도).
func ApplyAbsorptionRate(walkQty, absorptionRate float64) float64 {
	if math.IsNaN(walkQty) || math.IsInf(walkQty, 0) {
		return 0
	}
	if walkQty <= 0 {
		return 0
	}
	if math.IsNaN(absorptionRate) || math.IsInf(absorptionRate, 0) {
		return walkQty
	}
	if absorptionRate <= 0 || absorptionRate >= 100 {
		return walkQty
	}
	return walkQty * (absorptionRate / 100.0)
}
