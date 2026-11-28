// Package price provides price adjustment utilities for Korean exchanges.
// 호가단위 자동 조정 - 업비트/빗썸 호가 단위 규칙
package price

import (
	"math"
)

// Exchange represents a domestic exchange
type Exchange string

const (
	Upbit   Exchange = "upbit"
	Bithumb Exchange = "bithumb"
)

// TickSize represents a price threshold and its corresponding tick size
type TickSize struct {
	Threshold float64
	Tick      float64
}

// 업비트 호가 단위 (2025.07.31 개정)
var upbitTickSizes = []TickSize{
	{1_000_000, 1000},
	{500_000, 500},
	{100_000, 100},
	{50_000, 50},
	{10_000, 10},
	{5_000, 5},
	{1_000, 1},
	{100, 1},
	{10, 0.1},
	{1, 0.01},
	{0.1, 0.001},
	{0.01, 0.0001},
	{0.001, 0.00001},
	{0.0001, 0.000001},
	{0.00001, 0.0000001},
	{0, 0.00000001},
}

// 빗썸 호가 단위 (2025.03 실측 기준)
var bithumbTickSizes = []TickSize{
	{1_000_000, 1000},
	{500_000, 500},
	{100_000, 100},
	{50_000, 50},
	{10_000, 10},
	{5_000, 5},
	{1_000, 1},
	{100, 1},
	{10, 0.01},
	{1, 0.001},
	{0, 0.0001},
}

// GetTickSize returns the tick size for a given price and exchange
func GetTickSize(price float64, exchange Exchange) float64 {
	var tickTable []TickSize
	if exchange == Bithumb {
		tickTable = bithumbTickSizes
	} else {
		tickTable = upbitTickSizes
	}

	for _, ts := range tickTable {
		if price >= ts.Threshold {
			return ts.Tick
		}
	}

	return tickTable[len(tickTable)-1].Tick
}

// AdjustPriceForBuy adjusts price for buy orders (round up)
// 매수 주문용 가격 조정 (올림)
func AdjustPriceForBuy(price float64, exchange Exchange) float64 {
	tick := GetTickSize(price, exchange)

	if tick >= 1 {
		tickInt := int64(tick)
		adjusted := (int64(price) / tickInt) * tickInt
		if float64(adjusted) < price {
			adjusted += tickInt
		}
		return float64(adjusted)
	}

	decimalPlaces := getDecimalPlaces(tick)
	factor := math.Pow(10, float64(decimalPlaces))
	return math.Ceil(price*factor) / factor
}

// AdjustPriceForSell adjusts price for sell orders (round down)
// 매도 주문용 가격 조정 (내림)
func AdjustPriceForSell(price float64, exchange Exchange) float64 {
	tick := GetTickSize(price, exchange)

	if tick >= 1 {
		tickInt := int64(tick)
		return float64((int64(price) / tickInt) * tickInt)
	}

	decimalPlaces := getDecimalPlaces(tick)
	factor := math.Pow(10, float64(decimalPlaces))
	return math.Floor(price*factor) / factor
}

// AdjustPrice adjusts price based on order side
// 주문 방향에 따른 가격 조정
func AdjustPrice(price float64, side string, exchange Exchange) float64 {
	if side == "buy" || side == "BUY" {
		return AdjustPriceForBuy(price, exchange)
	}
	return AdjustPriceForSell(price, exchange)
}

// AdjustTickSize adjusts price based on exchange name and side
// 거래소 이름(string)과 방향으로 가격 조정 (편의 함수)
func AdjustTickSize(price float64, exchangeName string, side string) float64 {
	var exchange Exchange
	switch exchangeName {
	case "bithumb", "Bithumb", "BITHUMB":
		exchange = Bithumb
	default:
		exchange = Upbit
	}
	return AdjustPrice(price, side, exchange)
}

// getDecimalPlaces returns the number of decimal places in a tick size
func getDecimalPlaces(tick float64) int {
	if tick >= 1 {
		return 0
	}

	places := 0
	for tick < 1 && places < 10 {
		tick *= 10
		places++
	}
	return places
}
