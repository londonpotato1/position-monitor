package services

import (
	"context"
	"strings"
	"testing"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

// 앱 청산은 코인명을 레지스트리로 다시 선물 계약으로 바꾼다 — 바이낸스 CATUSDT(Caterpillar) 청산이 1000CATUSDT 주문으로 바뀌면 안 된다.
func TestCloseUnmatchedFutures_RegistryRemapGuard(t *testing.T) {
	for _, tc := range []struct {
		symbol     string
		wantRefuse bool
	}{
		{"CATUSDT", true},      // 레지스트리가 1000CAT 으로 바꿈 → 주문 없이 거부
		{"1000CATUSDT", false}, // 정상 1000x 계약 → 그대로 청산
	} {
		t.Run(tc.symbol, func(t *testing.T) {
			kr, fr := freshOrderbooks()
			cs, _, ovs := newGradualTestService(nil, false, kr, fr)
			ovs.position = &exchange.Position{Symbol: tc.symbol, Side: "short", Size: 2}

			_, err := cs.closeUnmatchedFutures(context.Background(), "binance", tc.symbol, "short")
			if tc.wantRefuse {
				if err == nil || !strings.Contains(err.Error(), "[MANUAL]") || !strings.Contains(err.Error(), "1000CAT") {
					t.Fatalf("want [MANUAL] refusal naming 1000CAT, got %v", err)
				}
				if len(ovs.futOrders) != 0 {
					t.Fatalf("refused close placed %d futures orders", len(ovs.futOrders))
				}
				return
			}
			if err != nil {
				t.Fatalf("1000CATUSDT close must not be refused: %v", err)
			}
			if len(ovs.futOrders) != 1 || ovs.futOrders[0].Symbol != "1000CAT" {
				t.Fatalf("want one order on 1000CAT, got %+v", ovs.futOrders)
			}
		})
	}
}

func TestGradualCloseUnmatched_RegistryRemapGuard_NoOrderNoInFlight(t *testing.T) {
	kr, fr := freshOrderbooks()
	cs, _, ovs := newGradualTestService(nil, false, kr, fr)
	ovs.position = &exchange.Position{Symbol: "CATUSDT", Side: "short", Size: 2}

	_, err := cs.GradualCloseUnmatched(context.Background(), "binance", "futures", "CATUSDT", "short", 1, true)
	if err == nil || !strings.Contains(err.Error(), "[MANUAL]") || !strings.Contains(err.Error(), "1000CAT") {
		t.Fatalf("want [MANUAL] refusal naming 1000CAT, got %v", err)
	}
	if len(ovs.futOrders) != 0 {
		t.Fatalf("refused gradual close placed %d futures orders", len(ovs.futOrders))
	}
	if key := unmatchedInFlightKey("binance", "futures", "CATUSDT", "short"); cs.IsInFlight(key) {
		t.Fatalf("refusal left in-flight entry %s", key)
	}
}
