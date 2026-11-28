// Package close_walk — 청산 호가창 walk 알고리즘 (Walk Plan #2.1).
//
// 다른 봇 walk 의 calcTradableDepth를 청산 도메인에 적응한 패키지.
// 두 모드 지원:
//   - ModeImmediate: slippage cap (즉시청산 버튼) — 빠른 전량 청산
//   - ModePremium: premium 유지 (프리미엄 입력) — 헷지 깨지지 않는 선까지 walk
//
// 진입 walk와 차이: threshold가 "수익성"이 아니라 "허용 슬리피지" 또는
// "premium floor". 호가 매핑은 동일 (close_side 반대 호가창 walk).
package close_walk

import (
	"github.com/londonpotato1/position-monitor/internal/exchange"
)

// WalkMode 청산 walk 모드.
type WalkMode int

const (
	// ModeImmediate slippage cap 모드 — 누적 평균가 deviation > cap이면 STOP.
	// 즉시청산 버튼에서 사용. 빠른 전량 청산이 목적.
	ModeImmediate WalkMode = iota

	// ModePremium premium 유지 모드 — 매 레벨 premium이 condition 미달이면 STOP.
	// 프리미엄 입력 시 사용. 헷지 깨지지 않을 선까지만 청산.
	ModePremium
)

// ThresholdCondition premium 모드에서 사용할 조건 연산자.
// 다른 봇의 trade.ThresholdCondition와 동일 의미.
type ThresholdCondition int

const (
	// Above premium >= threshold일 때 walk 계속.
	Above ThresholdCondition = iota

	// Below premium <= threshold일 때 walk 계속.
	Below
)

// Check premium이 condition을 만족하면 true.
func (c ThresholdCondition) Check(premium, threshold float64) bool {
	if c == Above {
		return premium >= threshold
	}
	return premium <= threshold
}

// CloseWalkParams CalcCloseDepth 입력.
type CloseWalkParams struct {
	// KrBook 국내 측 호가창 (close-sell이면 Bids, close-buy면 Asks 사용).
	KrBook *exchange.Orderbook
	// FrBook 해외 측 호가창 (close-sell이면 Asks, close-buy면 Bids 사용).
	// futures-futures 청산이면 KrBook=long거래소 호가, FrBook=short거래소 호가.
	FrBook *exchange.Orderbook

	// Remaining 청산 가능 잔여 수량 (잔고/포지션 cap 적용 후).
	Remaining float64

	// Fx KRW/USD 환율. futures-futures 청산이면 1.0 (양쪽 USD).
	Fx float64

	// CloseSide 국내(또는 long거래소) 측 청산 방향: "sell" 또는 "buy".
	// close-sell: 진입이 정방향 (국내 매수했던 포지션 청산) → 국내 매도 + 해외 매수.
	// close-buy: 진입이 역방향 → 국내 매수 + 해외 매도.
	CloseSide string

	// Mode walk 모드 (Immediate 또는 Premium).
	Mode WalkMode

	// SlippageCapPct ModeImmediate 전용. 누적 평균가 deviation 한도 (퍼센트, 1.0=1%).
	// 예: 0.5 = 0.5% 허용, 3.0 = 3% 허용.
	SlippageCapPct float64

	// RequiredPremium ModePremium 전용. premium 임계값 (소수, 0.01 = 1%).
	RequiredPremium float64
	// Condition ModePremium 전용. Above 또는 Below.
	Condition ThresholdCondition
}

// CloseWalkResult CalcCloseDepth 결과.
type CloseWalkResult struct {
	// Qty threshold 충족 구간까지 누적 청산 가능 수량.
	Qty float64

	// AvgKrPrice 가중평균 국내 측 체결 예상가.
	AvgKrPrice float64
	// AvgFrPrice 가중평균 해외 측 체결 예상가.
	AvgFrPrice float64

	// AvgPremium ModePremium 전용. 가중평균 premium (소수).
	AvgPremium float64
	// AvgSlippagePct ModeImmediate 전용. 첫 호가 대비 누적 평균가 deviation (퍼센트, 1.0=1%).
	AvgSlippagePct float64

	// WorstKrPrice 마지막 사용 레벨의 국내 가격 (국내 IOC limit / FloorPrice).
	WorstKrPrice float64
	// WorstFrPrice 마지막 사용 레벨의 해외 가격 (해외 IOC limit / priceCap).
	WorstFrPrice float64

	// Levels 사용된 호가 레벨 수 (진단).
	Levels int
	// KrLen, FrLen 호가창 전체 레벨 수 (Qty=0 케이스 진단용 — 호가창 얕음 원인 추적).
	KrLen, FrLen int

	// Mode 어느 모드로 결정됐는지 기록 (로깅/디버깅).
	Mode WalkMode

	// RejectReason Qty=0 시 사유 (성공 시 빈 문자열). 진단 로깅용.
	RejectReason string
}
