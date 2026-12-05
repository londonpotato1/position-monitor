package services

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// netPair bybit BTCUSDT sf 쌍 (청산 거리 150% → 단계·음성 없음), 선물 수량 size.
func netPair(size float64) HedgedPositionPair {
	p := sfPair("bybit", "BTCUSDT", 150)
	p.FuturesLeg.Size, p.MatchedSize = size, size
	return p
}

// ffPair 선선 쌍 — position_cache.go 처럼 SpotLeg·FuturesLeg 가 LongLeg·ShortLeg 와 같은 leg.
func ffPair(long, short *HedgedPositionLeg) HedgedPositionPair {
	return HedgedPositionPair{PairID: long.Exchange + "_" + short.Exchange + "_BTC_ff", Coin: "BTC", PairType: "futures_futures",
		SpotLeg: long, FuturesLeg: short, LongLeg: long, ShortLeg: short, MatchedSize: long.Size}
}

const (
	goneVoice = "crit short BTC gone x2 Sosumi Sosumi Sosumi"
	cutVoice  = "crit short BTC cut x2 Sosumi Sosumi Sosumi"
)

// N1 (AC-4): 새 스냅샷 2번 연속 총수량 0 → 사이렌 + (이름, gone) × 2, 텔레그램 1줄 1번, 그 뒤 조용.
func TestLiqVanishAfterTwoFreshSnapshots(t *testing.T) {
	h := newLiqTest(t)
	h.clipFiles("crit_short_BTC", "gone")
	h.startVoice()
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{netPair(10)}
	var seen int
	h.tick(0)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "모니터링 시작") {
		t.Fatalf("setup: %d %q", n, h.sent)
	}
	h.snap.Pairs = nil
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 {
		t.Fatalf("one empty snapshot is not a vanish: %q", h.sent[seen-n:])
	}
	h.plays(0)
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || strings.Count(h.last(), "[포지션 사라짐]") != 1 ||
		!strings.Contains(h.last(), "[포지션 사라짐] bybit BTCUSDT — 직전 수량 10") {
		t.Fatalf("want one single vanish line: %d %q", n, h.sent)
	}
	if got, want := h.plays(7), voiceSeq(testSiren, "crit_short_BTC", "gone", 2); !slices.Equal(got, want) {
		t.Fatalf("vanish voice:\nwant %q\ngot  %q", want, got)
	}
	for range 5 {
		h.tick(5 * time.Second)
	}
	if n := h.newSent(&seen); n != 0 {
		t.Fatalf("vanish only once: %q", h.sent[seen-n:])
	}
	h.plays(0)
}

// N2 (AC-4, A3): 같은 스냅샷 (refreshed 그대로) 은 몇 번 평가해도 1번만 센다. 새 스냅샷이 오면 그때 울린다.
func TestLiqVanishNeedsFreshSnapshots(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{netPair(10)}
	var seen int
	h.tick(0)
	h.newSent(&seen)
	h.snap.Pairs = nil
	h.tick(5 * time.Second)
	for range 3 { // 같은 스냅샷 (15초 — 오래됨 30초 전)
		h.now = h.now.Add(5 * time.Second)
		h.s.evaluate(nil)
	}
	if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
		t.Fatalf("same snapshot counted twice: %q", h.sent[seen-n:])
	}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 사라짐] bybit BTCUSDT") {
		t.Fatalf("fresh second snapshot must alarm: %d %q", n, h.sent)
	}
	if got := h.spoken(); got != goneVoice {
		t.Fatalf("voice: %q", got)
	}
}

// N3 (AC-7, Q2): TestLiqAlertTrulyGone 의 수량 있는 판 — 1번 깜빡임은 사라짐이 아니고, 오늘처럼 단계를 다시 알린다.
func TestLiqVanishBlipKeepsTierRealert(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "BTCUSDT")
	pair := sfPair("bybit", "BTCUSDT", 12)
	pair.FuturesLeg.Size = 10
	h.snap.Pairs = []HedgedPositionPair{pair}
	var seen int
	h.tick(0)
	if n := h.newSent(&seen); n != liqUrgentCopies || !strings.Contains(h.last(), "≤15%") {
		t.Fatalf("setup: %d %q", n, h.sent)
	}
	h.snap.Pairs = nil
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 {
		t.Fatalf("one blip: silent: %q", h.sent[seen-n:])
	}
	h.snap.Pairs = []HedgedPositionPair{pair}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != liqUrgentCopies || !strings.Contains(h.last(), "≤15%") || strings.Contains(h.last(), "사라짐") {
		t.Fatalf("reappearance → today's tier re-alert, no vanish: %d %q", n, h.last())
	}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 {
		t.Fatalf("nothing more: %q", h.sent[seen-n:])
	}
	h.snap.Pairs = nil // 대조군: 2번 연속이면 사라짐
	h.tick(5 * time.Second)
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 사라짐] bybit BTCUSDT — 직전 수량 10") {
		t.Fatalf("control vanish: %d %q", n, h.sent)
	}
}

// N4 (AC-7, Q2): TestLiqVoicePositionGoneAndBack 의 수량 있는 판 — 깜빡임 뒤 70% 는 오늘처럼 1번, gone 은 없음.
func TestLiqVanishBlipVoiceGoneAndBack(t *testing.T) {
	for _, viaDown := range []bool{false, true} {
		t.Run(fmt.Sprintf("afterDown=%v", viaDown), func(t *testing.T) {
			h := newLiqTest(t)
			h.on("bybit", "BTCUSDT")
			pair := voicePair("BTCUSDT", 69, 25)
			pair.FuturesLeg.Size = 10
			h.snap.Pairs = []HedgedPositionPair{pair}
			h.tick(0)
			if got := h.spoken(); got != "info short BTC tier_70 x1; crit short BTC rise_20 x3 Ping" {
				t.Fatalf("setup: %q", got)
			}
			if viaDown {
				h.snap.Pairs, h.up = nil, false
				h.tick(5 * time.Second)
				h.tick(60 * time.Second)
				if !strings.Contains(h.last(), "감시 불가") {
					t.Fatalf("setup: want 감시 불가 sent: %q", h.last())
				}
				h.up = true
			}
			h.snap.Pairs = nil
			h.tick(5 * time.Second)
			if viaDown && !strings.Contains(h.last(), "감시 종료") {
				t.Fatalf("setup: want 감시 종료 sent: %q", h.last())
			}
			h.snap.Pairs = []HedgedPositionPair{pair}
			h.tick(5 * time.Second)
			h.tick(5 * time.Second)
			if got := h.spoken(); got != "info short BTC tier_70 x1" {
				t.Fatalf("back: want 70%% once, no gone, got %q", got)
			}
			if strings.Contains(strings.Join(h.sent, ""), "사라짐") {
				t.Fatalf("blip must not send a vanish line: %q", h.sent)
			}
			h.snap.Pairs = nil // 대조군
			h.tick(5 * time.Second)
			h.tick(5 * time.Second)
			if got := h.spoken(); got != goneVoice {
				t.Fatalf("control vanish voice: %q", got)
			}
		})
	}
}

// N5 (AC-5, AC-7, A4): 감시 불가 동안은 세지 않고 기준 유지 → 복구 + 행 없음 = 감시 종료 (사라짐 1틱) → 다음 새 스냅샷에 사라짐 1번.
func TestLiqVanishAfterUnavailable(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{netPair(10)}
	var seen int
	h.tick(0)
	h.newSent(&seen)
	h.snap.Pairs, h.up = nil, false
	h.tick(5 * time.Second)
	h.tick(60 * time.Second)
	h.tick(10 * time.Minute)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "감시 불가") || h.spoken() != "" {
		t.Fatalf("while 감시 불가: only the 감시 불가 line, no vanish: %d %q", n, h.sent)
	}
	h.up = true
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "감시 종료") || strings.Contains(h.last(), "사라짐") {
		t.Fatalf("first fresh empty snapshot: 감시 종료 only: %d %q", n, h.sent)
	}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 사라짐] bybit BTCUSDT — 직전 수량 10") {
		t.Fatalf("baseline survives 감시 종료 → vanish: %d %q", n, h.sent)
	}
	if got := h.spoken(); got != goneVoice {
		t.Fatalf("voice: %q", got)
	}
	for range 5 {
		h.tick(5 * time.Second)
	}
	if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
		t.Fatalf("once: %q", h.sent[seen-n:])
	}
}

// N6 (AC-4, OD-1): 직전 기준 대비 25% 감소 → 급감 1번, 10% 감소·증가 → 기준만 이동.
func TestLiqNetDropThreshold(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "BTCUSDT")
	var seen int
	for i, st := range []struct {
		size        float64
		line, voice string
	}{
		{100, "", ""},
		{90, "", ""},  // -10%
		{120, "", ""}, // 증가
		{90, "[포지션 급감] bybit BTCUSDT — 120 → 90 (-25%)", cutVoice},
		{90, "", ""}, // 한 번만
	} {
		h.snap.Pairs = []HedgedPositionPair{netPair(st.size)}
		h.tick(5 * time.Second)
		n, got := h.newSent(&seen), h.spoken()
		if i == 0 {
			continue // 시작 메시지
		}
		if st.line == "" {
			if n != 0 || got != "" {
				t.Fatalf("step %d: want silence, got %d %q / %q", i, n, h.last(), got)
			}
			continue
		}
		if n != 1 || !strings.Contains(h.last(), st.line) || got != st.voice {
			t.Fatalf("step %d: want %q + %q, got %d %q / %q", i, st.line, st.voice, n, h.last(), got)
		}
	}
}

// N7 (AC-4, AC-5, A1): sf 행 → ff 쌍 (SpotLeg·FuturesLeg 가 LongLeg·ShortLeg 와 같은 leg) 으로 옮겨가도 총수량 같으면 조용, 두 번 세지 않는다.
func TestLiqNetMoveToFuturesPair(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{netPair(10)}
	var seen int
	h.tick(0)
	h.newSent(&seen)
	ff := ffPair(&HedgedPositionLeg{Exchange: "okx", MarketType: "futures", Symbol: "BTC-USDT-SWAP", Side: "long", Size: 10},
		&HedgedPositionLeg{Exchange: "bybit", MarketType: "futures", Symbol: "BTCUSDT", Side: "short", Size: 10})
	h.snap.Pairs = []HedgedPositionPair{ff}
	for range 3 {
		h.tick(5 * time.Second)
	}
	if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
		t.Fatalf("moved into ff pair: silent: %q", h.sent[seen-n:])
	}
	if st := h.s.Status(); st.Keys[0].Watch != liqWatchGone {
		t.Fatalf("watch display unchanged (행 없음): %+v", st.Keys)
	}
	h.snap.Pairs = []HedgedPositionPair{netPair(10)} // 두 번 셌다면 20 → 10 이 급감으로 보인다
	h.tick(5 * time.Second)
	h.snap.Pairs = []HedgedPositionPair{ff}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
		t.Fatalf("back and forth with the same total: silent: %q", h.sent[seen-n:])
	}
	h.snap.Pairs = nil // 대조군: ff 에서 사라짐
	h.tick(5 * time.Second)
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 사라짐] bybit BTCUSDT — 직전 수량 10") || h.spoken() != goneVoice {
		t.Fatalf("control vanish from ff pair: %d %q", n, h.sent)
	}
}

// N8 (A1): 미매칭 롱 일부가 ff 쌍으로 들어가도 총수량 같으면 조용. 대조군: ff 쌍이 사라져 잔여분만 → 급감.
func TestLiqNetUnmatchedPartlyInFuturesPair(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "BTCUSDT")
	um := umLeg("bybit", "BTCUSDT", "long", 50)
	um.LiquidationPrice, um.Size = nil, 10
	h.snap.Unmatched = []HedgedPositionLeg{um}
	var seen int
	h.tick(0)
	h.newSent(&seen)
	rest := um
	rest.Size = 4
	h.snap.Pairs = []HedgedPositionPair{ffPair(&HedgedPositionLeg{Exchange: "bybit", MarketType: "futures", Symbol: "BTCUSDT", Side: "long", Size: 6},
		&HedgedPositionLeg{Exchange: "okx", MarketType: "futures", Symbol: "BTC-USDT-SWAP", Side: "short", Size: 6})}
	h.snap.Unmatched = []HedgedPositionLeg{rest}
	h.tick(5 * time.Second)
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
		t.Fatalf("partly consumed by ff, same total: silent: %q", h.sent[seen-n:])
	}
	h.snap.Pairs = nil
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 급감] bybit BTCUSDT — 10 → 4 (-60%)") {
		t.Fatalf("control drop: %d %q", n, h.sent)
	}
	if got := h.spoken(); got != "crit long BTC cut x2 Sosumi Sosumi Sosumi" {
		t.Fatalf("control voice (long): %q", got)
	}
}

// N9 (A1): 현물이 줄어 sf 매칭 수량이 줄고 잔여 선물이 미매칭으로 → 총수량 같으면 조용 (MatchedSize 는 보지 않는다).
func TestLiqNetSpotShrinkSameTotal(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{netPair(10)}
	var seen int
	h.tick(0)
	h.newSent(&seen)
	rest := umLeg("bybit", "BTCUSDT", "short", 150)
	rest.Size = 4
	h.snap.Pairs, h.snap.Unmatched = []HedgedPositionPair{netPair(6)}, []HedgedPositionLeg{rest}
	h.tick(5 * time.Second)
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
		t.Fatalf("matched size shrank, total same: silent: %q", h.sent[seen-n:])
	}
	h.snap.Unmatched = nil
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 급감] bybit BTCUSDT — 10 → 6 (-40%)") || h.spoken() != cutVoice {
		t.Fatalf("control drop: %d %q", n, h.sent)
	}
}

// N10 (AC-5): 알림 OFF 키는 아무것도 없음, 첫 관찰·OFF→ON·오래된 스냅샷 뒤 같은 수량 → 기준만. 대조군: 진짜 급감.
func TestLiqNetFirstObservationToggleStale(t *testing.T) {
	h := newLiqTest(t)
	var seen int
	h.snap.Pairs = []HedgedPositionPair{netPair(10)}
	h.tick(0)
	h.snap.Pairs = nil
	h.tick(5 * time.Second)
	h.tick(5 * time.Second)
	if h.attempts != 0 || h.spoken() != "" {
		t.Fatalf("alert OFF key: nothing: %d %q", h.attempts, h.sent)
	}
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{netPair(10)}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "모니터링 시작") || strings.Contains(h.last(), "[포지션") || h.spoken() != "" {
		t.Fatalf("first observation: start message only: %d %q", n, h.sent)
	}
	if err := h.s.SetEnabled("bybit", "BTCUSDT", false); err != nil {
		t.Fatal(err)
	}
	h.snap.Pairs = []HedgedPositionPair{netPair(4)}
	h.tick(5 * time.Second)
	h.on("bybit", "BTCUSDT")
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
		t.Fatalf("toggle OFF→ON: old baseline forgotten: %q", h.sent[seen-n:])
	}
	for _, stale := range [][]HedgedPositionPair{nil, nil, {netPair(1)}} { // 오래된 스냅샷: 사라짐·급감으로 세지 않음
		h.snap.Pairs = stale
		h.now = h.now.Add(5 * time.Second)
		h.refreshed = h.now.Add(-31 * time.Second)
		h.s.evaluate(nil)
	}
	h.snap.Pairs = []HedgedPositionPair{netPair(4)}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
		t.Fatalf("stale then recover with the same size: silent: %q", h.sent[seen-n:])
	}
	h.snap.Pairs = []HedgedPositionPair{netPair(2)}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 급감] bybit BTCUSDT — 4 → 2 (-50%)") || h.spoken() != cutVoice {
		t.Fatalf("control drop: %d %q", n, h.sent)
	}
}

// N11 (AC-5, S6): 같은 키의 ADL·강제 청산을 60초 안에 받았으면 안전망은 조용 (기준은 따라감). 60초 뒤의 새 급감, 다른 심볼의 ADL 은 막지 않는다.
func TestLiqNetSilentAfterForced(t *testing.T) {
	for _, kind := range []string{"adl", "liq"} {
		t.Run(kind, func(t *testing.T) {
			h := newLiqTest(t)
			h.on("bybit", "BTCUSDT")
			h.snap.Pairs = []HedgedPositionPair{netPair(10)}
			var seen int
			h.tick(0)
			h.newSent(&seen)
			at := h.now
			h.s.Forced("bybit", "BTCUSDT", "short", kind, at)
			if got := h.spoken(); got != "crit short BTC "+kind+" x5 Sosumi Sosumi Sosumi" {
				t.Fatalf("setup forced voice: %q", got)
			}
			h.snap.Pairs = []HedgedPositionPair{netPair(5)}
			h.tick(5 * time.Second)
			if n := h.newSent(&seen); n != liqUrgentCopies || strings.Contains(h.last(), "[포지션") {
				t.Fatalf("forced line only, no drop line: %d %q", n, h.last())
			}
			h.snap.Pairs = nil
			h.tick(5 * time.Second)
			h.tick(5 * time.Second)
			if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
				t.Fatalf("vanish within 60s of the forced event: silent: %q", h.sent[seen-n:])
			}
			h.snap.Pairs = []HedgedPositionPair{netPair(10)}
			h.now = at.Add(55 * time.Second)
			h.tick(5 * time.Second) // 60초 — 기준 10 (사라짐을 따라가 0 이었으므로 첫 관찰)
			h.s.Forced("bybit", "ETHUSDT", "short", kind, h.now)
			h.spoken()
			h.snap.Pairs = []HedgedPositionPair{netPair(5)}
			h.tick(5 * time.Second)
			if n := h.newSent(&seen); n != liqUrgentCopies || !strings.Contains(h.last(), "[포지션 급감] bybit BTCUSDT — 10 → 5 (-50%)") {
				t.Fatalf("control: 60s later a new drop alarms (other symbol's event does not hide it): %d %q", n, h.last())
			}
			if got := h.spoken(); got != cutVoice {
				t.Fatalf("control voice: %q", got)
			}
		})
	}
}

// N12 (AC-5, A2): 이 앱의 청산 (closing) 중이면 조용, 기준은 따라간다.
func TestLiqNetSilentWhileClosing(t *testing.T) {
	h := newLiqTest(t)
	closing := false
	h.s.closing = func(ex, sym string) bool { return closing && ex == "bybit" && sym == "BTCUSDT" }
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{netPair(10)}
	var seen int
	h.tick(0)
	h.newSent(&seen)
	closing = true
	h.snap.Pairs = []HedgedPositionPair{netPair(5)}
	h.tick(5 * time.Second)
	closing = false
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
		t.Fatalf("own close: silent and baseline follows: %q", h.sent[seen-n:])
	}
	h.snap.Pairs = []HedgedPositionPair{netPair(3)}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 급감] bybit BTCUSDT — 5 → 3 (-40%)") || h.spoken() != cutVoice {
		t.Fatalf("control: drop from the followed baseline: %d %q", n, h.sent)
	}
	closing = true // 사라짐도 조용
	h.snap.Pairs = nil
	h.tick(5 * time.Second)
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
		t.Fatalf("own close vanish: silent: %q", h.sent[seen-n:])
	}
}

// N13 (AC-8): 음성 끔 → 재생 없음, 텔레그램은 그대로. 대조군: 다시 켜면 들린다.
func TestLiqNetVoiceSwitchOff(t *testing.T) {
	h := newLiqTest(t)
	h.clipFiles("crit_short_BTC", "gone")
	if err := h.s.SetVoiceEnabled(false); err != nil {
		t.Fatal(err)
	}
	h.startVoice()
	h.on("bybit", "BTCUSDT")
	var seen int
	vanish := func() {
		h.snap.Pairs = []HedgedPositionPair{netPair(10)}
		h.tick(5 * time.Second)
		h.snap.Pairs = nil
		h.tick(5 * time.Second)
		h.tick(5 * time.Second)
	}
	vanish()
	if h.newSent(&seen); !strings.Contains(h.last(), "[포지션 사라짐] bybit BTCUSDT") {
		t.Fatalf("telegram must still go out: %q", h.sent)
	}
	h.plays(0)
	if err := h.s.SetVoiceEnabled(true); err != nil {
		t.Fatal(err)
	}
	vanish()
	if got, want := h.plays(7), voiceSeq(testSiren, "crit_short_BTC", "gone", 2); !slices.Equal(got, want) {
		t.Fatalf("control voice:\nwant %q\ngot  %q", want, got)
	}
}

// N14 (AC-6, Q1): 사라짐·급감 줄 전송 실패 → 다음 평가에 다시, 음성은 다시 말하지 않는다.
func TestLiqNetSendFailureRetries(t *testing.T) {
	for _, c := range []struct {
		name, line, voice string
		next              []HedgedPositionPair
		ticks             int
	}{
		{"vanish", "[포지션 사라짐] bybit BTCUSDT — 직전 수량 10", goneVoice, nil, 2},
		{"drop", "[포지션 급감] bybit BTCUSDT — 10 → 5 (-50%)", cutVoice, []HedgedPositionPair{netPair(5)}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newLiqTest(t)
			h.on("bybit", "BTCUSDT")
			h.snap.Pairs = []HedgedPositionPair{netPair(10)}
			var seen int
			h.tick(0)
			h.newSent(&seen)
			h.snap.Pairs = c.next
			for range c.ticks - 1 {
				h.tick(5 * time.Second)
			}
			h.fail = []error{errors.New("network")}
			h.tick(5 * time.Second)
			if n := h.newSent(&seen); n != 0 || len(h.fail) != 0 {
				t.Fatalf("first send must fail: %d %d", n, len(h.fail))
			}
			if got := h.spoken(); got != c.voice {
				t.Fatalf("voice right away: %q", got)
			}
			h.tick(5 * time.Second)
			if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), c.line) {
				t.Fatalf("line retried: %d %q", n, h.sent)
			}
			if got := h.spoken(); got != "" {
				t.Fatalf("voice not repeated on retry: %q", got)
			}
			h.tick(5 * time.Second)
			h.tick(5 * time.Second)
			if n := h.newSent(&seen); n != 0 || h.spoken() != "" {
				t.Fatalf("sent once: %q", h.sent[seen-n:])
			}
		})
	}
}

// N15: 다른 봇이 미매칭 숏을 조금씩 줄임 → 급감 음성은 10분에 1번 (x2), 텔레그램 급감은 그대로 매번. 10분 뒤 새 급감은 다시 말한다.
func TestLiqCutVoiceCooldown(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "BTCUSDT")
	leg := umLeg("bybit", "BTCUSDT", "short", 150)
	var seen int
	for _, size := range []float64{1000, 790, 620, 490} {
		leg.Size = size
		h.snap.Unmatched = []HedgedPositionLeg{leg}
		h.tick(5 * time.Second)
	}
	if got := h.spoken(); got != cutVoice {
		t.Fatalf("one cut voice within 10 minutes: %q", got)
	}
	if n := h.newSent(&seen); n != 4 || !strings.Contains(h.sent[1], "1000 → 790") || !strings.Contains(h.sent[2], "790 → 620") || !strings.Contains(h.sent[3], "620 → 490") {
		t.Fatalf("telegram drop lines unchanged: %d %q", n, h.sent)
	}
	h.tick(10 * time.Minute)
	leg.Size = 390
	h.snap.Unmatched = []HedgedPositionLeg{leg}
	h.tick(5 * time.Second)
	if got := h.spoken(); got != cutVoice {
		t.Fatalf("after 10 minutes a new drop speaks again: %q", got)
	}
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 급감] bybit BTCUSDT — 490 → 390") {
		t.Fatalf("telegram: %d %q", n, h.sent)
	}
}

// xHedge 업비트 X 현물 spot + 바이낸스 XUSDT 숏 fut 스냅샷 — 매칭 min(spot, fut), 나머지는 미매칭.
func xHedge(spot, fut float64, spotFailed bool) HedgedPositionsResponse {
	p := sfPair("binance", "XUSDT", 150)
	m := min(spot, fut)
	p.SpotLeg.Size, p.FuturesLeg.Size, p.MatchedSize = m, m, m
	r := HedgedPositionsResponse{Pairs: []HedgedPositionPair{p}}
	if fut > m {
		rest := umLeg("binance", "XUSDT", "short", 150)
		rest.Size = fut - m
		r.Unmatched = append(r.Unmatched, rest)
	}
	if spot > m {
		r.Unmatched = append(r.Unmatched, HedgedPositionLeg{Exchange: "upbit", MarketType: "spot", Symbol: "X", Side: "holding", Size: spot - m})
	}
	if spotFailed {
		r.FailedExchanges = []FailedExchange{{Exchange: "upbit", Scope: "spot"}}
	}
	return r
}

const xCut = "crit short X cut x2 Sosumi Sosumi Sosumi"

// N16: sf 헷지 (업비트 X 현물 + 바이낸스 XUSDT 숏) — 현물도 같이 줄면 급감 음성 생략, 텔레그램 급감은 그대로.
func TestLiqCutVoiceSkipsPairedSpotDrop(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps []HedgedPositionsResponse
		voice string
	}{
		{"both legs cut", []HedgedPositionsResponse{xHedge(700, 700, false)}, ""},
		{"futures only", []HedgedPositionsResponse{xHedge(1000, 700, false)}, xCut},
		{"spot first then futures", []HedgedPositionsResponse{xHedge(700, 1000, false), xHedge(700, 700, false)}, ""},
		{"spot sold 3 minutes earlier", append(slices.Repeat([]HedgedPositionsResponse{xHedge(700, 1000, false)}, 36), xHedge(700, 700, false)), xCut},     // 2분 넘은 현물 기준은 새로 잡힌다
		{"paired cut after an old spot sale", append(slices.Repeat([]HedgedPositionsResponse{xHedge(700, 1000, false)}, 36), xHedge(400, 700, false)), ""}, // 새로 잡힌 기준 700 에서 같이 줄임
		{"spot untrusted", []HedgedPositionsResponse{xHedge(700, 700, true)}, xCut},
		{"spot rose then back", []HedgedPositionsResponse{xHedge(1300, 1000, false), xHedge(1000, 1000, false), xHedge(1000, 700, false)}, xCut}, // 현물이 늘어도 기준은 안 오른다
		{"sf pair missing now", []HedgedPositionsResponse{{Unmatched: []HedgedPositionLeg{ // 짝이 없으면 현물을 모른다 → 말한다
			{Exchange: "binance", MarketType: "futures", Symbol: "XUSDT", Side: "short", Size: 700, MarkPrice: 40, EntryPrice: 40, LiquidationPrice: fp(100), Leverage: 3},
			{Exchange: "upbit", MarketType: "spot", Symbol: "X", Side: "holding", Size: 700}}}}, xCut},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newLiqTest(t)
			h.on("binance", "XUSDT")
			h.snap = xHedge(1000, 1000, false)
			var seen int
			h.tick(0)
			h.newSent(&seen)
			for _, st := range c.steps {
				h.snap = st
				h.tick(5 * time.Second)
			}
			if got := h.spoken(); got != c.voice {
				t.Fatalf("voice: want %q, got %q", c.voice, got)
			}
			if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 급감] binance XUSDT — 1000 → 700 (-30%)") {
				t.Fatalf("telegram drop line unchanged: %d %q", n, h.sent)
			}
		})
	}
}

// N16c: 이 앱의 청산 (quiet) 도 현물 기준을 따라간다 — 같이 줄인 뒤 선물만 더 줄면 말한다.
func TestLiqCutVoiceQuietUpdatesSpotBaseline(t *testing.T) {
	h := newLiqTest(t)
	closing := false
	h.s.closing = func(string, string) bool { return closing }
	h.on("binance", "XUSDT")
	h.snap = xHedge(1000, 1000, false)
	h.tick(0)
	closing, h.snap = true, xHedge(700, 700, false)
	h.tick(5 * time.Second)
	closing, h.snap = false, xHedge(700, 500, false)
	h.tick(5 * time.Second)
	if got := h.spoken(); got != xCut {
		t.Fatalf("futures cut after own paired close: want %q, got %q", xCut, got)
	}
}

// N16d: 현물은 이 선물 키와 짝인 현물 거래소 것만 본다. 같은 코인 숏 2개 (업비트 현물+바이낸스 숏, 빗썸 현물+바이빗 숏) —
// 빗썸 쪽이 줄어도 바이낸스 숏 급감을 가리지 않는다. 짝 현물 거래소 목록이 바뀌면 짝으로 보지 않는다.
func TestLiqCutVoiceSpotScopedToPairedExchange(t *testing.T) {
	pair := func(spotEx, futEx string, size float64) HedgedPositionPair {
		p := sfPair(futEx, "XUSDT", 150)
		p.SpotLeg.Exchange = spotEx
		p.SpotLeg.Size, p.FuturesLeg.Size, p.MatchedSize = size, size, size
		return p
	}
	bybitRest := umLeg("bybit", "XUSDT", "short", 150)
	bybitRest.Size = 500
	upbitRest := HedgedPositionLeg{Exchange: "upbit", MarketType: "spot", Symbol: "X", Side: "holding", Size: 300}
	twoShorts := HedgedPositionsResponse{Pairs: []HedgedPositionPair{pair("upbit", "binance", 500), pair("bithumb", "bybit", 500)}}
	binanceCut := HedgedPositionsResponse{Pairs: []HedgedPositionPair{pair("upbit", "binance", 200)}, Unmatched: []HedgedPositionLeg{upbitRest}}
	for _, c := range []struct {
		name  string
		start HedgedPositionsResponse
		steps []HedgedPositionsResponse
		line  string
	}{
		{"other pair closed in the same snapshot", twoShorts, []HedgedPositionsResponse{binanceCut}, "500 → 200 (-60%)"},
		{"other spot sold 5s earlier", twoShorts, []HedgedPositionsResponse{
			{Pairs: []HedgedPositionPair{pair("upbit", "binance", 500)}, Unmatched: []HedgedPositionLeg{bybitRest}},
			{Pairs: binanceCut.Pairs, Unmatched: []HedgedPositionLeg{upbitRest, bybitRest}}}, "500 → 200 (-60%)"},
		{"pair exchanges changed", HedgedPositionsResponse{Pairs: []HedgedPositionPair{pair("upbit", "binance", 500), pair("bithumb", "binance", 500)}},
			[]HedgedPositionsResponse{{Pairs: []HedgedPositionPair{pair("upbit", "binance", 500)}}}, "1000 → 500 (-50%)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newLiqTest(t)
			h.on("binance", "XUSDT")
			h.snap = c.start
			var seen int
			h.tick(0)
			h.newSent(&seen)
			for _, st := range c.steps {
				h.snap = st
				h.tick(5 * time.Second)
			}
			if got := h.spoken(); got != xCut {
				t.Fatalf("binance cut voice: want %q, got %q", xCut, got)
			}
			if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 급감] binance XUSDT — "+c.line) {
				t.Fatalf("telegram drop line unchanged: %d %q", n, h.sent)
			}
		})
	}
}

// N16e: 같은 선물 키에 빗썸 MEME·업비트 MEME2 (같은 코인, 업비트만 다른 코드) 현물이 짝 — 어느 쪽 쌍을 현물·선물 같이 줄여도 말하지 않는다.
// 첫 행 코인 (MEME 또는 MEME2) 과 무관해야 한다.
func TestLiqCutVoicePairedSpotUpbitAlias(t *testing.T) {
	pair := func(spotEx, coin string, size float64) HedgedPositionPair {
		p := sfPair("binance", "MEMEUSDT", 150)
		p.PairID, p.Coin, p.SpotLeg.Exchange = spotEx+"_binance_"+coin, coin, spotEx
		p.SpotLeg.Size, p.FuturesLeg.Size, p.MatchedSize = size, size, size
		return p
	}
	for _, c := range []struct {
		cut        string // 같이 줄이는 쌍의 현물 거래소
		upbitFirst bool
	}{{"upbit", false}, {"upbit", true}, {"bithumb", false}, {"bithumb", true}} {
		t.Run(fmt.Sprintf("cut=%s upbitFirst=%v", c.cut, c.upbitFirst), func(t *testing.T) {
			snap := func(cut float64) HedgedPositionsResponse {
				bithumb, upbit := 500.0, 500.0
				if c.cut == "upbit" {
					upbit = cut
				} else {
					bithumb = cut
				}
				ps := []HedgedPositionPair{pair("bithumb", "MEME", bithumb), pair("upbit", "MEME2", upbit)}
				if c.upbitFirst {
					slices.Reverse(ps)
				}
				return HedgedPositionsResponse{Pairs: ps}
			}
			h := newLiqTest(t)
			h.on("binance", "MEMEUSDT")
			h.snap = snap(500)
			var seen int
			h.tick(0)
			h.newSent(&seen)
			h.snap = snap(200)
			h.tick(5 * time.Second)
			if got := h.spoken(); got != "" {
				t.Fatalf("joint cut on the %s pair: want no voice, got %q", c.cut, got)
			}
			if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 급감] binance MEMEUSDT — 1000 → 700 (-30%)") {
				t.Fatalf("telegram drop line unchanged: %d %q", n, h.sent)
			}
		})
	}
}

// N16b: 1000x 선물 (1000PEPEUSDT, 현물 단위 = 선물 × 1000) — 현물 감소는 배수를 곱한 선물 감소와 비교한다.
func TestLiqCutVoicePairedSpotDropScaled(t *testing.T) {
	snap := func(spot, fut float64) HedgedPositionsResponse { // 현물 spot (현물 단위), 선물 fut 전부 매칭, 남는 현물은 미매칭
		p := sfPair("binance", "1000PEPEUSDT", 150)
		p.Coin, p.FuturesLeg.PriceScaleFactor = "PEPE", 1000
		p.SpotLeg.Size, p.FuturesLeg.Size, p.MatchedSize = fut*1000, fut, fut
		return HedgedPositionsResponse{Pairs: []HedgedPositionPair{p},
			Unmatched: []HedgedPositionLeg{{Exchange: "upbit", MarketType: "spot", Symbol: "PEPE", Side: "holding", Size: spot - fut*1000}}}
	}
	for _, c := range []struct {
		name  string
		spot  float64
		voice string
	}{
		{"both legs cut", 7000, ""},
		{"spot barely moved", 9990, "crit short PEPE cut x2 Sosumi Sosumi Sosumi"}, // 배수 없이 비교하면 10 ≥ 2.4 로 생략돼 버린다
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newLiqTest(t)
			h.on("binance", "1000PEPEUSDT")
			h.snap = snap(10000, 10)
			var seen int
			h.tick(0)
			h.newSent(&seen)
			h.snap = snap(c.spot, 7)
			h.tick(5 * time.Second)
			if got := h.spoken(); got != c.voice {
				t.Fatalf("voice: want %q, got %q", c.voice, got)
			}
			if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "[포지션 급감] binance 1000PEPEUSDT — 10 → 7 (-30%)") {
				t.Fatalf("telegram drop line unchanged: %d %q", n, h.sent)
			}
		})
	}
}

// N17: 사라짐 음성은 x2 이고 방금 말한 급감 음성의 10분에 막히지 않는다.
func TestLiqGoneVoiceAfterCut(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{netPair(10)}
	h.tick(0)
	h.snap.Pairs = []HedgedPositionPair{netPair(5)}
	h.tick(5 * time.Second)
	if got := h.spoken(); got != cutVoice {
		t.Fatalf("setup cut voice: %q", got)
	}
	h.snap.Pairs = nil
	h.tick(5 * time.Second)
	h.tick(5 * time.Second)
	if got := h.spoken(); got != goneVoice {
		t.Fatalf("gone voice right after a cut voice: %q", got)
	}
}

// C1 (AC-5, A2): ClosingFutures — 진행 중·끝난 지 60초 안 → true, 60초 넘음·다른 심볼·다른 거래소 → false.
func TestCloseServiceClosingFutures(t *testing.T) {
	cs := NewCloseService(nil, zerolog.Nop())
	if cs.ClosingFutures("bybit", "1000SHIBUSDT") {
		t.Fatalf("nothing in flight: false")
	}
	release, err := cs.acquireInFlight("upbit_bybit_SHIB", "manual_close") // sf: 1000x 선물 심볼
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		ex, sym string
		want    bool
	}{
		{"bybit", "1000SHIBUSDT", true}, {"bybit", "ETHUSDT", false}, {"binance", "1000SHIBUSDT", false}, {"upbit", "SHIBUSDT", false},
	} {
		if got := cs.ClosingFutures(c.ex, c.sym); got != c.want {
			t.Fatalf("in flight sf %s %s: want %v", c.ex, c.sym, c.want)
		}
	}
	release()
	if !cs.ClosingFutures("bybit", "1000SHIBUSDT") {
		t.Fatalf("released < 60s ago: true")
	}
	cs.inFlightMu.Lock()
	cs.inFlightEnded["upbit_bybit_SHIB"] = time.Now().Add(-61 * time.Second)
	cs.inFlightMu.Unlock()
	if cs.ClosingFutures("bybit", "1000SHIBUSDT") {
		t.Fatalf("released > 60s ago: false")
	}

	// 미매칭 Gate 심볼 (밑줄 포함) — 두 질의 사이에 시작하고 끝난 청산
	if cs.ClosingFutures("gate", "BTC_USDT") {
		t.Fatalf("before: false")
	}
	for _, id := range []string{unmatchedInFlightKey("gate", "futures", "BTC_USDT", "short"), unmatchedInFlightKey("gate", "spot", "ETH_USDT", "holding")} {
		release, err := cs.acquireInFlight(id, "unmatched_close")
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	for _, c := range []struct {
		ex, sym string
		want    bool
	}{
		{"gate", "BTC_USDT", true}, {"gate", "ETH_USDT", false}, {"bybit", "BTC_USDT", false}, {"gate", "BTC", false},
	} {
		if got := cs.ClosingFutures(c.ex, c.sym); got != c.want {
			t.Fatalf("unmatched %s %s: want %v", c.ex, c.sym, c.want)
		}
	}

	// ff 쌍: 두 거래소 모두
	release, err = cs.acquireInFlight("okx_gate_XRP_ff", "gradual_close")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, c := range []struct {
		ex, sym string
		want    bool
	}{
		{"okx", "XRP-USDT-SWAP", true}, {"gate", "XRP_USDT", true}, {"bybit", "XRPUSDT", false}, {"okx", "ETH-USDT-SWAP", false},
	} {
		if got := cs.ClosingFutures(c.ex, c.sym); got != c.want {
			t.Fatalf("ff %s %s: want %v", c.ex, c.sym, c.want)
		}
	}
}

// C2: 끝난 기록은 새 기록을 남길 때 60초 넘은 것을 지운다 (무한히 쌓이지 않게).
func TestCloseServiceClosingFuturesPrune(t *testing.T) {
	cs := NewCloseService(nil, zerolog.Nop())
	release, err := cs.acquireInFlight("upbit_bybit_OLD", "manual_close")
	if err != nil {
		t.Fatal(err)
	}
	release()
	cs.inFlightMu.Lock()
	cs.inFlightEnded["upbit_bybit_OLD"] = time.Now().Add(-61 * time.Second)
	cs.inFlightMu.Unlock()
	release, err = cs.acquireInFlight("upbit_bybit_NEW", "manual_close")
	if err != nil {
		t.Fatal(err)
	}
	release()
	cs.inFlightMu.Lock()
	defer cs.inFlightMu.Unlock()
	if _, ok := cs.inFlightEnded["upbit_bybit_OLD"]; ok || len(cs.inFlightEnded) != 1 {
		t.Fatalf("old entry pruned, new kept: %v", cs.inFlightEnded)
	}
}
