// Package services — 청산 중 한쪽만 체결됐을 때의 롤백 로직.
//
// 설계 원칙:
//  1. 즉시 롤백 — 시장가로 반대 side 주문
//  2. 재시도 — exponential backoff (RollbackRetries + 1 회 시도)
//  3. 모든 재시도 실패 시 CRITICAL 로그 + Telegram 알림
//  4. idempotent — 호출자가 안전하게 재호출 가능 (잔고 조회로 cap).
//     예외: 해외 rollback 주문 결과가 unknown (exchange.ErrOrderOutcomeUnknown) 이면 이미 체결됐을 수 있어
//     재시도·재호출 금지 — 운영자가 거래소에서 해당 orderId 체결 여부를 확인한 뒤에만 재발주
//
// 도메인별 차이:
//   - 국내 (현물): GetBalance(symbol) 1회 재시도 후 실제 잔고 cap. 실패/0잔고면 abort + partialFillBlocked
//     국내 매수 rollback 은 Upbit/Bithumb 시장가 매수 규약상 Price 필드에 KRW 금액 명시 (버퍼 5%)
//   - 해외 (선물): ReduceOnly=true 강제 — 거래소 단에서 초과 청산/재오픈 방지 (#O4)
//   - 해외 (현물): GetSpotBalance 1회 재시도 후 cap. 실패/0잔고면 abort + partialFillBlocked
package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

var (
	rollbackOuterTimeout   = 30 * time.Second
	rollbackOrderTimeout   = 5 * time.Second
	rollbackBalanceTimeout = 3 * time.Second
	rollbackBackoffBase    = 200 * time.Millisecond
)

// rollbackResult 롤백 결과.
type rollbackResult struct {
	Success     bool
	AttemptCnt  int
	FilledQty   float64
	FinalErr    error
	Description string
}

// rollbackDomestic 국내 잔고 cap 적용 후 시장가로 반대 주문 — 재시도 포함.
//
// filledSide: 원래 체결된 side ("buy" 또는 "sell"). 반대 side 로 발주.
// filledQty: 체결 수량. sell 시 GetBalance 로 cap.
// referencePrice: 매수 rollback 시 KRW 금액 계산용 (국내 매도 rollback 이면 불필요).
func (cs *CloseService) rollbackDomestic(
	_ context.Context, // 외곽 timeout 을 별도로 구성 (호출자 ctx cancel 되어도 롤백은 수행)
	exName string,
	ex exchange.DomesticExchange,
	coin, filledSide string,
	filledQty, referencePrice float64,
) *rollbackResult {
	result := &rollbackResult{Description: fmt.Sprintf("domestic %s rollback", filledSide)}
	if filledQty <= 0 {
		result.Success = true
		result.Description = "domestic rollback skipped (filled=0)"
		return result
	}

	oppositeSide := "sell"
	if filledSide == "sell" {
		oppositeSide = "buy"
	}

	maxAttempts := cs.rollbackMaxAttempts()

	outerCtx, outerCancel := context.WithTimeout(context.Background(), rollbackOuterTimeout)
	defer outerCancel()

retryLoop:
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		result.AttemptCnt = attempt

		rollbackQty := filledQty
		if oppositeSide == "sell" {
			// 팔 수량은 실제 잔고로 cap. 조회 실패/0잔고면 발주하지 않고 즉시 차단.
			bal, balErr := cs.getBalanceWithRetry(outerCtx, ex, coin)
			if balErr != nil {
				cs.partialFillBlocked.Store(true)
				wrapped := fmt.Errorf("rollback aborted: balance fetch failed (no order placed): %w", balErr)
				cs.logger.Error().Err(wrapped).Str("exchange", exName).Str("coin", coin).
					Msg("[Rollback] domestic GetBalance 2회 실패 → abort, partialFillBlocked 활성화")
				if cs.notifier != nil {
					cs.notifier.SendAsync(fmt.Sprintf(
						"🚨 [%s/%s] rollback 사전 abort — GetBalance 실패\nfilledQty=%.6f side=%s\n사유: %v\npartialFillBlocked=true",
						coin, exName, filledQty, oppositeSide, balErr))
				}
				result.FinalErr = wrapped
				return result
			}
			if bal == nil || bal.Free <= 0 {
				cs.partialFillBlocked.Store(true)
				err := fmt.Errorf("no balance to rollback (free=0)")
				cs.logger.Error().Str("exchange", exName).Str("coin", coin).
					Msg("[Rollback] domestic 매도 잔고 0 → abort, partialFillBlocked 활성화")
				if cs.notifier != nil {
					cs.notifier.SendAsync(fmt.Sprintf(
						"🚨 [%s/%s] rollback 사전 abort — 매도 잔고 0\nfilledQty=%.6f side=%s\npartialFillBlocked=true",
						coin, exName, filledQty, oppositeSide))
				}
				result.FinalErr = err
				return result
			}
			if bal.Free < rollbackQty {
				cs.logger.Info().Float64("req", rollbackQty).Float64("free", bal.Free).
					Msg("[Rollback] domestic sell 잔고 cap 적용")
				rollbackQty = bal.Free
			}
		}

		if rollbackQty <= 0 {
			result.FinalErr = fmt.Errorf("rollback qty=0 after cap")
			break
		}

		req := &exchange.OrderRequest{
			Symbol:    coin,
			Side:      oppositeSide,
			OrderType: exchange.OrderTypeMarket,
			Amount:    rollbackQty,
		}
		// 국내 시장가 매수: Upbit/Bithumb adapter 는 Price 필드에 KRW 금액을 기대.
		// 긴급 롤백이므로 5% 버퍼, 정수 KRW 로 floor.
		if oppositeSide == "buy" && referencePrice > 0 {
			req.Price = math.Floor(rollbackQty * referencePrice * 1.05)
		}

		cs.logger.Info().Str("exchange", exName).Str("side", oppositeSide).
			Float64("qty", rollbackQty).Int("attempt", attempt).Int("max", maxAttempts).
			Msg("[Rollback] domestic 시도")

		opCtx, cancel := context.WithTimeout(outerCtx, rollbackOrderTimeout)
		orderRes, err := ex.PlaceOrder(opCtx, req)
		cancel()

		if err == nil && orderRes != nil && orderRes.Success {
			result.Success = true
			result.FilledQty = rollbackQty
			result.FinalErr = nil
			cs.logger.Info().Str("orderID", orderRes.OrderID).
				Msg("[Rollback] domestic 성공")
			return result
		}

		switch {
		case err != nil:
			result.FinalErr = err
		case orderRes != nil:
			result.FinalErr = fmt.Errorf("%s", orderRes.Message)
		default:
			result.FinalErr = fmt.Errorf("nil order result")
		}
		cs.logger.Warn().Err(result.FinalErr).Int("attempt", attempt).Msg("[Rollback] domestic 실패")

		if attempt < maxAttempts {
			backoff := time.Duration(math.Pow(2, float64(attempt-1))) * rollbackBackoffBase
			select {
			case <-time.After(backoff):
			case <-outerCtx.Done():
				break retryLoop
			}
		}
	}

	cs.criticalRollbackAlert("domestic", exName, coin, oppositeSide, filledQty, result.FinalErr)
	return result
}

// rollbackOverseas 해외 시장가 반대 주문 — 재시도 포함.
//
// isFutures=true 면 PlaceFuturesOrder + ReduceOnly=true, false 면 PlaceSpotOrder + GetSpotBalance cap.
// 시도 결과가 unknown (exchange.ErrOrderOutcomeUnknown) 이면 재시도 없이 즉시 중단하고 FinalErr 가 sentinel 을
// wrap 한다 (거래소/심볼/orderId 포함). 호출자도 재호출 금지 — 거래소에서 orderId 확인 전 재발주하지 않는다.
func (cs *CloseService) rollbackOverseas(
	_ context.Context,
	exName string,
	ex exchange.OverseasExchange,
	symbol, filledSide string,
	filledQty float64,
	isFutures bool,
) *rollbackResult {
	result := &rollbackResult{Description: fmt.Sprintf("overseas %s rollback", filledSide)}
	if filledQty <= 0 {
		result.Success = true
		result.Description = "overseas rollback skipped (filled=0)"
		return result
	}

	oppositeSide := "sell"
	if filledSide == "sell" {
		oppositeSide = "buy"
	}

	maxAttempts := cs.rollbackMaxAttempts()

	outerCtx, outerCancel := context.WithTimeout(context.Background(), rollbackOuterTimeout)
	defer outerCancel()

retryLoop:
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		result.AttemptCnt = attempt

		rollbackQty := filledQty

		// 현물 sell: ReduceOnly 미지원 → 잔고 cap. 조회 실패/0잔고면 발주하지 않고 즉시 차단.
		if !isFutures && oppositeSide == "sell" {
			bal, balErr := cs.getSpotBalanceWithRetry(outerCtx, ex, symbol)
			if balErr != nil {
				cs.partialFillBlocked.Store(true)
				wrapped := fmt.Errorf("rollback aborted: spot balance fetch failed (no order placed): %w", balErr)
				cs.logger.Error().Err(wrapped).Str("exchange", exName).Str("symbol", symbol).
					Msg("[Rollback] overseas spot GetSpotBalance 2회 실패 → abort, partialFillBlocked 활성화")
				if cs.notifier != nil {
					cs.notifier.SendAsync(fmt.Sprintf(
						"🚨 [%s/%s] rollback 사전 abort — GetSpotBalance 실패\nfilledQty=%.6f side=%s\n사유: %v\npartialFillBlocked=true",
						symbol, exName, filledQty, oppositeSide, balErr))
				}
				result.FinalErr = wrapped
				return result
			}
			if bal == nil || bal.Free <= 0 {
				cs.partialFillBlocked.Store(true)
				err := fmt.Errorf("no spot balance to rollback (free=0)")
				cs.logger.Error().Str("exchange", exName).Str("symbol", symbol).
					Msg("[Rollback] overseas spot 매도 잔고 0 → abort, partialFillBlocked 활성화")
				if cs.notifier != nil {
					cs.notifier.SendAsync(fmt.Sprintf(
						"🚨 [%s/%s] rollback 사전 abort — 현물 매도 잔고 0\nfilledQty=%.6f side=%s\npartialFillBlocked=true",
						symbol, exName, filledQty, oppositeSide))
				}
				result.FinalErr = err
				return result
			}
			if bal.Free < rollbackQty {
				cs.logger.Info().Float64("req", rollbackQty).Float64("free", bal.Free).
					Msg("[Rollback] overseas spot sell 잔고 cap 적용")
				rollbackQty = bal.Free
			}
		}

		if rollbackQty <= 0 {
			result.FinalErr = fmt.Errorf("rollback qty=0 after cap")
			break
		}

		req := &exchange.OrderRequest{
			Symbol:     symbol,
			Side:       oppositeSide,
			OrderType:  exchange.OrderTypeMarket,
			Amount:     rollbackQty,
			ReduceOnly: isFutures,
		}

		cs.logger.Info().Str("exchange", exName).Str("side", oppositeSide).
			Float64("qty", rollbackQty).Bool("futures", isFutures).
			Int("attempt", attempt).Int("max", maxAttempts).Msg("[Rollback] overseas 시도")

		opCtx, cancel := context.WithTimeout(outerCtx, rollbackOrderTimeout)
		var orderRes *exchange.OrderResult
		var err error
		if isFutures {
			orderRes, err = ex.PlaceFuturesOrder(opCtx, req)
		} else {
			orderRes, err = ex.PlaceSpotOrder(opCtx, req)
		}
		cancel()

		if err == nil && orderRes != nil && orderRes.Success {
			result.Success = true
			result.FilledQty = rollbackQty
			result.FinalErr = nil
			cs.logger.Info().Str("orderID", orderRes.OrderID).Msg("[Rollback] overseas 성공")
			return result
		}

		// OD-3: rollback 주문 결과 확인 불가 → 이미 체결됐을 수 있어 재시도 (새 주문) 금지.
		// criticalRollbackAlert (partialFillBlocked) 대신 unknown 알림만.
		if errors.Is(err, exchange.ErrOrderOutcomeUnknown) {
			cs.alertOrderUnknown(exName, symbol, orderRes, err)
			result.FinalErr = fmt.Errorf("%s %s rollback order outcome unknown — no retry, check orderId on exchange before re-order: %w", exName, symbol, err)
			return result
		}

		switch {
		case err != nil:
			result.FinalErr = err
		case orderRes != nil:
			result.FinalErr = fmt.Errorf("%s", orderRes.Message)
		default:
			result.FinalErr = fmt.Errorf("nil order result")
		}
		cs.logger.Warn().Err(result.FinalErr).Int("attempt", attempt).Msg("[Rollback] overseas 실패")

		if attempt < maxAttempts {
			backoff := time.Duration(math.Pow(2, float64(attempt-1))) * rollbackBackoffBase
			select {
			case <-time.After(backoff):
			case <-outerCtx.Done():
				break retryLoop
			}
		}
	}

	cs.criticalRollbackAlert("overseas", exName, symbol, oppositeSide, filledQty, result.FinalErr)
	return result
}

// getBalanceWithRetry GetBalance 를 1회 재시도 (200ms backoff).
func (cs *CloseService) getBalanceWithRetry(outerCtx context.Context, ex exchange.DomesticExchange, coin string) (*exchange.Balance, error) {
	capCtx, cancel := context.WithTimeout(outerCtx, rollbackBalanceTimeout)
	balance, err := ex.GetBalance(capCtx, coin)
	cancel()
	if err == nil {
		return balance, nil
	}

	cs.logger.Warn().Err(err).Str("coin", coin).Msg("[Rollback] domestic GetBalance 1차 실패 — 200ms 후 재시도")
	select {
	case <-outerCtx.Done():
		return nil, fmt.Errorf("outer ctx cancelled during balance retry: %w", outerCtx.Err())
	case <-time.After(rollbackBackoffBase):
	}

	capCtx2, cancel2 := context.WithTimeout(outerCtx, rollbackBalanceTimeout)
	balance, err = ex.GetBalance(capCtx2, coin)
	cancel2()
	return balance, err
}

// getSpotBalanceWithRetry GetSpotBalance 를 1회 재시도 (200ms backoff).
func (cs *CloseService) getSpotBalanceWithRetry(outerCtx context.Context, ex exchange.OverseasExchange, symbol string) (*exchange.Balance, error) {
	capCtx, cancel := context.WithTimeout(outerCtx, rollbackBalanceTimeout)
	balance, err := ex.GetSpotBalance(capCtx, symbol)
	cancel()
	if err == nil {
		return balance, nil
	}

	cs.logger.Warn().Err(err).Str("symbol", symbol).Msg("[Rollback] overseas GetSpotBalance 1차 실패 — 200ms 후 재시도")
	select {
	case <-outerCtx.Done():
		return nil, fmt.Errorf("outer ctx cancelled during spot balance retry: %w", outerCtx.Err())
	case <-time.After(rollbackBackoffBase):
	}

	capCtx2, cancel2 := context.WithTimeout(outerCtx, rollbackBalanceTimeout)
	balance, err = ex.GetSpotBalance(capCtx2, symbol)
	cancel2()
	return balance, err
}

// rollbackMaxAttempts config 의 RollbackRetries 를 바탕으로 총 시도 횟수 계산 (첫 시도 + 재시도).
func (cs *CloseService) rollbackMaxAttempts() int {
	retries := 2
	if cs.cfg != nil && cs.cfg.RollbackRetries > 0 {
		retries = cs.cfg.RollbackRetries
	}
	return retries + 1
}

// alertOrderUnknown 결과 확인 불가 주문 (exchange.ErrOrderOutcomeUnknown) 을 [MANUAL] Telegram 으로 알린다 (AC-4 C7).
// rollback/재시도/partialFillBlocked 는 호출자도 하지 않는다. 반환값 = 결과 메시지용 식별 문구 (거래소/심볼/orderId).
func (cs *CloseService) alertOrderUnknown(exName, symbol string, res *exchange.OrderResult, err error) string {
	orderID := ""
	if res != nil {
		orderID = res.OrderID
	}
	desc := fmt.Sprintf("%s %s orderId=%s (%v)", exName, symbol, orderID, err)
	cs.logger.Error().Str("exchange", exName).Str("symbol", symbol).Str("orderID", orderID).Err(err).
		Msg("[MANUAL] 주문 결과 확인 불가 — rollback/재시도 안 함")
	if cs.notifier != nil {
		cs.notifier.SendAsync("🚨 [MANUAL] 주문 결과 확인 불가 — rollback/재시도 안 함, 수동 확인 필요\n" + desc)
	}
	return desc
}

// criticalRollbackAlert 모든 재시도 실패 시 CRITICAL 로그 + Telegram 알림 + partialFillBlocked.
func (cs *CloseService) criticalRollbackAlert(leg, exName, symbol, side string, qty float64, err error) {
	msg := fmt.Sprintf("🚨🚨🚨 ROLLBACK 실패: %s/%s %s %s %.6f — 수동 청산 필요 (사유: %v)", leg, exName, symbol, side, qty, err)
	cs.logger.Error().Str("leg", leg).Str("exchange", exName).Str("symbol", symbol).
		Str("side", side).Float64("qty", qty).Err(err).Msg(msg)
	cs.partialFillBlocked.Store(true)

	if cs.notifier != nil {
		cs.notifier.SendAsync(fmt.Sprintf(
			"🚨🚨🚨 <b>ROLLBACK 실패 — 수동 청산 필요</b>\n\n"+
				"Leg: %s\nExchange: %s\n심볼: %s\nSide: %s\n수량: %.6f\n사유: %v\n\n"+
				"⚠️ partialFillBlocked 활성화. ResetPartialFillBlock() 호출 필요.",
			leg, exName, symbol, side, qty, err))
	}
}
