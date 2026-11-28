package close_walk

import (
	"math"
	"testing"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

// helper: 호가 슬라이스 빌더.
func ob(bids, asks [][2]float64) *exchange.Orderbook {
	o := &exchange.Orderbook{}
	for _, b := range bids {
		o.Bids = append(o.Bids, exchange.OrderbookEntry{Price: b[0], Quantity: b[1]})
	}
	for _, a := range asks {
		o.Asks = append(o.Asks, exchange.OrderbookEntry{Price: a[0], Quantity: a[1]})
	}
	return o
}

// helper: float 근사 비교 (1e-6 tolerance).
func approx(a, b float64) bool {
	return math.Abs(a-b) < 1e-6
}

// ── Immediate 모드 ──────────────────────────────────────────────────────────

// #1: cap 충분 (1000bps=10%) — 전량 walk.
func TestImmediate_CapAmple_FullWalk(t *testing.T) {
	kr := ob([][2]float64{{100.0, 5}, {99.0, 5}}, nil) // sell → bids 소진
	fr := ob(nil, [][2]float64{{0.07, 100}})           // buy → asks 소진
	r, err := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 10, Fx: 1400,
		CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 10.0,
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !approx(r.Qty, 10) {
		t.Fatalf("qty=%.6f want 10", r.Qty)
	}
	if r.Levels != 2 {
		t.Errorf("levels=%d want 2", r.Levels)
	}
	if r.Mode != ModeImmediate {
		t.Errorf("mode=%v want Immediate", r.Mode)
	}
}

// #2: cap 50bps, 두 번째 레벨에서 cap 초과 — 1단만.
func TestImmediate_CapStop(t *testing.T) {
	// firstKr=100, level2=99 → avg of 5+5 = 99.5 → dev = 0.5/100 = 50bps (정확히 cap)
	// level2 가서 5 더 먹으면 dev = (100*5 + 99*5)/10 = 99.5 → 50bps
	// cap=49bps 면 level2에서 STOP (cap 초과 → 49.5bps not <= 49bps... wait, dev exceed cap if > cap)
	// 우리 코드: deviationBps > cap → STOP. 50 > 49 → STOP.
	kr := ob([][2]float64{{100.0, 5}, {99.0, 5}, {98.0, 5}}, nil)
	fr := ob(nil, [][2]float64{{0.07, 100}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 15, Fx: 1400,
		CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 0.49,
	})
	if !approx(r.Qty, 5) {
		t.Fatalf("qty=%.6f want 5 (level1만)", r.Qty)
	}
	if r.Levels != 1 {
		t.Errorf("levels=%d want 1", r.Levels)
	}
	if r.RejectReason == "" {
		t.Error("RejectReason 채워져야 함 (slipExceed)")
	}
}

// #3: cap 매우 빡빡 (1bps), 첫 레벨도 못 들어감? — 사실 첫 레벨 진입 시 dev=0이라 들어감.
// 두 번째 레벨에서 dev = 0.5/100*10000 = 50bps > 1bps → 1단만.
// → 즉시 STOP은 첫 호가가 매우 비균일해야 가능. 별도 케이스로.
func TestImmediate_CapVeryTight(t *testing.T) {
	// firstKr=100, 1단만 들어가도 dev=0이라 OK. 2단부터 STOP.
	kr := ob([][2]float64{{100.0, 5}, {90.0, 100}}, nil) // 큰 갭
	fr := ob(nil, [][2]float64{{0.07, 1000}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 100, Fx: 1400,
		CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 0.10,
	})
	if !approx(r.Qty, 5) {
		t.Fatalf("qty=%.6f want 5 (1단만)", r.Qty)
	}
}

// #4: close-buy 호가 매핑 정확성 (kr Asks + fr Bids).
func TestImmediate_CloseBuy_OrderbookMapping(t *testing.T) {
	kr := ob(nil, [][2]float64{{100.0, 10}}) // close-buy → asks 소진
	fr := ob([][2]float64{{0.07, 100}}, nil) // close-sell on overseas → bids 소진
	r, err := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 10, Fx: 1400,
		CloseSide: "buy", Mode: ModeImmediate, SlippageCapPct: 1.0,
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !approx(r.Qty, 10) {
		t.Errorf("qty=%.6f want 10", r.Qty)
	}
	if !approx(r.WorstKrPrice, 100.0) {
		t.Errorf("worstKr=%.6f want 100", r.WorstKrPrice)
	}
}

// #5: AvgSlippagePct 계산 정확성.
func TestImmediate_AvgSlippagePct(t *testing.T) {
	// firstKr=100, level2=99, 둘 다 5씩 → avg=99.5 → dev=0.5%
	kr := ob([][2]float64{{100.0, 5}, {99.0, 5}}, nil)
	fr := ob(nil, [][2]float64{{0.07, 1000}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 10, Fx: 1400,
		CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 1.0,
	})
	if !approx(r.Qty, 10) {
		t.Fatalf("qty=%.6f want 10", r.Qty)
	}
	want := 0.5
	if math.Abs(r.AvgSlippagePct-want) > 0.005 {
		t.Errorf("avgSlippagePct=%.4f want ~%.4f", r.AvgSlippagePct, want)
	}
}

// ── Premium 모드 ────────────────────────────────────────────────────────────

// #6: Premium Above 충분 — 전량.
func TestPremium_AboveAmple_FullWalk(t *testing.T) {
	// premium = (kr / (fr*fx)) - 1
	// kr=100, fr=0.05, fx=1400 → 0.05*1400=70 → (100-70)/70 = 0.4285 (42.85%)
	// requiredPremium=0.001 (0.1%) → 충분
	kr := ob([][2]float64{{100.0, 10}}, nil)
	fr := ob(nil, [][2]float64{{0.05, 100}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 10, Fx: 1400,
		CloseSide: "sell", Mode: ModePremium, RequiredPremium: 0.001, Condition: Above,
	})
	if !approx(r.Qty, 10) {
		t.Fatalf("qty=%.6f want 10", r.Qty)
	}
	if r.AvgPremium < 0.4 {
		t.Errorf("avgPremium=%.4f want > 0.4", r.AvgPremium)
	}
}

// #7: Premium Above 부분 — 두번째 레벨이 미달.
func TestPremium_AbovePartial(t *testing.T) {
	// L1: kr=100/fr=0.07 fx=1400 → 0.07*1400=98 → (100-98)/98 = 0.0204 (2.04%)
	// L2: kr=99 → (99-98)/98 = 0.0102 (1.02%)
	// requiredPremium=0.015 (1.5%) → L1 OK, L2 미달 → 1단만
	kr := ob([][2]float64{{100.0, 5}, {99.0, 5}}, nil)
	fr := ob(nil, [][2]float64{{0.07, 1000}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 10, Fx: 1400,
		CloseSide: "sell", Mode: ModePremium, RequiredPremium: 0.015, Condition: Above,
	})
	if !approx(r.Qty, 5) {
		t.Fatalf("qty=%.6f want 5 (L1만)", r.Qty)
	}
	if r.RejectReason == "" {
		t.Error("RejectReason 채워져야 함")
	}
}

// #8: Premium Above 즉시 미달 — qty=0.
func TestPremium_AboveImmediateMiss(t *testing.T) {
	kr := ob([][2]float64{{100.0, 5}}, nil)
	fr := ob(nil, [][2]float64{{0.07, 100}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 5, Fx: 1400,
		CloseSide: "sell", Mode: ModePremium, RequiredPremium: 0.05, Condition: Above,
	})
	if r.Qty != 0 {
		t.Fatalf("qty=%.6f want 0", r.Qty)
	}
	if r.RejectReason == "" {
		t.Error("RejectReason 채워져야 함")
	}
	// L1 진단 정보가 있어야 함 (Qty=0 케이스)
	if r.AvgKrPrice == 0 {
		t.Error("L1 진단 AvgKrPrice 채워져야 함")
	}
}

// #9: Premium Below 충분 — premium 낮은 게 OK인 case.
func TestPremium_BelowAmple(t *testing.T) {
	// premium = -2% (kr=98, fr=0.07, fx=1400 → 0.07*1400=98 → (98-98)/98=0)
	// 더 낮춰: kr=96 → (96-98)/98 = -0.0204
	// Below threshold=-0.01 (-1%), -2.04% <= -1% → OK
	kr := ob([][2]float64{{96.0, 10}}, nil)
	fr := ob(nil, [][2]float64{{0.07, 100}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 10, Fx: 1400,
		CloseSide: "sell", Mode: ModePremium, RequiredPremium: -0.01, Condition: Below,
	})
	if !approx(r.Qty, 10) {
		t.Fatalf("qty=%.6f want 10", r.Qty)
	}
}

// #10: Premium Below 즉시 미달 — premium이 너무 높음.
func TestPremium_BelowImmediateMiss(t *testing.T) {
	// L1: kr=100, fr=0.05, fx=1400 → 0.05*1400=70 → +0.4285 (42.85%)
	// Below threshold=-0.01 → 미달
	kr := ob([][2]float64{{100.0, 5}}, nil)
	fr := ob(nil, [][2]float64{{0.05, 100}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 5, Fx: 1400,
		CloseSide: "sell", Mode: ModePremium, RequiredPremium: -0.01, Condition: Below,
	})
	if r.Qty != 0 {
		t.Fatalf("qty=%.6f want 0", r.Qty)
	}
}

// ── 일반 (양 모드 공통) ─────────────────────────────────────────────────────

// #11: remaining < 호가 깊이 — 조기 종료.
func TestRemainingLessThanDepth(t *testing.T) {
	kr := ob([][2]float64{{100.0, 100}}, nil)
	fr := ob(nil, [][2]float64{{0.07, 100}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 3, Fx: 1400,
		CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 10.0,
	})
	if !approx(r.Qty, 3) {
		t.Errorf("qty=%.6f want 3", r.Qty)
	}
}

// #12: qty mismatch (KR depth << FR depth) — KR이 bottleneck.
func TestQtyMismatch_KRBottleneck(t *testing.T) {
	kr := ob([][2]float64{{100.0, 2}}, nil) // KR 2개만
	fr := ob(nil, [][2]float64{{0.07, 1000}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 10, Fx: 1400,
		CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 10.0,
	})
	if !approx(r.Qty, 2) {
		t.Errorf("qty=%.6f want 2 (KR bottleneck)", r.Qty)
	}
}

// #13: 빈 호가창.
func TestEmptyBook(t *testing.T) {
	cases := []struct {
		name string
		kr   *exchange.Orderbook
		fr   *exchange.Orderbook
	}{
		{"kr empty bids", ob(nil, nil), ob(nil, [][2]float64{{0.07, 100}})},
		{"fr empty asks", ob([][2]float64{{100.0, 5}}, nil), ob(nil, nil)},
		{"both empty", ob(nil, nil), ob(nil, nil)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := CalcCloseDepth(CloseWalkParams{
				KrBook: c.kr, FrBook: c.fr, Remaining: 10, Fx: 1400,
				CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 1.0,
			})
			if err != nil {
				t.Fatalf("err: %v (빈 호가창은 RejectReason 반환 — 에러 아님)", err)
			}
			if r.Qty != 0 {
				t.Errorf("qty=%.6f want 0", r.Qty)
			}
			if r.RejectReason == "" {
				t.Error("RejectReason 채워져야 함")
			}
		})
	}
}

// #14: invalid 입력 — nil book, fx<=0, CloseSide 잘못.
func TestInvalidInputs(t *testing.T) {
	validBook := ob([][2]float64{{100, 10}}, [][2]float64{{0.07, 100}})
	cases := []struct {
		name string
		p    CloseWalkParams
	}{
		{"nil KrBook", CloseWalkParams{KrBook: nil, FrBook: validBook, Remaining: 10, Fx: 1400, CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 100}},
		{"nil FrBook", CloseWalkParams{KrBook: validBook, FrBook: nil, Remaining: 10, Fx: 1400, CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 100}},
		{"fx<=0", CloseWalkParams{KrBook: validBook, FrBook: validBook, Remaining: 10, Fx: 0, CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 100}},
		{"invalid CloseSide", CloseWalkParams{KrBook: validBook, FrBook: validBook, Remaining: 10, Fx: 1400, CloseSide: "long", Mode: ModeImmediate, SlippageCapPct: 100}},
		{"Immediate cap=0", CloseWalkParams{KrBook: validBook, FrBook: validBook, Remaining: 10, Fx: 1400, CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 0}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := CalcCloseDepth(c.p)
			if err == nil {
				t.Error("err 반환되어야 함")
			}
		})
	}
}

// #15: remaining=0 edge.
func TestRemainingZero(t *testing.T) {
	kr := ob([][2]float64{{100, 10}}, nil)
	fr := ob(nil, [][2]float64{{0.07, 100}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 0, Fx: 1400,
		CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 1.0,
	})
	if r.Qty != 0 {
		t.Errorf("qty=%.6f want 0", r.Qty)
	}
	if r.RejectReason != "remaining<=0" {
		t.Errorf("RejectReason=%q want 'remaining<=0'", r.RejectReason)
	}
}

// #16: WorstKrPrice / WorstFrPrice 추적 — 마지막 사용 레벨.
func TestWorstPrices(t *testing.T) {
	kr := ob([][2]float64{{100, 5}, {99, 5}, {98, 5}}, nil)
	fr := ob(nil, [][2]float64{{0.07, 100}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 10, Fx: 1400,
		CloseSide: "sell", Mode: ModeImmediate, SlippageCapPct: 10.0,
	})
	if !approx(r.Qty, 10) {
		t.Fatalf("qty=%.6f want 10", r.Qty)
	}
	// L2까지 사용 → WorstKrPrice = 99
	if !approx(r.WorstKrPrice, 99) {
		t.Errorf("worstKr=%.6f want 99", r.WorstKrPrice)
	}
}

// ── helper 함수 테스트 ──────────────────────────────────────────────────────

// #17: CalcCloseOverseasPriceCap 방향별 버퍼.
func TestCalcCloseOverseasPriceCap(t *testing.T) {
	cases := []struct {
		side string
		px   float64
		want float64
	}{
		{"sell", 100, 100 * 1.0005}, // 국내 sell + 해외 buy
		{"buy", 100, 100 * 0.9995},  // 국내 buy + 해외 sell
		{"sell", 0, 0},              // zero → fallback
		{"invalid", 100, 0},         // unknown side
	}
	for _, c := range cases {
		got := CalcCloseOverseasPriceCap(c.px, c.side)
		if !approx(got, c.want) {
			t.Errorf("side=%s px=%.4f got=%.4f want=%.4f", c.side, c.px, got, c.want)
		}
	}
}

// #18: CalcCloseDomesticFloor 방향별 버퍼.
func TestCalcCloseDomesticFloor(t *testing.T) {
	cases := []struct {
		side string
		px   float64
		want float64
	}{
		{"sell", 100, 100 * 0.9995}, // 받을 가격 floor
		{"buy", 100, 100 * 1.0005},  // 지불 가격 ceiling
		{"sell", 0, 0},
	}
	for _, c := range cases {
		got := CalcCloseDomesticFloor(c.px, c.side)
		if !approx(got, c.want) {
			t.Errorf("side=%s px=%.4f got=%.4f want=%.4f", c.side, c.px, got, c.want)
		}
	}
}

// #19: ThresholdCondition.Check 정확성.
func TestThresholdCondition_Check(t *testing.T) {
	cases := []struct {
		c    ThresholdCondition
		prem float64
		thr  float64
		want bool
	}{
		{Above, 0.02, 0.01, true},   // 2% >= 1% ✓
		{Above, 0.005, 0.01, false}, // 0.5% < 1% ✗
		{Below, -0.02, -0.01, true}, // -2% <= -1% ✓
		{Below, 0.0, -0.01, false},  // 0% > -1% ✗
		{Above, 0.01, 0.01, true},   // == 경계
		{Below, -0.01, -0.01, true}, // == 경계
	}
	for _, c := range cases {
		got := c.c.Check(c.prem, c.thr)
		if got != c.want {
			t.Errorf("c=%v prem=%.4f thr=%.4f got=%v want=%v", c.c, c.prem, c.thr, got, c.want)
		}
	}
}

// ── ApplyAbsorptionRate (Mode A 후처리) ─────────────────────────────────────

// #21: 정상 40% 적용.
func TestApplyAbsorptionRate_Normal(t *testing.T) {
	cases := []struct {
		walkQty, rate, want float64
	}{
		{100, 40, 40},   // 100 × 40% = 40
		{50, 40, 20},    // 50 × 40% = 20
		{10, 30, 3},     // 30%도 정상 동작
		{1.5, 50, 0.75}, // 50%
	}
	for _, c := range cases {
		got := ApplyAbsorptionRate(c.walkQty, c.rate)
		if !approx(got, c.want) {
			t.Errorf("ApplyAbsorptionRate(%.2f, %.2f) = %.6f, want %.6f", c.walkQty, c.rate, got, c.want)
		}
	}
}

// #22: 비활성 가드 — rate <= 0 또는 >= 100 → 원본 qty.
func TestApplyAbsorptionRate_Disabled(t *testing.T) {
	cases := []struct {
		walkQty, rate, want float64
		label               string
	}{
		{100, 0, 100, "rate=0"},
		{100, -10, 100, "rate<0"},
		{100, 100, 100, "rate=100"},
		{100, 150, 100, "rate>100"},
	}
	for _, c := range cases {
		got := ApplyAbsorptionRate(c.walkQty, c.rate)
		if !approx(got, c.want) {
			t.Errorf("[%s] got=%.6f want=%.6f", c.label, got, c.want)
		}
	}
}

// #23: walkQty <= 0 → 0 반환.
func TestApplyAbsorptionRate_ZeroQty(t *testing.T) {
	cases := []struct {
		walkQty, rate float64
	}{
		{0, 40},
		{-5, 40},
	}
	for _, c := range cases {
		got := ApplyAbsorptionRate(c.walkQty, c.rate)
		if got != 0 {
			t.Errorf("walkQty=%.2f rate=%.2f got=%.6f want 0", c.walkQty, c.rate, got)
		}
	}
}

// #24: NaN/Inf 가드 — walkQty가 비정상 → 0, rate가 비정상 → 원본 (자금 직접 코드 안전 가드).
func TestApplyAbsorptionRate_NaNInf(t *testing.T) {
	nan := math.NaN()
	posInf := math.Inf(1)
	negInf := math.Inf(-1)

	// walkQty가 NaN/Inf → 0 (계산 신뢰 불가)
	if ApplyAbsorptionRate(nan, 40) != 0 {
		t.Error("walkQty NaN → 0 기대")
	}
	if ApplyAbsorptionRate(posInf, 40) != 0 {
		t.Error("walkQty +Inf → 0 기대")
	}
	if ApplyAbsorptionRate(negInf, 40) != 0 {
		t.Error("walkQty -Inf → 0 기대")
	}

	// rate가 NaN/Inf → 원본 qty (다른 봇 패턴 — fail-open)
	if got := ApplyAbsorptionRate(100, nan); got != 100 {
		t.Errorf("rate NaN → 원본 100 기대, got %.6f", got)
	}
	if got := ApplyAbsorptionRate(100, posInf); got != 100 {
		t.Errorf("rate +Inf → 원본 100 기대, got %.6f", got)
	}
}

// #25: 다른 봇 기본값(40%) — 상수 사용.
func TestApplyAbsorptionRate_KimchiDefault(t *testing.T) {
	want := 100 * (KimchiAbsorptionRate / 100.0) // 40
	got := ApplyAbsorptionRate(100, KimchiAbsorptionRate)
	if !approx(got, want) {
		t.Errorf("KimchiAbsorptionRate=%.2f, walkQty=100 → got=%.6f want=%.6f",
			KimchiAbsorptionRate, got, want)
	}
	if KimchiAbsorptionRate != 40.0 {
		t.Errorf("KimchiAbsorptionRate=%.2f, want 40.0 (다른 봇 walk 동일)", KimchiAbsorptionRate)
	}
}

// ── 기존 테스트 ─────────────────────────────────────────────────────────────

// #20: AvgPremium 가중평균 계산.
func TestAvgPremiumWeighted(t *testing.T) {
	// L1: 5개 @ kr=100, fr=0.07 → premium = (100/(0.07*1400))-1 = 0.0204
	// L2: 5개 @ kr=99, fr=0.07 → premium = (99/98)-1 = 0.0102
	// 가중평균 가격: (100*5 + 99*5)/10 = 99.5
	// AvgPremium = (99.5 / 98) - 1 = 0.01530...
	kr := ob([][2]float64{{100, 5}, {99, 5}}, nil)
	fr := ob(nil, [][2]float64{{0.07, 1000}})
	r, _ := CalcCloseDepth(CloseWalkParams{
		KrBook: kr, FrBook: fr, Remaining: 10, Fx: 1400,
		CloseSide: "sell", Mode: ModePremium, RequiredPremium: 0.005, Condition: Above,
	})
	if !approx(r.Qty, 10) {
		t.Fatalf("qty=%.6f want 10", r.Qty)
	}
	want := (99.5 / 98.0) - 1
	if math.Abs(r.AvgPremium-want) > 1e-4 {
		t.Errorf("avgPremium=%.6f want %.6f", r.AvgPremium, want)
	}
}
