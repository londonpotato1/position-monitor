package services

import (
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	localdb "github.com/londonpotato1/position-monitor/internal/db"
)

// autoLeg 미매칭 선물 leg (청산가 없음 → 단계 알림 없음). 규모 = size × mark.
func autoLeg(ex, sym, side string, size, mark, entry float64) HedgedPositionLeg {
	return HedgedPositionLeg{Exchange: ex, MarketType: "futures", Symbol: sym, Side: side, Size: size, MarkPrice: mark, EntryPrice: entry, Leverage: 3}
}

// autoRow DB 의 enabled·auto (행 없음 = -1, -1).
func (h *liqHarness) autoRow(ex, sym string) (enabled, auto int) {
	h.t.Helper()
	enabled, auto = -1, -1
	if err := h.s.db.QueryRow(`SELECT enabled, auto FROM liq_alert_keys WHERE exchange = ? AND symbol = ?`, ex, sym).Scan(&enabled, &auto); err != nil && !strings.Contains(err.Error(), "no rows") {
		h.t.Fatalf("autoRow: %v", err)
	}
	return enabled, auto
}

// oldLiqDB auto 열이 생기기 전 스키마의 DB 를 만든다.
func oldLiqDB(t *testing.T, rows string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "liq_alerts.db")
	db, err := localdb.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE liq_alert_keys (exchange TEXT NOT NULL, symbol TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 0,
		rise_level REAL NOT NULL DEFAULT 0, PRIMARY KEY (exchange, symbol)); ` + rows); err != nil {
		t.Fatalf("old schema: %v", err)
	}
	return path
}

// 3000 초과 → 자동 ON (DB auto=1), 같은 평가에서 감시 시작. 정확히 3000 이하는 ON 안 함.
func TestLiqAutoOnAboveThreshold(t *testing.T) {
	h := newLiqTest(t)
	h.snap.Unmatched = []HedgedPositionLeg{
		autoLeg("bybit", "BTCUSDT", "short", 100, 30.01, 30), // 3001
		autoLeg("binance", "ETHUSDT", "short", 100, 30, 40),  // mark 3000 (진입가 기준은 4000 이어도 ON 은 mark 기준)
		autoLeg("bitget", "SOLUSDT", "long", 10, 100, 100),   // 1000
	}
	h.tick(5 * time.Second)
	if !h.s.on[liqKey{"bybit", "BTCUSDT"}] || len(h.s.on) != 1 {
		t.Fatalf("only bybit BTCUSDT (>3000) must be auto-on: %v", h.s.on)
	}
	if en, auto := h.autoRow("bybit", "BTCUSDT"); en != 1 || auto != liqAutoOn {
		t.Fatalf("persist: enabled=%d auto=%d", en, auto)
	}
	if en, _ := h.autoRow("binance", "ETHUSDT"); en != -1 {
		t.Fatalf("at 3000 no row must be written: enabled=%d", en)
	}
	if len(h.sent) != 1 || !strings.Contains(h.sent[0], "모니터링 시작 (ON 1개)") || h.s.state[liqKey{"bybit", "BTCUSDT"}] == nil {
		t.Fatalf("auto-on key must be judged in the same tick: %q", h.sent)
	}
	if st := h.s.Status(); len(st.Keys) != 1 || st.Keys[0].Symbol != "BTCUSDT" {
		t.Fatalf("status (UI toggle) must show the auto-on key: %+v", st.Keys)
	}
}

// 기존 DB (auto 열 없음) 의 enabled=0 행은 막힘이 아니다 → 3000 초과면 자동 ON.
func TestLiqAutoLegacyDisabledRowGetsAutoOn(t *testing.T) {
	h := newLiqHarness(t, oldLiqDB(t, `INSERT INTO liq_alert_keys VALUES ('bybit', 'BTCUSDT', 0, 0);`))
	h.snap.Unmatched = []HedgedPositionLeg{autoLeg("bybit", "BTCUSDT", "short", 100, 40, 40)}
	h.tick(5 * time.Second)
	if !h.s.on[liqKey{"bybit", "BTCUSDT"}] {
		t.Fatalf("legacy enabled=0 row must be auto-on")
	}
	if en, auto := h.autoRow("bybit", "BTCUSDT"); en != 1 || auto != liqAutoOn {
		t.Fatalf("persist: enabled=%d auto=%d", en, auto)
	}
}

// 자동 ON 뒤 수동 OFF → 다시 자동 ON 안 함 (DB auto=2, 재시작 후에도).
func TestLiqAutoManualOffBlocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "liq_alerts.db")
	h := newLiqHarness(t, path)
	h.snap.Unmatched = []HedgedPositionLeg{autoLeg("bybit", "BTCUSDT", "short", 100, 40, 40)}
	h.tick(5 * time.Second)
	if err := h.s.SetEnabled("bybit", "BTCUSDT", false); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	h.tick(5 * time.Second)
	if h.s.on[liqKey{"bybit", "BTCUSDT"}] {
		t.Fatalf("manual OFF must block auto-on")
	}
	if en, auto := h.autoRow("bybit", "BTCUSDT"); en != 0 || auto != liqAutoBlocked {
		t.Fatalf("persist: enabled=%d auto=%d", en, auto)
	}
	h.s.Close()
	h2 := newLiqHarness(t, path)
	h2.snap.Unmatched = h.snap.Unmatched
	h2.tick(5 * time.Second)
	if h2.s.on[liqKey{"bybit", "BTCUSDT"}] {
		t.Fatalf("block must survive restart")
	}
}

// 막힌 키의 포지션이 새 정상 스냅샷 2번 연속 없으면 막음 해제 → 새 포지션은 다시 자동 ON.
// 거래소 끊김·오래된 스냅샷·조회 실패는 세지 않고, 같은 스냅샷은 한 번만, 중간에 포지션이 보이면 처음부터.
func TestLiqAutoBlockClearedWhenPositionGone(t *testing.T) {
	h := newLiqTest(t)
	k := liqKey{"bybit", "BTCUSDT"}
	big := []HedgedPositionLeg{autoLeg("bybit", "BTCUSDT", "short", 100, 40, 40)}
	h.snap.Unmatched = big
	h.tick(5 * time.Second)
	if err := h.s.SetEnabled("bybit", "BTCUSDT", false); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	h.snap.Unmatched = nil
	h.up = false
	h.tick(5 * time.Second)
	h.up = true
	h.now = h.now.Add(time.Minute) // 오래된 스냅샷
	h.s.evaluate(nil)
	h.snap.FailedExchanges = []FailedExchange{{Exchange: "bybit", Scope: "futures"}}
	h.tick(5 * time.Second)
	if h.s.auto[k] != liqAutoBlocked {
		t.Fatalf("block must stay while the snapshot cannot be trusted: %v", h.s.auto)
	}
	h.snap.FailedExchanges = nil
	for i, step := range []func(){
		func() { h.tick(5 * time.Second) },                               // 빈 스냅샷 1번째
		func() { h.now = h.now.Add(5 * time.Second); h.s.evaluate(nil) }, // 같은 스냅샷 다시 → 세지 않음
		func() { h.snap.Unmatched = big; h.tick(5 * time.Second) },       // 포지션 다시 보임 → 처음부터
		func() { h.snap.Unmatched = nil; h.tick(5 * time.Second) },       // 빈 스냅샷 1번째
	} {
		step()
		if h.s.auto[k] != liqAutoBlocked || h.s.on[k] {
			t.Fatalf("step %d: block must stay until 2 consecutive fresh empty snapshots: auto=%v on=%v", i, h.s.auto, h.s.on)
		}
	}
	h.tick(5 * time.Second) // 빈 스냅샷 2번째
	if _, ok := h.s.auto[k]; ok {
		t.Fatalf("block must clear when the position is gone: %v", h.s.auto)
	}
	if en, auto := h.autoRow("bybit", "BTCUSDT"); en != 0 || auto != 0 {
		t.Fatalf("persist: enabled=%d auto=%d", en, auto)
	}
	h.snap.Unmatched = big
	h.tick(5 * time.Second)
	if !h.s.on[k] || h.s.auto[k] != liqAutoOn {
		t.Fatalf("new position after block reset must auto-on")
	}
}

// 자동 OFF 는 mark·진입가 기준 둘 다 3000 미만일 때만 — 롱이 떨어져 mark 규모만 줄면 유지. OFF 뒤 다시 커지면 다시 자동 ON.
func TestLiqAutoOffNeedsMarkAndEntryBelow(t *testing.T) {
	h := newLiqTest(t)
	k := liqKey{"binance", "BTCUSDT"}
	h.snap.Unmatched = []HedgedPositionLeg{autoLeg("binance", "BTCUSDT", "long", 100, 40, 40)}
	h.tick(5 * time.Second)
	if !h.s.on[k] {
		t.Fatalf("setup: auto-on")
	}
	h.snap.Unmatched[0].MarkPrice = 20 // mark 2000, 진입 4000
	h.tick(5 * time.Second)
	if !h.s.on[k] {
		t.Fatalf("losing long (entry notional 4000) must stay on")
	}
	h.snap.Unmatched[0].EntryPrice = 29.99 // 진입 2999
	h.tick(5 * time.Second)
	if h.s.on[k] || h.s.state[k] == nil {
		t.Fatalf("both below 3000 → auto-off, tier state kept")
	}
	if en, auto := h.autoRow("binance", "BTCUSDT"); en != 0 || auto != 0 {
		t.Fatalf("persist (auto-off is not a block): enabled=%d auto=%d", en, auto)
	}
	h.snap.Unmatched[0].MarkPrice = 31
	h.tick(5 * time.Second)
	if !h.s.on[k] {
		t.Fatalf("auto-off key must auto-on again above 3000")
	}
}

// 총수량 0·포지션 없음 (사라짐·ADL) 에는 자동 OFF 하지 않는다 → 기존 안전망이 사라짐을 알린다.
func TestLiqAutoNoOffWhenPositionZeroOrGone(t *testing.T) {
	h := newLiqTest(t)
	k := liqKey{"bybit", "BTCUSDT"}
	h.snap.Unmatched = []HedgedPositionLeg{autoLeg("bybit", "BTCUSDT", "short", 100, 40, 40)}
	h.tick(5 * time.Second)
	h.snap.Unmatched[0].Size = 0
	h.tick(5 * time.Second)
	h.snap.Unmatched = nil
	h.tick(5 * time.Second)
	if !h.s.on[k] || h.s.auto[k] != liqAutoOn {
		t.Fatalf("zero / gone position must not auto-off")
	}
	if !strings.Contains(h.last(), "[포지션 사라짐] bybit BTCUSDT") {
		t.Fatalf("safety net must still report the vanish: %q", h.sent)
	}
}

// 20% 넘게 줄어 두 규모 모두 3000 미만이 된 평가에서는 OFF 보류 → [포지션 급감] 이 먼저 나가고, 전송 성공 다음 평가에서 OFF.
// 전송이 실패하는 동안은 텔레그램 기준이 그대로라 ON 유지.
func TestLiqAutoOffWaitsForDropAlert(t *testing.T) {
	for _, fails := range []int{0, 2} {
		h := newLiqTest(t)
		k := liqKey{"bybit", "BTCUSDT"}
		h.snap.Unmatched = []HedgedPositionLeg{autoLeg("bybit", "BTCUSDT", "short", 100, 40, 40)}
		h.tick(5 * time.Second)
		h.snap.Unmatched[0].Size = 50 // 4000 → 2000 (-50%)
		for i := range fails {
			h.fail = []error{errors.New("send failed")}
			h.tick(5 * time.Second)
			if !h.s.on[k] {
				t.Fatalf("fails=%d attempt %d: must stay on while the drop alert is unsent", fails, i)
			}
		}
		h.tick(5 * time.Second)
		if !h.s.on[k] || !strings.Contains(h.last(), "[포지션 급감] bybit BTCUSDT — 100 → 50 (-50%)") {
			t.Fatalf("fails=%d: drop alert must go out with the key still on: on=%v sent=%q", fails, h.s.on[k], h.sent)
		}
		h.tick(5 * time.Second)
		if h.s.on[k] {
			t.Fatalf("fails=%d: auto-off after the drop alert was delivered", fails)
		}
	}
}

// 청산 근접 숏이 3000 을 오가며 자동 OFF/ON 을 반복해도 현재 단계 알림·음성은 1번 (다시 켤 때 재알림 없음).
// OFF 동안 수량이 줄었다가 다시 켜져도 옛 안전망 기준으로 [포지션 급감]·[포지션 사라짐] 을 내지 않는다.
func TestLiqAutoFlappingDoesNotReannounce(t *testing.T) {
	h := newLiqTest(t)
	k := liqKey{"bybit", "BTCUSDT"}
	leg := autoLeg("bybit", "BTCUSDT", "short", 100, 30.01, 29) // 진입 기준 2900
	leg.LiquidationPrice = fp(33)                               // 청산까지 약 10% → ≤15% 단계 (긴급, 반복 15분)
	h.snap.Unmatched = []HedgedPositionLeg{leg}
	for i := range 10 {
		h.snap.Unmatched[0].MarkPrice = []float64{30.01, 29.99}[i%2] // 3001 / 2999
		h.tick(5 * time.Second)
		if h.s.on[k] != (i%2 == 0) {
			t.Fatalf("tick %d: flapping setup: on=%v", i, h.s.on[k])
		}
	}
	u := &h.snap.Unmatched[0]
	u.Size, u.EntryPrice, u.MarkPrice, u.LiquidationPrice = 75, 40, 29, fp(32) // OFF 중 25% 감소 (같은 단계)
	h.tick(5 * time.Second)
	u.MarkPrice, u.LiquidationPrice = 40.1, fp(44) // 3007.5 → 다시 ON (같은 단계)
	h.tick(5 * time.Second)
	if !h.s.on[k] {
		t.Fatalf("setup: re-on after the reduced period")
	}
	if len(h.sent) != liqUrgentCopies || !strings.Contains(h.sent[0], "[청산 근접 ≤15%]") {
		t.Fatalf("tier alert must be sent once (one urgent burst), not per re-on: %d messages %q", len(h.sent), h.sent)
	}
	var tiers []string
	for len(h.s.voice) > 0 {
		for _, v := range <-h.s.voice {
			tiers = append(tiers, v.sentence)
		}
	}
	if len(tiers) != 1 || tiers[0] != "tier_15" {
		t.Fatalf("voice must announce the tier once, no cut/gone: %q", tiers)
	}
}

// [감시 불가] 를 보낸 키는 [감시 복구] 가 나가는 평가에서는 자동 OFF 보류, 다음 평가에서 OFF.
func TestLiqAutoOffWaitsForDownFollowUp(t *testing.T) {
	h := newLiqTest(t)
	k := liqKey{"bybit", "BTCUSDT"}
	h.snap.Unmatched = []HedgedPositionLeg{autoLeg("bybit", "BTCUSDT", "short", 100, 40, 40)}
	h.tick(5 * time.Second)
	h.now = h.now.Add(35 * time.Second) // 오래된 스냅샷 → 감시 불가 시작
	h.s.evaluate(nil)
	h.now = h.now.Add(65 * time.Second)
	h.s.evaluate(nil)
	if !strings.Contains(h.last(), "[감시 불가] bybit BTCUSDT") {
		t.Fatalf("setup: down alert: %q", h.sent)
	}
	h.snap.Unmatched[0].MarkPrice, h.snap.Unmatched[0].EntryPrice = 29, 29 // 둘 다 2900
	h.tick(5 * time.Second)
	if !h.s.on[k] || !strings.Contains(h.last(), "[감시 복구] bybit BTCUSDT") {
		t.Fatalf("recovery must go out with the key still on: on=%v last=%q", h.s.on[k], h.last())
	}
	h.tick(5 * time.Second)
	if h.s.on[k] {
		t.Fatalf("auto-off after the recovery was delivered")
	}
}

// shallowLegs bybit BTCUSDT 숏 4000 (자동 ON) / 2900 (자동 OFF), 둘 다 청산까지 65% → ≤70% 단계 (반복 없음).
func shallowLegs() (big, small HedgedPositionLeg) {
	big = autoLeg("bybit", "BTCUSDT", "short", 100, 40, 40)
	big.LiquidationPrice = fp(66)
	small = big
	small.MarkPrice, small.EntryPrice, small.LiquidationPrice = 29, 29, fp(47.85)
	return big, small
}

// 자동 OFF 키가 남긴 단계 상태는 새 정상 스냅샷 2번 연속 포지션 없음에 버린다 → 같은 심볼 새 포지션이 같은 얕은 단계 (반복 없음) 여도 다시 알림.
// 빈 스냅샷 1번이면 그대로 (재알림 없음).
func TestLiqAutoOffStateDroppedWhenPositionGone(t *testing.T) {
	for _, empties := range []int{1, 2} {
		h := newLiqTest(t)
		k := liqKey{"bybit", "BTCUSDT"}
		big, small := shallowLegs()
		h.snap.Unmatched = []HedgedPositionLeg{big}
		h.tick(5 * time.Second)
		h.snap.Unmatched = []HedgedPositionLeg{small}
		h.tick(5 * time.Second)
		if h.s.on[k] || h.s.state[k] == nil || len(h.sent) != 1 || !strings.Contains(h.sent[0], "[청산 근접 ≤70%]") {
			t.Fatalf("empties=%d setup: announce once, then auto-off keeping state: on=%v sent=%q", empties, h.s.on[k], h.sent)
		}
		h.snap.Unmatched = nil
		for range empties {
			h.tick(5 * time.Second)
		}
		if (h.s.state[k] == nil) != (empties == 2) {
			t.Fatalf("empties=%d: state dropped=%v", empties, h.s.state[k] == nil)
		}
		h.snap.Unmatched = []HedgedPositionLeg{big} // 같은 심볼 새 포지션
		h.tick(5 * time.Second)
		if want := empties; !h.s.on[k] || len(h.sent) != want || (want == 2 && !strings.Contains(h.last(), "[청산 근접 ≤70%]")) {
			t.Fatalf("empties=%d: want %d messages (re-announce only after the state reset): %q", empties, want, h.sent)
		}
	}
}

// 자동 OFF 중 본 빈 스냅샷 1번이 자동 ON·수동 OFF 뒤로 이어지지 않는다 → 수동 OFF 막음은 새로 빈 스냅샷 2번이 필요.
func TestLiqAutoEmptyCountDoesNotCarryOver(t *testing.T) {
	h := newLiqTest(t)
	k := liqKey{"bybit", "BTCUSDT"}
	big, small := shallowLegs()
	for _, legs := range [][]HedgedPositionLeg{{big}, {small}, nil, {big}} { // 자동 ON → 자동 OFF → 빈 1번 → 자동 ON
		h.snap.Unmatched = legs
		h.tick(5 * time.Second)
	}
	if !h.s.on[k] {
		t.Fatalf("setup: auto-on again")
	}
	if err := h.s.SetEnabled("bybit", "BTCUSDT", false); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	h.snap.Unmatched = nil
	h.tick(5 * time.Second)
	if h.s.auto[k] != liqAutoBlocked {
		t.Fatalf("one empty snapshot after manual OFF must not clear the block: %v", h.s.auto)
	}
	h.snap.Unmatched = []HedgedPositionLeg{big}
	h.tick(5 * time.Second)
	if h.s.on[k] {
		t.Fatalf("manual OFF must hold when the position reappears")
	}
	// 막힌 키가 빈 1번을 본 뒤 평가 사이에 수동 ON→OFF (화면은 더 새 캐시를 본다) → 다시 빈 2번이 필요
	h.snap.Unmatched = nil
	h.tick(5 * time.Second)
	h.on("bybit", "BTCUSDT")
	if err := h.s.SetEnabled("bybit", "BTCUSDT", false); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	h.tick(5 * time.Second)
	if h.s.auto[k] != liqAutoBlocked {
		t.Fatalf("manual ON→OFF must restart the empty count: %v", h.s.auto)
	}
}

// 자동 OFF 뒤 수동 ON → 현재 단계를 즉시 1번 알림 (SetEnabled 계약).
func TestLiqAutoManualOnAfterAutoOffAnnounces(t *testing.T) {
	h := newLiqTest(t)
	k := liqKey{"bybit", "BTCUSDT"}
	big, small := shallowLegs()
	h.snap.Unmatched = []HedgedPositionLeg{big}
	h.tick(5 * time.Second)
	h.snap.Unmatched = []HedgedPositionLeg{small}
	h.tick(5 * time.Second)
	if h.s.on[k] || len(h.sent) != 1 {
		t.Fatalf("setup: announced once then auto-off: on=%v sent=%q", h.s.on[k], h.sent)
	}
	h.on("bybit", "BTCUSDT")
	h.tick(5 * time.Second)
	h.tick(5 * time.Second)
	if len(h.sent) != 2 || !strings.Contains(h.last(), "[청산 근접 ≤70%]") {
		t.Fatalf("manual ON after auto-off must announce the current tier once: %q", h.sent)
	}
}

// 헷지 sf 선물 leg 와 같은 키의 미매칭 선물 잔여분은 합친 수량으로 규모를 본다 (각각 1600, 합 3200).
func TestLiqAutoUsesTotalOfHedgeAndUnmatched(t *testing.T) {
	h := newLiqTest(t)
	k := liqKey{"bybit", "BTCUSDT"}
	p := sfPair("bybit", "BTCUSDT", 150) // mark·진입 40
	p.FuturesLeg.Size, p.MatchedSize = 40, 40
	h.snap.Pairs = []HedgedPositionPair{p}
	h.tick(5 * time.Second)
	if h.s.on[k] {
		t.Fatalf("hedge leg alone (1600) must not auto-on")
	}
	h.snap.Unmatched = []HedgedPositionLeg{autoLeg("bybit", "BTCUSDT", "short", 40, 40, 40)}
	h.tick(5 * time.Second)
	if !h.s.on[k] {
		t.Fatalf("hedge + unmatched remainder (3200) must auto-on")
	}
}

// 수동 ON (처음부터, 또는 자동 ON 뒤 다시 수동 ON) 은 작아져도 자동 OFF 안 함.
func TestLiqAutoManualOnNeverAutoOff(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "ETHUSDT")
	h.snap.Unmatched = []HedgedPositionLeg{
		autoLeg("bybit", "ETHUSDT", "short", 1, 10, 10),
		autoLeg("bybit", "BTCUSDT", "short", 100, 40, 40),
	}
	h.tick(5 * time.Second)
	h.on("bybit", "BTCUSDT") // 자동 ON 키를 수동 ON → 수동 키
	h.snap.Unmatched[1].Size = 1
	h.tick(5 * time.Second)
	for _, sym := range []string{"ETHUSDT", "BTCUSDT"} {
		if !h.s.on[liqKey{"bybit", sym}] {
			t.Fatalf("manual-on %s must never auto-off", sym)
		}
		if en, auto := h.autoRow("bybit", sym); en != 1 || auto != 0 {
			t.Fatalf("persist %s: enabled=%d auto=%d", sym, en, auto)
		}
	}
}

// 대상 밖 (OKX·Gate·USDT 아닌 심볼·선선 leg) 은 커도 자동 ON 안 함.
func TestLiqAutoIneligibleUntouched(t *testing.T) {
	h := newLiqTest(t)
	h.snap.Unmatched = []HedgedPositionLeg{
		autoLeg("okx", "BTC-USDT-SWAP", "short", 100, 40, 40),
		autoLeg("gate", "BTC_USDT", "short", 100, 40, 40),
		autoLeg("binance", "BTCUSDC", "short", 100, 40, 40),
	}
	long, short := autoLeg("binance", "ETHUSDT", "long", 100, 40, 40), autoLeg("bybit", "ETHUSDT", "short", 100, 40, 40)
	h.snap.Pairs = []HedgedPositionPair{ffPair(&long, &short)} // 선선 leg 는 알림 행·토글이 없다
	h.tick(5 * time.Second)
	if len(h.s.on) != 0 || len(h.sent) != 0 {
		t.Fatalf("ineligible keys must not be auto-on: on=%v sent=%q", h.s.on, h.sent)
	}
}

// 오래된 스냅샷·거래소 끊김·선물 조회 실패·불량 가격·전달 불가 → 자동 ON/OFF 없음.
func TestLiqAutoNoChangeWhenUntrusted(t *testing.T) {
	h := newLiqTest(t)
	k := liqKey{"bybit", "BTCUSDT"}
	h.snap.Unmatched = []HedgedPositionLeg{autoLeg("bybit", "BTCUSDT", "short", 100, 40, 40)}
	leg := &h.snap.Unmatched[0]
	badPrice := func(p *float64, v float64) { // 한 번만 불량 가격으로 평가하고 되돌린다
		old := *p
		*p = v
		h.tick(5 * time.Second)
		*p = old
	}
	steps := []struct {
		name string
		set  func()
	}{
		{"stale", func() { h.now = h.now.Add(time.Minute); h.s.evaluate(nil) }},
		{"down", func() { h.up = false; h.tick(5 * time.Second); h.up = true }},
		{"failed", func() {
			h.snap.FailedExchanges = []FailedExchange{{Exchange: "bybit", Scope: "futures"}}
			h.tick(5 * time.Second)
			h.snap.FailedExchanges = nil
		}},
		{"nan mark", func() { badPrice(&leg.MarkPrice, math.NaN()) }},
		{"zero mark", func() { badPrice(&leg.MarkPrice, 0) }},
		{"inf entry", func() { badPrice(&leg.EntryPrice, math.Inf(1)) }},
		{"zero entry", func() { badPrice(&leg.EntryPrice, 0) }},
		{"undeliverable", func() { h.disabled = errors.New("telegram off"); h.tick(5 * time.Second); h.disabled = nil }},
	}
	for _, st := range steps {
		st.set()
		if h.s.on[k] {
			t.Fatalf("%s: no auto-on", st.name)
		}
	}
	h.tick(5 * time.Second)
	if !h.s.on[k] {
		t.Fatalf("control: fresh snapshot auto-ons")
	}
	leg.Size = 50 // 규모 2000 → OFF 대상
	for _, st := range steps {
		st.set()
		if !h.s.on[k] {
			t.Fatalf("%s: no auto-off", st.name)
		}
	}
	h.tick(5 * time.Second)
	if h.s.on[k] {
		t.Fatalf("control: fresh snapshot auto-offs")
	}
}

// auto 열 없는 옛 DB: 열을 추가하고 (기존 행 0) 토글·상승 레벨을 그대로 불러온다. 다시 열어도 오류 없음.
func TestLiqAutoMigratesOldSchema(t *testing.T) {
	path := oldLiqDB(t, `INSERT INTO liq_alert_keys VALUES ('bybit', 'BTCUSDT', 1, 20), ('okx', 'ETH-USDT-SWAP', 0, 0);`)
	for range 2 {
		h := newLiqHarness(t, path)
		if !h.s.on[liqKey{"bybit", "BTCUSDT"}] || h.s.rise[liqKey{"bybit", "BTCUSDT"}] != 20 || len(h.s.on) != 1 || len(h.s.auto) != 0 {
			t.Fatalf("load after migration: on=%v rise=%v auto=%v", h.s.on, h.s.rise, h.s.auto)
		}
		if en, auto := h.autoRow("okx", "ETH-USDT-SWAP"); en != 0 || auto != 0 {
			t.Fatalf("existing row gets auto=0: enabled=%d auto=%d", en, auto)
		}
		h.s.Close()
	}
}
