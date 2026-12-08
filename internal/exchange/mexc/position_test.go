package mexc

import (
	"encoding/json"
	"math"
	"testing"
)

// 실제 open_positions 응답처럼 손익 필드는 `unRealizedPnl` (R 대문자) 이고 fairPrice 는 없다.
func TestMexcOpenPositionReadsUnRealizedPnl(t *testing.T) {
	raw := `[{"symbol":"ZETA_USDT","holdVol":1104,"openAvgPrice":0.07012,"liquidatePrice":0.23059,"unRealizedPnl":-12.5,"leverage":2,"positionType":2}]`
	var ps []mexcOpenPosition
	if err := json.Unmarshal([]byte(raw), &ps); err != nil {
		t.Fatal(err)
	}
	pos := ps[0].toPosition(contractSpec{Size: 10}, 0.0712)
	if pos.UnrealizedPL != -12.5 {
		t.Errorf("unRealizedPnl 을 읽어야 한다, got %v", pos.UnrealizedPL)
	}
	if pos.Side != "short" || pos.Size != 11040 {
		t.Errorf("side/size: %+v", pos)
	}
	if pos.LiquidationPrice == nil || *pos.LiquidationPrice != 0.23059 {
		t.Errorf("청산가: %v", pos.LiquidationPrice)
	}
}

func TestMexcOpenPositionComputesPnlWhenFieldMissing(t *testing.T) {
	short := mexcOpenPosition{Symbol: "X_USDT", HoldVol: 100, OpenAvgPrice: 2, PositionType: 2}
	if got := short.toPosition(contractSpec{Size: 1}, 1.5).UnrealizedPL; math.Abs(got-50) > 1e-9 {
		t.Errorf("숏 100개, 2→1.5 면 +50, got %v", got)
	}
	long := mexcOpenPosition{Symbol: "X_USDT", HoldVol: 100, OpenAvgPrice: 2, PositionType: 1}
	if got := long.toPosition(contractSpec{Size: 1}, 1.5).UnrealizedPL; math.Abs(got+50) > 1e-9 {
		t.Errorf("롱 100개, 2→1.5 면 -50, got %v", got)
	}
}
