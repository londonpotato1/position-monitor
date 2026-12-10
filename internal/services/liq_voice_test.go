package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// spoken 지금까지 재생 고루틴에 넘겨진 음성 묶음을 모두 꺼내 "톤 방향 코인 문장 x횟수 앞소리" 로 돌려준다.
func (h *liqHarness) spoken() string {
	var out []string
	for range len(h.s.voice) {
		for _, it := range <-h.s.voice {
			lead := ""
			for _, l := range it.lead {
				lead += " " + strings.TrimSuffix(filepath.Base(l), ".aiff")
			}
			out = append(out, fmt.Sprintf("%s %s %s %s x%d%s", it.tone, it.side, it.coin, it.sentence, it.plays, lead))
		}
	}
	return strings.Join(out, "; ")
}

// clipFiles 녹음 폴더에 빈 녹음 파일을 만든다.
func (h *liqHarness) clipFiles(names ...string) {
	h.t.Helper()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(h.s.voiceDir, n+".wav"), nil, 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
}

// startVoice 서비스를 시작해 재생 고루틴을 띄운다 (평가 주기 1시간 → 평가는 tick 으로만).
func (h *liqHarness) startVoice() {
	h.s.interval = time.Hour
	h.s.Start(context.Background())
	h.t.Cleanup(h.s.Stop)
}

// plays 가짜 재생 n 개 (파일 이름) 를 기다리고, 그 뒤 잠시 더 재생이 없는지 본다.
func (h *liqHarness) plays(n int) []string {
	h.t.Helper()
	got := []string{}
	for len(got) < n {
		select {
		case p := <-h.played:
			got = append(got, filepath.Base(p))
		case <-time.After(2 * time.Second):
			h.t.Fatalf("want %d plays, got %d: %q", n, len(got), got)
		}
	}
	select {
	case p := <-h.played:
		h.t.Fatalf("extra play %q after %q", filepath.Base(p), got)
	case <-time.After(100 * time.Millisecond):
	}
	return got
}

// voicePair bybit sf 쌍: 청산 거리 dist%, 진입가 대비 불리한 변동 rise% (숏 상승).
func voicePair(sym string, dist, rise float64) HedgedPositionPair {
	p := sfPair("bybit", sym, dist)
	p.FuturesLeg.EntryPrice = p.FuturesLeg.MarkPrice / (1 + rise/100)
	return p
}

// voiceSeq 기대 재생 순서: 앞소리, 그다음 (이름, 문장) × n.
func voiceSeq(lead []string, name, sentence string, n int) []string {
	out := slices.Clone(lead)
	for range n {
		out = append(out, name+".wav", sentence+".wav")
	}
	return out
}

var (
	testBeep  = []string{"Ping.aiff"}
	testSiren = []string{"Sosumi.aiff", "Sosumi.aiff", "Sosumi.aiff"}
)

// VT1 (AC-1): 단계 진입마다 등급·문장·횟수·앞소리. 70% 초과는 무음.
func TestLiqVoiceLadderEntry(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{sfPair("bybit", "BTCUSDT", 100)}
	leg := h.snap.Pairs[0].FuturesLeg
	for _, st := range []struct {
		dist float64
		want string
	}{
		{100, ""}, {80, ""},
		{69, "info short BTC tier_70 x1"}, {59, "info short BTC tier_60 x1"},
		{49, "warn short BTC tier_50 x2"}, {39, "warn short BTC tier_40 x2"},
		{29, "crit short BTC tier_30 x3 Ping"},
		{14, "crit short BTC tier_15 x5 Sosumi Sosumi Sosumi"},
		{4, "crit short BTC tier_5 x7 Sosumi Sosumi Sosumi"},
		{-1, "crit short BTC tier_0 x10 Sosumi Sosumi Sosumi"},
	} {
		setDist(&h.snap.Pairs[0], st.dist)
		leg.EntryPrice = leg.MarkPrice // 불리한 변동 0%
		h.tick(5 * time.Second)
		if got := h.spoken(); got != st.want {
			t.Fatalf("distance %v: want %q, got %q", st.dist, st.want, got)
		}
	}
}

// VT2 (AC-2): 음성 자체 반복 주기 — 40% 4시간, 30% 10분, 15% 5분, 5%·도달 2분, 70/60/50 반복 없음. 5초 평가로는 다시 말하지 않는다.
func TestLiqVoiceCadence(t *testing.T) {
	for _, c := range []struct {
		dist     float64
		sentence string
		repeat   time.Duration
	}{
		{69, "tier_70", 0}, {59, "tier_60", 0}, {49, "tier_50", 0},
		{39, "tier_40", 4 * time.Hour}, {29, "tier_30", 10 * time.Minute},
		{14, "tier_15", 5 * time.Minute}, {4, "tier_5", 2 * time.Minute}, {-1, "tier_0", 2 * time.Minute},
	} {
		t.Run(c.sentence, func(t *testing.T) {
			h := newLiqTest(t)
			h.on("okx", "ETH-USDT-SWAP")
			h.snap.Pairs = []HedgedPositionPair{sfPair("okx", "ETH-USDT-SWAP", c.dist)}
			h.tick(0)
			if got := h.spoken(); !strings.Contains(got, " "+c.sentence+" ") || strings.Contains(got, ";") {
				t.Fatalf("entry: want one %s, got %q", c.sentence, got)
			}
			h.tick(5 * time.Second)
			if got := h.spoken(); got != "" {
				t.Fatalf("plain tick re-spoke: %q", got)
			}
			if c.repeat == 0 {
				for range 24 {
					h.tick(time.Hour)
				}
				if got := h.spoken(); got != "" {
					t.Fatalf("no-repeat tier re-spoke in 24h: %q", got)
				}
				return
			}
			h.tick(c.repeat - 6*time.Second)
			if got := h.spoken(); got != "" {
				t.Fatalf("re-spoke before cadence: %q", got)
			}
			h.tick(time.Second)
			if got := h.spoken(); !strings.Contains(got, " "+c.sentence+" ") || strings.Contains(got, ";") {
				t.Fatalf("at cadence: want one %s, got %q", c.sentence, got)
			}
			h.tick(c.repeat - time.Second)
			if got := h.spoken(); got != "" {
				t.Fatalf("cadence must restart from the repeat: %q", got)
			}
		})
	}
}

// VT3 (AC-2 parity, AC-8): 대기열 가득 + 재생 고루틴 죽음이어도 텔레그램 전송 (내용·횟수·반복) 은 음성이 정상일 때와 같다.
func TestLiqVoiceTelegramParityWhenVoiceFails(t *testing.T) {
	run := func(broken bool) ([]string, int, string) {
		h := newLiqTest(t)
		if broken {
			h.s.voice = make(chan []voiceItem) // 받는 쪽 없음 = 넘기면 항상 가득
		}
		h.on("bybit", "BTCUSDT")
		h.on("okx", "ETH-USDT-SWAP")
		h.snap.Pairs = []HedgedPositionPair{sfPair("bybit", "BTCUSDT", 80), sfPair("okx", "ETH-USDT-SWAP", 80)}
		for _, d := range []float64{80, 69, 49, 29, 14, 4, -1} { // 진입가 고정 → 불리한 변동도 20/30/40 을 지난다
			setDist(&h.snap.Pairs[0], d)
			setDist(&h.snap.Pairs[1], d+3)
			h.tick(5 * time.Second)
		}
		return h.sent, h.attempts, h.spoken()
	}
	okSent, okAttempts, okSpoken := run(false)
	badSent, badAttempts, _ := run(true)
	if okSpoken == "" {
		t.Fatalf("scenario must hand voice announcements off")
	}
	if !slices.Equal(okSent, badSent) || okAttempts != badAttempts {
		t.Fatalf("telegram changed under voice failure: attempts %d vs %d\nok:  %q\nbad: %q", okAttempts, badAttempts, okSent, badSent)
	}
}

// VT4 (AC-8, G1): 전송이 매번 실패해도 음성은 첫 평가에서 정확히 1번 넘겨지고, 텔레그램은 계속 재시도한다.
func TestLiqVoiceIndependentOfTelegram(t *testing.T) {
	h := newLiqTest(t)
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{sfPair("bybit", "BTCUSDT", 12)}
	h.s.send = func(string) error { h.attempts++; return errors.New("telegram down") }
	h.tick(0)
	if got := h.spoken(); got != "crit short BTC tier_15 x5 Sosumi Sosumi Sosumi" {
		t.Fatalf("first failed send: voice must still be handed off once: %q", got)
	}
	for range 5 {
		h.tick(5 * time.Second)
	}
	if got := h.spoken(); got != "" {
		t.Fatalf("voice re-spoken while telegram retries: %q", got)
	}
	if h.attempts != 6 {
		t.Fatalf("telegram must keep retrying every tick: attempts=%d", h.attempts)
	}
}

// VT5 (AC-3): 불리한 변동 20/30/40 → 비상 x3 (비프); −5%p 아래에서만 재무장; 같은 DB 새 인스턴스는 말한 레벨을 다시 말하지 않는다.
func TestLiqVoiceAdverseMove(t *testing.T) {
	path := filepath.Join(t.TempDir(), "liq_alerts.db")
	h := newLiqHarness(t, path)
	h.on("gate", "DOGE_USDT")
	p := sfPair("gate", "DOGE_USDT", 150) // 단계 밖
	p.FuturesLeg.EntryPrice = 10
	h.snap.Pairs = []HedgedPositionPair{p}
	leg := h.snap.Pairs[0].FuturesLeg
	for i, st := range []struct {
		mark float64
		want string
	}{
		{10, ""}, {12.5, "crit short DOGE rise_20 x3 Ping"}, {12.6, ""}, {13.1, "crit short DOGE rise_30 x3 Ping"},
		{14.5, "crit short DOGE rise_40 x3 Ping"}, {14.5, ""}, {13.7, ""}, {14.1, ""},
		{13.4, ""}, {14.1, "crit short DOGE rise_40 x3 Ping"}, // 35% 미만 → 재무장 → 41% 다시
	} {
		leg.MarkPrice, leg.LiquidationPrice = st.mark, fp(st.mark*2.5)
		h.tick(5 * time.Second)
		if got := h.spoken(); got != st.want {
			t.Fatalf("step %d mark %v: want %q, got %q", i, st.mark, st.want, got)
		}
	}

	hl := newLiqTest(t)
	hl.on("binance", "ASTERUSDT")
	hl.snap.Unmatched = []HedgedPositionLeg{umLeg("binance", "ASTERUSDT", "long", 95)}
	ul := &hl.snap.Unmatched[0]
	ul.EntryPrice, ul.MarkPrice, ul.LiquidationPrice = 10, 7.9, fp(7.9*0.05)
	hl.tick(0)
	if got := hl.spoken(); got != "crit long ASTER fall_20 x3 Ping" {
		t.Fatalf("long -21%%: want fall_20, got %q", got)
	}

	h.s.Close()
	h2 := newLiqHarness(t, path) // 저장된 텔레그램 레벨 40
	h2.snap.Pairs = []HedgedPositionPair{p}
	h2.tick(0)
	if got := h2.spoken(); got != "" {
		t.Fatalf("restart must not re-speak a level already heard: %q", got)
	}
}

// VT6 (AC-5): 이름·방향 — 1000x 정규화, 녹음 없는 코인·TradFi·기호 섞인 코인 → 이름 없음, TradFi 예외 코인 → 이름, 롱 → long.
func TestLiqVoiceNamingAndSide(t *testing.T) {
	for _, c := range []struct {
		name, sym, side string
		tradFi          bool
		want            string
	}{
		{"1000x", "1000SHIBUSDT", "short", false, "info_short_SHIB"},
		{"unknown coin", "ZZZQUSDT", "short", false, "info_short"},
		{"tradfi", "XAUUSDT", "short", true, "info_short"},
		{"tradfi exempt", "PAXGUSDT", "short", true, "info_short_PAXG"},
		{"long", "ETHUSDT", "long", false, "info_long_ETH"},
		{"non-alphanumeric", "B.TUSDT", "short", false, "info_short"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newLiqTest(t)
			h.clipFiles("tier_70", "info_short", "info_long", "info_short_SHIB", "info_short_XAU", "info_short_PAXG",
				"info_long_ETH", "info_short_B.T")
			h.startVoice()
			h.on("bybit", c.sym)
			leg := umLeg("bybit", c.sym, c.side, 69)
			leg.TradFi = c.tradFi
			h.snap.Unmatched = []HedgedPositionLeg{leg}
			h.tick(0)
			if got, want := h.plays(2), []string{c.want + ".wav", "tier_70.wav"}; !slices.Equal(got, want) {
				t.Fatalf("want %q, got %q", want, got)
			}
		})
	}
}

// VT7 (AC-1, D1): 포지션이 사라졌다 돌아오면 (일반 / 감시 불가 발송 후) 70% 는 정확히 1번, 이미 들은 불리한 변동은 다시 말하지 않는다.
func TestLiqVoicePositionGoneAndBack(t *testing.T) {
	for _, viaDown := range []bool{false, true} {
		t.Run(fmt.Sprintf("afterDown=%v", viaDown), func(t *testing.T) {
			h := newLiqTest(t)
			h.on("bybit", "BTCUSDT")
			pair := voicePair("BTCUSDT", 69, 25)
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
			h.tick(5 * time.Second) // 사라짐 → 상태 초기화
			if viaDown && !strings.Contains(h.last(), "감시 종료") {
				t.Fatalf("setup: want 감시 종료 sent: %q", h.last())
			}
			h.snap.Pairs = []HedgedPositionPair{pair}
			h.tick(5 * time.Second)
			h.tick(5 * time.Second)
			if got := h.spoken(); got != "info short BTC tier_70 x1" {
				t.Fatalf("back: want 70%% once and no adverse re-speak, got %q", got)
			}
		})
	}
}

// WT1 (AC-1, AC-3, AC-5): 재생 순서 — 앞소리 1번, (이름, 문장) × 횟수. 이름 녹음 없음 → 같은 톤 이름 없는 녹음, 문장 녹음 없음 → 건너뛰고 다음 안내.
func TestLiqVoiceComposition(t *testing.T) {
	for _, c := range []struct {
		name  string
		pairs []HedgedPositionPair
		want  []string
	}{
		{"30 beep x3", []HedgedPositionPair{voicePair("BTCUSDT", 29, 0)}, voiceSeq(testBeep, "crit_short_BTC", "tier_30", 3)},
		{"15 siren x5", []HedgedPositionPair{voicePair("BTCUSDT", 14, 0)}, voiceSeq(testSiren, "crit_short_BTC", "tier_15", 5)},
		{"5 siren x7", []HedgedPositionPair{voicePair("BTCUSDT", 4, 0)}, voiceSeq(testSiren, "crit_short_BTC", "tier_5", 7)},
		{"reached siren x10", []HedgedPositionPair{voicePair("BTCUSDT", -1, 0)}, voiceSeq(testSiren, "crit_short_BTC", "tier_0", 10)},
		{"warn x2", []HedgedPositionPair{voicePair("BTCUSDT", 49, 0)}, voiceSeq(nil, "warn_short_BTC", "tier_50", 2)},
		{"info x1", []HedgedPositionPair{voicePair("BTCUSDT", 69, 0)}, voiceSeq(nil, "info_short_BTC", "tier_70", 1)},
		{"adverse beep x3", []HedgedPositionPair{voicePair("BTCUSDT", 150, 25)}, voiceSeq(testBeep, "crit_short_BTC", "rise_20", 3)},
		{"missing name falls back", []HedgedPositionPair{voicePair("ETHUSDT", 29, 0)}, voiceSeq(testBeep, "crit_short", "tier_30", 3)},
		{"missing sentence skipped", []HedgedPositionPair{voicePair("AUSDT", 150, 31), voicePair("BTCUSDT", 69, 0)},
			voiceSeq(nil, "info_short_BTC", "tier_70", 1)}, // rise_30 녹음 없음
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newLiqTest(t)
			h.clipFiles("crit_short_BTC", "warn_short_BTC", "info_short_BTC", "crit_short", "crit_short_A",
				"tier_70", "tier_50", "tier_30", "tier_15", "tier_5", "tier_0", "rise_20")
			h.startVoice()
			for _, p := range c.pairs {
				h.on("bybit", p.FuturesLeg.Symbol)
			}
			h.snap.Pairs = c.pairs
			h.tick(0)
			if got := h.plays(len(c.want)); !slices.Equal(got, c.want) {
				t.Fatalf("want %q\ngot  %q", c.want, got)
			}
		})
	}
}

// WT7 (R1): 앞소리(맥 효과음) 재생이 실패해도 그 비상 안내의 말은 그대로 나온다.
func TestLiqVoiceLeadFailureStillSpeaks(t *testing.T) {
	h := newLiqTest(t)
	h.clipFiles("crit_short_BTC", "tier_15")
	play := h.s.play
	h.s.play = func(ctx context.Context, clip string) error {
		if strings.HasSuffix(clip, ".aiff") {
			return errors.New("no such file")
		}
		return play(ctx, clip)
	}
	h.startVoice()
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{voicePair("BTCUSDT", 14, 0)}
	h.tick(0)
	if want, got := voiceSeq(nil, "crit_short_BTC", "tier_15", 5), h.plays(10); !slices.Equal(got, want) {
		t.Fatalf("want %q\ngot  %q", want, got)
	}
}

// WT2 (AC-4): 안내 재생 중 비상이 오면 바로 끊고 비상을 튼다. 끊긴 안내의 나머지는 틀지 않는다.
func TestLiqVoiceCritInterruptsInfo(t *testing.T) {
	h := newLiqTest(t)
	h.clipFiles("info_short_A", "tier_70", "crit_short_B", "tier_30")
	h.s.play = func(ctx context.Context, path string) error {
		h.played <- path
		if strings.HasPrefix(filepath.Base(path), "info_") {
			<-ctx.Done() // 끊기거나 30초 제한까지 재생 중
			return ctx.Err()
		}
		return nil
	}
	h.startVoice()
	h.on("bybit", "AUSDT")
	h.on("bybit", "BUSDT")
	h.snap.Pairs = []HedgedPositionPair{voicePair("AUSDT", 69, 0), voicePair("BUSDT", 150, 0)}
	h.tick(0)
	if got := h.plays(1); got[0] != "info_short_A.wav" {
		t.Fatalf("setup: info must be playing: %q", got)
	}
	h.snap.Pairs[1] = voicePair("BUSDT", 29, 0)
	h.tick(5 * time.Second)
	if got, want := h.plays(7), voiceSeq(testBeep, "crit_short_B", "tier_30", 3); !slices.Equal(got, want) {
		t.Fatalf("crit must cut the info at once, rest of info dropped:\nwant %q\ngot  %q", want, got)
	}
}

// WT3 (AC-4): 비상은 묶지 않는다 — 한 평가의 비상 2건 모두 도착 순으로 끝까지, 재생 중 온 비상도 앞 비상을 끊지 않는다.
func TestLiqVoiceCritNotBatchedNorInterrupted(t *testing.T) {
	h := newLiqTest(t)
	h.clipFiles("crit_short_A", "crit_short_B", "crit_short_C", "tier_30", "more_1", "more_2")
	var calls atomic.Int32
	first, release := make(chan struct{}), make(chan struct{})
	h.s.play = func(ctx context.Context, path string) error {
		h.played <- path
		if calls.Add(1) == 1 { // 첫 비상의 첫 소리를 붙잡아 둔다
			close(first)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	h.startVoice()
	for _, s := range []string{"AUSDT", "BUSDT", "CUSDT"} {
		h.on("bybit", s)
	}
	h.snap.Pairs = []HedgedPositionPair{voicePair("AUSDT", 29, 0), voicePair("BUSDT", 29, 0), voicePair("CUSDT", 150, 0)}
	h.tick(0)
	select {
	case <-first:
	case <-time.After(2 * time.Second):
		t.Fatalf("first crit did not start")
	}
	h.snap.Pairs[2] = voicePair("CUSDT", 29, 0)
	h.tick(5 * time.Second)
	close(release)
	want := slices.Concat(voiceSeq(testBeep, "crit_short_A", "tier_30", 3), voiceSeq(testBeep, "crit_short_B", "tier_30", 3),
		voiceSeq(testBeep, "crit_short_C", "tier_30", 3))
	if got := h.plays(len(want)); !slices.Equal(got, want) {
		t.Fatalf("want %q\ngot  %q", want, got)
	}
}

// WT4 (AC-4): 한 평가의 안내 70·60·70 → 60 1건 + "외 2 건"; 주의 2건은 묶지 않고 둘 다.
func TestLiqVoiceInfoBatch(t *testing.T) {
	h := newLiqTest(t)
	h.clipFiles("info_short_A", "info_short_B", "info_short_C", "tier_70", "tier_60", "more_1", "more_2",
		"warn_short_D", "warn_short_E", "tier_50")
	h.startVoice()
	for _, s := range []string{"AUSDT", "BUSDT", "CUSDT"} {
		h.on("bybit", s)
	}
	h.snap.Pairs = []HedgedPositionPair{voicePair("AUSDT", 69, 0), voicePair("BUSDT", 59, 0), voicePair("CUSDT", 69, 0)}
	h.tick(0)
	if got, want := h.plays(3), []string{"info_short_B.wav", "tier_60.wav", "more_2.wav"}; !slices.Equal(got, want) {
		t.Fatalf("info batch: want %q, got %q", want, got)
	}
	h.on("bybit", "DUSDT")
	h.on("bybit", "EUSDT")
	h.snap.Pairs = append(h.snap.Pairs, voicePair("DUSDT", 49, 0), voicePair("EUSDT", 49, 0))
	h.tick(5 * time.Second)
	want := slices.Concat(voiceSeq(nil, "warn_short_D", "tier_50", 2), voiceSeq(nil, "warn_short_E", "tier_50", 2))
	if got := h.plays(len(want)); !slices.Equal(got, want) {
		t.Fatalf("warn not batched: want %q, got %q", want, got)
	}
}

// WT5 (AC-7): 켜기·끄기 파일 — 없으면 켜짐, {"enabled":false} 면 무음, 저장값은 새 인스턴스 (재시작) 에서도 유지.
func TestLiqVoiceSwitch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "liq_alerts.db")
	h := newLiqHarness(t, path)
	if !h.s.VoiceEnabled() {
		t.Fatalf("missing file must mean on")
	}
	if err := h.s.SetVoiceEnabled(false); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(filepath.Dir(path), "voice_alert.json")); err != nil || string(data) != `{"enabled":false}` {
		t.Fatalf("flag file next to the db: %q %v", data, err)
	}
	h.clipFiles("crit_short_BTC", "tier_30")
	h.startVoice()
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{voicePair("BTCUSDT", 29, 0)}
	h.tick(0)
	h.plays(0)
	h.s.Stop()
	h.s.Close()

	h2 := newLiqHarness(t, path)
	if h2.s.VoiceEnabled() {
		t.Fatalf("off must survive restart")
	}
	if err := h2.s.SetVoiceEnabled(true); err != nil {
		t.Fatal(err)
	}
	h2.s.Close()
	if h3 := newLiqHarness(t, path); !h3.s.VoiceEnabled() {
		t.Fatalf("on must survive restart")
	}
}

// WT6 (AC-8): 재생 오류·재생 panic 에도 평가는 기다리지 않고 텔레그램은 그대로. panic 뒤 재생 고루틴은 끝나고, 가득 찬 대기열로 넘겨도 막히지 않는다.
func TestLiqVoiceIsolation(t *testing.T) {
	for _, mode := range []string{"error", "panic"} {
		t.Run(mode, func(t *testing.T) {
			h := newLiqTest(t)
			h.clipFiles("crit_short_BTC", "tier_30", "tier_15", "tier_5")
			tried := make(chan struct{}, 100)
			h.s.play = func(context.Context, string) error {
				tried <- struct{}{}
				if mode == "panic" {
					panic("boom")
				}
				return errors.New("afplay failed")
			}
			h.startVoice()
			h.on("bybit", "BTCUSDT")
			h.snap.Pairs = []HedgedPositionPair{voicePair("BTCUSDT", 29, 0)}
			tick := func(d time.Duration) {
				done := make(chan struct{})
				go func() { defer close(done); h.tick(d) }()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Fatalf("evaluate blocked by voice")
				}
			}
			tick(0)
			select {
			case <-tried:
			case <-time.After(2 * time.Second):
				t.Fatalf("worker never tried to play")
			}
			setDist(&h.snap.Pairs[0], 14)
			tick(5 * time.Second)
			if mode == "panic" {
				time.Sleep(100 * time.Millisecond)
				if len(h.s.voice) != 1 {
					t.Fatalf("after a panic the worker must be gone: queued=%d", len(h.s.voice))
				}
				for len(h.s.voice) < cap(h.s.voice) {
					h.s.voice <- nil
				}
			}
			setDist(&h.snap.Pairs[0], 4)
			tick(5 * time.Second)
			if len(h.sent) != 1+2*liqUrgentCopies || !strings.Contains(h.sent[0], "≤30%") || !strings.Contains(h.last(), "≤5%") {
				t.Fatalf("telegram changed: %d %q", len(h.sent), h.sent)
			}
		})
	}
}

// 레지스트리가 그 거래소에서 다른 계약으로 바꾸는 선물(Gate AI_USDT → AIGENSYN)은 다른 토큰 — 젠신으로 말하지 않는다.
func TestVoiceCoinRegistryRemap(t *testing.T) {
	for _, c := range []struct{ ex, sym, want string }{
		{"gate", "AI_USDT", ""}, {"binance", "AIUSDT", ""},
		{"gate", "AIGENSYN_USDT", "AI"}, {"binance", "AIGENSYNUSDT", "AI"}, {"bybit", "AIGENSYNUSDT", "AI"}, {"okx", "AI-USDT-SWAP", "AI"},
		{"binance", "1000SHIBUSDT", "SHIB"}, {"bybit", "SHIB1000USDT", "SHIB"},
	} {
		if got := voiceCoin(c.ex, c.sym, false); got != c.want {
			t.Errorf("voiceCoin(%s, %s) = %q, want %q", c.ex, c.sym, got, c.want)
		}
	}
}
