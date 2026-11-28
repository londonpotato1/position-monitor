package services

import (
	"math"
	"testing"

	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/internal/services/close_walk"

	"github.com/rs/zerolog"
)

func TestCloseWalkProvider_Default_Disabled(t *testing.T) {
	cs := NewCloseService(nil, zerolog.Nop())
	if cs.IsCloseWalkEnabled() {
		t.Fatal("기본값은 close_walk 비활성이어야 함")
	}
}

func TestCloseWalkProvider_Injected_Enabled(t *testing.T) {
	cs := NewCloseService(nil, zerolog.Nop())
	cfg := DefaultCloseWalkConfig()
	cfg.Enabled = true
	cs.SetCloseWalkProvider(nil, nil, cfg)

	if !cs.IsCloseWalkEnabled() {
		t.Fatal("enabled=true면 close_walk 활성이어야 함")
	}
}

func TestCloseWalkProvider_Injected_DisabledFlag(t *testing.T) {
	cs := NewCloseService(nil, zerolog.Nop())
	cfg := DefaultCloseWalkConfig()
	cfg.Enabled = false
	cs.SetCloseWalkProvider(nil, nil, cfg)

	if cs.IsCloseWalkEnabled() {
		t.Fatal("enabled=false면 close_walk 비활성이어야 함")
	}
}

func TestDefaultCloseWalkConfig_Values(t *testing.T) {
	cfg := DefaultCloseWalkConfig()
	if cfg.Enabled {
		t.Fatal("DefaultCloseWalkConfig.Enabled = true, want false")
	}
	if cfg.AbsorptionRate != close_walk.KimchiAbsorptionRate {
		t.Fatalf("AbsorptionRate=%.4f want %.4f", cfg.AbsorptionRate, close_walk.KimchiAbsorptionRate)
	}
	if cfg.ImmediateSlippageCapPct != 0.5 {
		t.Fatalf("ImmediateSlippageCapPct=%.4f want 0.5", cfg.ImmediateSlippageCapPct)
	}
	if cfg.StaleThresholdMs != 2000 {
		t.Fatalf("StaleThresholdMs=%d want 2000", cfg.StaleThresholdMs)
	}
}

func TestDefaultCloseWalkFuncs_DelegatesToPackage(t *testing.T) {
	cs := NewCloseService(nil, zerolog.Nop())
	params := close_walk.CloseWalkParams{
		KrBook: &exchange.Orderbook{
			Bids: []exchange.OrderbookEntry{{Price: 100, Quantity: 10}},
		},
		FrBook: &exchange.Orderbook{
			Asks: []exchange.OrderbookEntry{{Price: 0.07, Quantity: 10}},
		},
		Remaining:       10,
		Fx:              1400,
		CloseSide:       "sell",
		Mode:            close_walk.ModeImmediate,
		SlippageCapPct:  0.5,
		RequiredPremium: 0,
		Condition:       close_walk.Above,
	}

	got, err := cs.calcCloseWalk(params)
	if err != nil {
		t.Fatalf("calcCloseWalk err: %v", err)
	}
	want, err := close_walk.CalcCloseDepth(params)
	if err != nil {
		t.Fatalf("close_walk.CalcCloseDepth err: %v", err)
	}
	if got.Qty != want.Qty || got.AvgKrPrice != want.AvgKrPrice || got.AvgFrPrice != want.AvgFrPrice {
		t.Fatalf("calcCloseWalk delegation mismatch: got=%+v want=%+v", got, want)
	}

	gotAbsorbed := cs.applyAbsorption(10, close_walk.KimchiAbsorptionRate)
	wantAbsorbed := close_walk.ApplyAbsorptionRate(10, close_walk.KimchiAbsorptionRate)
	if math.Abs(gotAbsorbed-wantAbsorbed) > 1e-9 {
		t.Fatalf("applyAbsorption delegation mismatch: got=%.8f want=%.8f", gotAbsorbed, wantAbsorbed)
	}
}
