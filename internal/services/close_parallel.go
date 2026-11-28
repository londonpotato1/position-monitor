// Package services — 해외-해외 헷지 청산용 병렬 시장가 발주 + 재시도 롤백.
//
// 설계:
//  1. 양쪽 주문을 goroutine 으로 동시 발주 (buffered channel — goroutine leak 방지)
//  2. context.WithTimeout 으로 발주 timeout (MarketOrderTimeoutMs, default 5s)
//  3. 타임아웃 시 cancel + 1 초 drain — 응답 누락 방지
//  4. 시나리오 분기:
//     - 어느 leg 든 결과 확인 불가 (exchange.ErrOrderOutcomeUnknown): rollback/lock 없이 [MANUAL] 알림 (AC-4)
//     - 둘 다 실패: 롤백 불필요
//     - 현물 성공 + 선물 실패: 현물 rollback (매도 → 매수)
//     - 현물 실패 + 선물 성공: 선물 rollback (ReduceOnly 반대 side)
//     - 둘 다 성공: min(filled) 매칭, 5% 초과 차이는 Telegram 경고
package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/internal/services/close_walk"
)

// parallelCloseParams 해외-해외 병렬 청산 파라미터.
type parallelCloseParams struct {
	// 현물 쪽 (해외)
	spotExName string
	spotEx     exchange.OverseasExchange
	spotCoin   string
	spotQty    float64

	// 선물 쪽
	futExName string
	futEx     exchange.OverseasExchange
	futSymbol string
	futQty    float64
	futSide   string // "buy" or "sell" (ReduceOnly 반대 side)

	// walkResult가 nil이면 기존 시장가 경로. non-nil이면 WorstKr/Fr 기반 IOC 성격 limit 사용.
	walkResult *close_walk.CloseWalkResult
	closeSide  string
}

// parallelCloseResult 병렬 청산 결과.
type parallelCloseResult struct {
	SpotOk     bool
	FutOk      bool
	SpotFilled float64
	FutFilled  float64
	SpotErr    error
	FutErr     error
	Message    string
	// UnknownErr 결과 확인 불가 주문 (leg 또는 rollback 주문) 의 에러. 호출자는
	// errors.Is(UnknownErr, exchange.ErrOrderOutcomeUnknown) 로 판정. 없으면 nil.
	UnknownErr error
}

// legResult 단일 leg 발주 응답.
type legResult struct {
	result *exchange.OrderResult
	err    error
}

// executeParallelClose 해외-해외 병렬 청산 + 한쪽 실패 시 rollback.
func (cs *CloseService) executeParallelClose(ctx context.Context, p parallelCloseParams) *parallelCloseResult {
	timeoutMs := 5000
	if cs.cfg != nil && cs.cfg.MarketOrderTimeoutMs > 0 {
		timeoutMs = cs.cfg.MarketOrderTimeoutMs
	}
	timeout := time.Duration(timeoutMs) * time.Millisecond

	pCtx, pCancel := context.WithTimeout(ctx, timeout)
	defer pCancel()

	spotCh := make(chan legResult, 1)
	futCh := make(chan legResult, 1)

	spotOrderType := exchange.OrderTypeMarket
	spotLimitPrice := 0.0
	futOrderType := exchange.OrderTypeMarket
	futLimitPrice := 0.0
	if p.walkResult != nil {
		if floor := close_walk.CalcCloseDomesticFloor(p.walkResult.WorstKrPrice, p.closeSide); floor > 0 {
			spotOrderType = exchange.OrderTypeLimit
			spotLimitPrice = floor
		}
		if capPx := close_walk.CalcCloseOverseasPriceCap(p.walkResult.WorstFrPrice, p.closeSide); capPx > 0 {
			futOrderType = exchange.OrderTypeLimit
			futLimitPrice = capPx
		}
	}

	// walk 경로일 때만 IOC (limit 으로 발주하지만 호가 빠지면 호가창에 남기지 않음).
	// legacy 경로 (시장가) 는 TimeInForce 무시되므로 빈 값으로 유지.
	spotTIF := ""
	futTIF := ""
	if p.walkResult != nil {
		if spotOrderType == exchange.OrderTypeLimit {
			spotTIF = exchange.TimeInForceIOC
		}
		if futOrderType == exchange.OrderTypeLimit {
			futTIF = exchange.TimeInForceIOC
		}
	}

	// 현물 매도 (legacy=시장가, walk=IOC limit)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				spotCh <- legResult{err: fmt.Errorf("panic in spot leg: %v", r)}
			}
		}()
		r, e := p.spotEx.PlaceSpotOrder(pCtx, &exchange.OrderRequest{
			Symbol:      p.spotCoin,
			Side:        "sell",
			OrderType:   spotOrderType,
			Amount:      p.spotQty,
			Price:       spotLimitPrice,
			TimeInForce: spotTIF,
		})
		spotCh <- legResult{result: r, err: e}
	}()

	// 선물 청산 (legacy=ReduceOnly 시장가, walk=ReduceOnly IOC limit)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				futCh <- legResult{err: fmt.Errorf("panic in futures leg: %v", r)}
			}
		}()
		r, e := p.futEx.PlaceFuturesOrder(pCtx, &exchange.OrderRequest{
			Symbol:      p.futSymbol,
			Side:        p.futSide,
			OrderType:   futOrderType,
			Amount:      p.futQty,
			Price:       futLimitPrice,
			ReduceOnly:  true,
			TimeInForce: futTIF,
		})
		futCh <- legResult{result: r, err: e}
	}()

	// 응답 대기 + timeout drain
	var spotRes, futRes legResult
	spotDone, futDone := false, false
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for !spotDone || !futDone {
		select {
		case spotRes = <-spotCh:
			spotDone = true
		case futRes = <-futCh:
			futDone = true
		case <-timer.C:
			pCancel()
			cs.logger.Warn().Int("timeoutMs", timeoutMs).Msg("[Parallel] 타임아웃 — drain 대기")
			drain := time.NewTimer(1 * time.Second)
			defer drain.Stop()
			for !spotDone || !futDone {
				select {
				case spotRes = <-spotCh:
					spotDone = true
				case futRes = <-futCh:
					futDone = true
				case <-drain.C:
					cs.logger.Error().Bool("spotDone", spotDone).Bool("futDone", futDone).
						Msg("[Parallel] 🚨 drain timeout — 응답 누락, 수동 확인 필요")
					cs.partialFillBlocked.Store(true)
					if cs.notifier != nil {
						cs.notifier.SendAsync(fmt.Sprintf(
							"🚨 [%s/%s] 병렬 청산 drain 타임아웃 — 수동 확인 필요\n"+
								"spotDone=%t futDone=%t\n"+
								"partialFillBlocked 활성화 — 후속 청산 차단",
							p.spotExName, p.futExName, spotDone, futDone))
					}
					return &parallelCloseResult{
						Message: "[CRITICAL][MANUAL] 병렬 청산 drain 타임아웃 — 응답 누락, 수동 확인 필요",
					}
				}
			}
		}
	}

	// QA-3 A2: Success=true & Filled=0 (limit IOC 미체결 등) 는 phantom-fill 처리하지 않는다.
	// Filled > 0 까지 본 후에 OK 판단 → 한쪽이라도 미체결이면 아래 rollback 경로로.
	spotOk := spotRes.err == nil && spotRes.result != nil && spotRes.result.Success && spotRes.result.Filled > 0
	futOk := futRes.err == nil && futRes.result != nil && futRes.result.Success && futRes.result.Filled > 0

	out := &parallelCloseResult{
		SpotOk:  spotOk,
		FutOk:   futOk,
		SpotErr: spotRes.err,
		FutErr:  futRes.err,
	}
	if spotRes.result != nil {
		out.SpotFilled = spotRes.result.Filled
	}
	if futRes.result != nil {
		out.FutFilled = futRes.result.Filled
	}

	// AC-4: 결과 확인 불가 leg 는 이미 체결됐을 수 있다 → 다른 leg 결과와 무관하게 rollback 하지 않고
	// (반대 주문이 단방향 노출을 만들 수 있음) 알림 후 중단. 전역 partialFillBlocked 없음 (D1).
	spotUnknown := errors.Is(spotRes.err, exchange.ErrOrderOutcomeUnknown)
	futUnknown := errors.Is(futRes.err, exchange.ErrOrderOutcomeUnknown)
	if spotUnknown || futUnknown {
		var legs []string
		var errs []error
		if spotUnknown {
			legs = append(legs, "현물 "+cs.alertOrderUnknown(p.spotExName, p.spotCoin, spotRes.result, spotRes.err))
			errs = append(errs, spotRes.err)
		}
		if futUnknown {
			legs = append(legs, "선물 "+cs.alertOrderUnknown(p.futExName, p.futSymbol, futRes.result, futRes.err))
			errs = append(errs, futRes.err)
		}
		out.SpotOk, out.FutOk = false, false
		out.UnknownErr = errors.Join(errs...)
		out.Message = fmt.Sprintf("[MANUAL] 병렬 청산 주문 결과 확인 불가 — rollback 안 함, 수동 확인 필요 (확인된 체결: 현물 %.6f, 선물 %.6f): %s",
			out.SpotFilled, out.FutFilled, strings.Join(legs, "; "))
		return out
	}

	// 시나리오 분기
	switch {
	case !spotOk && !futOk:
		out.Message = fmt.Sprintf("[MANUAL] 해외 현물+선물 모두 실패. 현물: %v, 선물: %v. 수동 확인 필요",
			errOrMsg(spotRes), errOrMsg(futRes))
		return out

	case spotOk && !futOk:
		// 현물 성공, 선물 실패 → 현물 rollback (매도한 것 다시 매수)
		cs.logger.Warn().Float64("spotFilled", out.SpotFilled).Msg("[Parallel] 선물 실패 → 현물 rollback 시작")
		if cs.notifier != nil {
			cs.notifier.SendAsync(fmt.Sprintf(
				"🚨 [%s/%s] 한쪽만 체결됨, 롤백 실행 중\n체결 leg: 현물 (%.6f)\n실패 leg: 선물\n사유: %v",
				p.spotExName, p.futExName, out.SpotFilled, errOrMsg(futRes)))
		}
		// 해외 현물 rollback 시 매수 referencePrice 필요 없음 (Amount 만 사용)
		rb := cs.rollbackOverseas(ctx, p.spotExName, p.spotEx, p.spotCoin, "sell", out.SpotFilled, false /*isFutures*/)
		if rb.Success {
			out.Message = fmt.Sprintf("[MANUAL] 선물 실패 (%v), 현물 rollback 완료 — 포지션 확인 필요",
				errOrMsg(futRes))
			if cs.notifier != nil {
				cs.notifier.SendAsync(fmt.Sprintf(
					"✅ [%s/%s] 롤백 완료, 잔여 노출 0 (현물 %.6f 매수)",
					p.spotExName, p.futExName, rb.FilledQty))
			}
		} else if errors.Is(rb.FinalErr, exchange.ErrOrderOutcomeUnknown) {
			// OD-3: rollback 주문이 이미 체결됐을 수 있음 — lock 없이 unknown 알림 완료, 재발주 금지.
			out.Message = fmt.Sprintf("[MANUAL] 선물 실패 + 현물 rollback 주문 결과 확인 불가 (%v) — 재발주 전 거래소에서 orderId 체결 여부 확인 필요", rb.FinalErr)
			out.UnknownErr = rb.FinalErr
		} else {
			out.Message = fmt.Sprintf("[MANUAL] 선물 실패 + 현물 rollback 실패 (%v) — 수동 청산 필요", rb.FinalErr)
			// criticalRollbackAlert 가 이미 partialFillBlocked + Telegram 처리.
		}
		return out

	case !spotOk && futOk:
		// 선물 성공, 현물 실패 → 선물 rollback (ReduceOnly 반대 side)
		cs.logger.Warn().Float64("futFilled", out.FutFilled).Msg("[Parallel] 현물 실패 → 선물 rollback 시작")
		if cs.notifier != nil {
			cs.notifier.SendAsync(fmt.Sprintf(
				"🚨 [%s/%s] 한쪽만 체결됨, 롤백 실행 중\n체결 leg: 선물 (%.6f)\n실패 leg: 현물\n사유: %v",
				p.spotExName, p.futExName, out.FutFilled, errOrMsg(spotRes)))
		}
		rb := cs.rollbackOverseas(ctx, p.futExName, p.futEx, p.futSymbol, p.futSide, out.FutFilled, true /*isFutures*/)
		if rb.Success {
			out.Message = fmt.Sprintf("[MANUAL] 현물 실패 (%v), 선물 rollback 완료 — 포지션 확인 필요",
				errOrMsg(spotRes))
			if cs.notifier != nil {
				cs.notifier.SendAsync(fmt.Sprintf(
					"✅ [%s/%s] 롤백 완료, 잔여 노출 0 (선물 %.6f ReduceOnly)",
					p.spotExName, p.futExName, rb.FilledQty))
			}
		} else if errors.Is(rb.FinalErr, exchange.ErrOrderOutcomeUnknown) {
			// OD-3: rollback 주문이 이미 체결됐을 수 있음 — lock 없이 unknown 알림 완료, 재발주 금지.
			out.Message = fmt.Sprintf("[MANUAL] 현물 실패 + 선물 rollback 주문 결과 확인 불가 (%v) — 재발주 전 거래소에서 orderId 체결 여부 확인 필요", rb.FinalErr)
			out.UnknownErr = rb.FinalErr
		} else {
			out.Message = fmt.Sprintf("[MANUAL] 현물 실패 + 선물 rollback 실패 (%v) — 수동 청산 필요", rb.FinalErr)
			// criticalRollbackAlert 가 이미 partialFillBlocked + Telegram 처리.
		}
		return out

	default:
		// 둘 다 성공 — factor≠1 자산 대응 위해 요청량 대비 체결 비율로 비교
		// (spotQty 와 futQty 는 factor 로 환산된 이종 단위라 raw diff 는 의미 없음).
		if p.spotQty > 0 && p.futQty > 0 {
			spotRatio := out.SpotFilled / p.spotQty
			futRatio := out.FutFilled / p.futQty
			ratioDiff := math.Abs(spotRatio - futRatio)
			if ratioDiff > 0.05 && cs.notifier != nil {
				cs.notifier.SendAsync(fmt.Sprintf(
					"⚠️ [%s/%s] 병렬 청산 체결비율 차이 %.2f%% (spot %.4f/%.4f, fut %.4f/%.4f) — 장부 확인 필요",
					p.spotExName, p.futExName, ratioDiff*100,
					out.SpotFilled, p.spotQty, out.FutFilled, p.futQty))
			}
			if ratioDiff > 0 {
				cs.logger.Info().Float64("ratioDiff", ratioDiff).
					Float64("spotFilled", out.SpotFilled).Float64("futFilled", out.FutFilled).
					Msg("[Parallel] 체결비율 차이 — reconcile 다음 사이클")
			}
		}
		return out
	}
}

// errOrMsg leg 의 err 또는 result.Message 중 존재하는 것을 반환.
func errOrMsg(lr legResult) string {
	if lr.err != nil {
		return lr.err.Error()
	}
	if lr.result != nil && lr.result.Message != "" {
		return lr.result.Message
	}
	return "unknown"
}
