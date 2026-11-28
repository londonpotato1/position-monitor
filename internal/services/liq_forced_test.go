package services

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/londonpotato1/position-monitor/internal/notify"
)

// F1 (AC-3): Forced 만으로 (평가 없이) 사이렌 3번 → (이름, adl/liq) × 5. 롱은 long 이름.
func TestLiqForcedVoiceWithoutTick(t *testing.T) {
	h := newLiqTest(t)
	h.clipFiles("crit_short_BTC", "crit_long_BTC", "adl", "liq")
	h.startVoice()
	h.s.Forced("bybit", "BTCUSDT", "short", "adl", h.now)
	if got, want := h.plays(13), voiceSeq(testSiren, "crit_short_BTC", "adl", 5); !slices.Equal(got, want) {
		t.Fatalf("adl short:\nwant %q\ngot  %q", want, got)
	}
	h.s.Forced("bybit", "BTCUSDT", "long", "liq", h.now)
	if got, want := h.plays(13), voiceSeq(testSiren, "crit_long_BTC", "liq", 5); !slices.Equal(got, want) {
		t.Fatalf("liq long:\nwant %q\ngot  %q", want, got)
	}
	if len(h.sent) != 0 {
		t.Fatalf("telegram waits for the evaluation: %q", h.sent)
	}
}

// F2 (S7): 이름 규칙은 judge 와 같다 — 1000x 정규화, 녹음 없는 코인·기호 섞인 코인 → 이름 없는 녹음.
func TestLiqForcedVoiceNaming(t *testing.T) {
	hj := newLiqTest(t) // judge 가 고르는 이름
	hj.on("bybit", "1000PEPEUSDT")
	hj.snap.Unmatched = []HedgedPositionLeg{umLeg("bybit", "1000PEPEUSDT", "short", 69)}
	hj.tick(0)
	if got := hj.spoken(); got != "info short PEPE tier_70 x1" {
		t.Fatalf("judge naming: %q", got)
	}
	hf := newLiqTest(t)
	hf.s.Forced("bybit", "1000PEPEUSDT", "short", "adl", hf.now)
	if got := hf.spoken(); got != "crit short PEPE adl x5 Sosumi Sosumi Sosumi" {
		t.Fatalf("Forced must pick the same coin as judge: %q", got)
	}

	for _, c := range []struct{ name, sym, want string }{
		{"1000x", "1000PEPEUSDT", "crit_short_PEPE"},
		{"unknown coin", "ZZZQUSDT", "crit_short"},
		{"non-alphanumeric", "B.TUSDT", "crit_short"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newLiqTest(t)
			h.clipFiles("crit_short", "crit_short_PEPE", "crit_short_B.T", "adl")
			h.startVoice()
			h.s.Forced("bybit", c.sym, "short", "adl", h.now)
			if got, want := h.plays(13), voiceSeq(testSiren, c.want, "adl", 5); !slices.Equal(got, want) {
				t.Fatalf("want %q\ngot  %q", want, got)
			}
		})
	}
}

// F3 (AC-1): 같은 거래소·심볼·종류는 60초에 1번. 다른 종류는 따로, 60초가 지나면 다시.
func TestLiqForcedDedupe(t *testing.T) {
	h := newLiqTest(t)
	var seen int
	h.s.Forced("binance", "WLFIUSDT", "short", "adl", h.now)
	h.s.Forced("binance", "WLFIUSDT", "short", "adl", h.now)
	if got := h.spoken(); got != "crit short WLFI adl x5 Sosumi Sosumi Sosumi" {
		t.Fatalf("duplicate within 60s must be spoken once: %q", got)
	}
	h.tick(0)
	if n := h.newSent(&seen); n != liqUrgentCopies || strings.Count(h.last(), "[ADL 발생]") != 1 {
		t.Fatalf("duplicate within 60s must give one line: %d %q", n, h.last())
	}

	h.s.Forced("binance", "WLFIUSDT", "short", "liq", h.now)
	if got := h.spoken(); got != "crit short WLFI liq x5 Sosumi Sosumi Sosumi" {
		t.Fatalf("other kind is not deduped: %q", got)
	}
	h.tick(0)
	if n := h.newSent(&seen); n != liqUrgentCopies || !strings.Contains(h.last(), "[강제 청산 발생]") {
		t.Fatalf("other kind line: %d %q", n, h.last())
	}

	h.now = h.now.Add(59 * time.Second)
	h.s.Forced("binance", "WLFIUSDT", "short", "adl", h.now)
	if got := h.spoken(); got != "" {
		t.Fatalf("59s after the accepted one is still a duplicate: %q", got)
	}
	h.now = h.now.Add(time.Second)
	h.s.Forced("binance", "WLFIUSDT", "short", "adl", h.now)
	if got := h.spoken(); got != "crit short WLFI adl x5 Sosumi Sosumi Sosumi" {
		t.Fatalf("60s after the accepted one is accepted again: %q", got)
	}
	h.tick(0)
	if n := h.newSent(&seen); n != liqUrgentCopies || strings.Count(h.last(), "[ADL 발생]") != 1 {
		t.Fatalf("after 60s: %d %q", n, h.last())
	}
}

// F4 (AC-2, B2): ON 키가 하나도 없어도 줄은 나간다 (긴급 10회). 다음 평가는 조용하고, 시작 메시지는 키를 켤 때까지 아껴 둔다.
func TestLiqForcedSentWithNoKeysOn(t *testing.T) {
	h := newLiqTest(t)
	var seen int
	h.tick(0)
	if h.attempts != 0 {
		t.Fatalf("no keys and nothing pending: nothing sent, got %d attempts", h.attempts)
	}
	h.s.Forced("binance", "BTCUSDT", "short", "adl", h.now)
	h.tick(0)
	if n, want := h.newSent(&seen), "[ADL 발생] binance BTCUSDT 숏 — 12:00:00"+liqSep+liqFooter; n != liqUrgentCopies || h.last() != want {
		t.Fatalf("want %d x %q, got %d %q", liqUrgentCopies, want, n, h.sent)
	}
	h.s.Forced("bybit", "ETHUSDT", "long", "liq", time.Time{}) // 사건 시각 없음 → 시각 생략
	h.tick(5 * time.Second)
	if n, want := h.newSent(&seen), "[강제 청산 발생] bybit ETHUSDT 롱"+liqSep+liqFooter; n != liqUrgentCopies || h.last() != want {
		t.Fatalf("want %d x %q, got %d %q", liqUrgentCopies, want, n, h.sent)
	}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 {
		t.Fatalf("sent lines must not repeat: %d", n)
	}
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{sfPair("bybit", "BTCUSDT", 150)}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "모니터링 시작 (ON 1개)") {
		t.Fatalf("start message still comes with the first key: %d %q", n, h.last())
	}
}

// F5 (AC-3, OD-2): 전달 불가여도 음성은 바로, 텔레그램은 전달 가능해지면 1번. 10분 넘게 묵은 줄은 1회만.
func TestLiqForcedUndeliverable(t *testing.T) {
	for _, c := range []struct {
		name   string
		wait   time.Duration
		copies int
	}{{"fresh", 5 * time.Minute, liqUrgentCopies}, {"older than 10 min", 11 * time.Minute, 1}} {
		t.Run(c.name, func(t *testing.T) {
			h := newLiqTest(t)
			h.disabled = notify.ErrMasterOff
			h.s.Forced("bybit", "BTCUSDT", "short", "adl", h.now)
			if got := h.spoken(); got != "crit short BTC adl x5 Sosumi Sosumi Sosumi" {
				t.Fatalf("voice is not gated by telegram: %q", got)
			}
			h.tick(c.wait)
			if h.attempts != 0 {
				t.Fatalf("undeliverable: want 0 attempts, got %d", h.attempts)
			}
			h.disabled = nil
			h.tick(0)
			if len(h.sent) != c.copies || !strings.HasPrefix(h.last(), "[ADL 발생] bybit BTCUSDT 숏 — 12:00:00") {
				t.Fatalf("want %d copies of the line, got %d %q", c.copies, len(h.sent), h.sent)
			}
			h.tick(5 * time.Second)
			if len(h.sent) != c.copies || h.spoken() != "" {
				t.Fatalf("line sent once and voice not repeated: %d", len(h.sent))
			}
		})
	}
}

// F6 (B2): 첫 전송 실패 → 다음 평가에 다시, 음성은 다시 말하지 않는다.
func TestLiqForcedSendFailureRetries(t *testing.T) {
	h := newLiqTest(t)
	h.fail = []error{errors.New("network")}
	h.s.Forced("bybit", "BTCUSDT", "short", "liq", h.now)
	if got := h.spoken(); got != "crit short BTC liq x5 Sosumi Sosumi Sosumi" {
		t.Fatalf("setup voice: %q", got)
	}
	h.tick(0)
	if h.attempts != 1 || len(h.sent) != 0 {
		t.Fatalf("first send must fail: attempts=%d sent=%d", h.attempts, len(h.sent))
	}
	h.tick(5 * time.Second)
	if len(h.sent) != liqUrgentCopies || !strings.Contains(h.last(), "[강제 청산 발생] bybit BTCUSDT 숏") {
		t.Fatalf("line must be retried: %q", h.sent)
	}
	h.tick(5 * time.Second)
	if len(h.sent) != liqUrgentCopies || h.spoken() != "" {
		t.Fatalf("no resend after success, no re-spoken voice: %d", len(h.sent))
	}
}

// F7 (AC-8): 음성 끔 → 재생 없음, 텔레그램은 그대로.
func TestLiqForcedVoiceSwitchOff(t *testing.T) {
	h := newLiqTest(t)
	h.clipFiles("crit_short_BTC", "adl")
	if err := h.s.SetVoiceEnabled(false); err != nil {
		t.Fatal(err)
	}
	h.startVoice()
	h.s.Forced("bybit", "BTCUSDT", "short", "adl", h.now)
	h.plays(0)
	h.tick(0)
	if len(h.sent) != liqUrgentCopies || !strings.Contains(h.last(), "[ADL 발생]") {
		t.Fatalf("telegram must still go out: %q", h.sent)
	}
}

// F8 (B2): 음성 대기열이 가득해도 Forced 는 바로 돌아오고 텔레그램 줄은 남는다.
func TestLiqForcedVoiceQueueFull(t *testing.T) {
	h := newLiqTest(t)
	h.s.voice = make(chan []voiceItem) // 받는 쪽 없음 = 넘기면 항상 가득
	done := make(chan struct{})
	go func() { defer close(done); h.s.Forced("bybit", "BTCUSDT", "short", "adl", h.now) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("Forced blocked on a full voice queue")
	}
	h.tick(0)
	if len(h.sent) != liqUrgentCopies || !strings.Contains(h.last(), "[ADL 발생]") {
		t.Fatalf("telegram line must still be queued: %q", h.sent)
	}
}

// F9 (B1): Start 전·Stop 후·Close 후·평가와 동시에 불러도 panic·막힘 없음.
func TestLiqForcedLifecycleAndConcurrency(t *testing.T) {
	h := newLiqTest(t)
	call := func(sym string) {
		done := make(chan struct{})
		go func() { defer close(done); h.s.Forced("bybit", sym, "short", "adl", h.now) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("Forced blocked (%s)", sym)
		}
	}
	call("AUSDT") // Start 전
	h.startVoice()
	var wg sync.WaitGroup
	for _, sym := range []string{"BUSDT", "CUSDT", "DUSDT", "EUSDT"} {
		wg.Add(1)
		go func() { defer wg.Done(); h.s.Forced("bybit", sym, "short", "liq", time.Time{}) }()
	}
	h.s.evaluate(nil) // 동시 평가 (경합 검사는 -race)
	wg.Wait()
	h.s.Stop()
	call("FUSDT") // Stop 후
	h.s.Close()
	call("GUSDT") // Close 후
	h.s.evaluate(nil)
	if len(h.sent) == 0 || !strings.Contains(strings.Join(h.sent, ""), "bybit GUSDT") {
		t.Fatalf("lines accepted across the lifecycle must still be sent: %q", h.sent)
	}
}

// F10 (AC-7): 키 ON + 같은 평가의 단계 알림 → 한 메시지에 둘 다, 다음 평가는 둘 다 다시 보내지 않는다.
func TestLiqForcedWithTierAlert(t *testing.T) {
	h := newLiqTest(t)
	var seen int
	h.on("bybit", "BTCUSDT")
	h.snap.Pairs = []HedgedPositionPair{sfPair("bybit", "BTCUSDT", 150)}
	h.tick(0)
	if n := h.newSent(&seen); n != 1 || !strings.Contains(h.last(), "모니터링 시작") {
		t.Fatalf("setup: %d %q", n, h.sent)
	}
	setDist(&h.snap.Pairs[0], 12)
	h.s.Forced("binance", "ETHUSDT", "short", "adl", h.now)
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != liqUrgentCopies || !strings.Contains(h.last(), "[ADL 발생] binance ETHUSDT") ||
		!strings.Contains(h.last(), "[청산 근접 ≤15%]") {
		t.Fatalf("both lines in one urgent message: %d %q", n, h.last())
	}
	h.tick(5 * time.Second)
	if n := h.newSent(&seen); n != 0 {
		t.Fatalf("both committed, nothing resent: %d %q", n, h.sent[len(h.sent)-n:])
	}
}
