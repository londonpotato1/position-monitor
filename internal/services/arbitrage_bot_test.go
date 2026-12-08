package services

import (
	"strings"
	"testing"

	"github.com/londonpotato1/position-monitor/internal/gap"
)

func TestArbitrageBotHandler(t *testing.T) {
	s := &ArbitrageScanner{current: []gap.Opportunity{
		{Coin: "BTC", SpotEx: "upbit", FutEx: "binance", Kimchi: true, Direction: gap.DirSpotRich, GapPct: 1.5, L1USDT: 1200},
		{Coin: "ETH", SpotEx: "bybit", FutEx: "okx", Direction: gap.DirFuturesRich, GapPct: 0.8},
	}}
	h := NewArbitrageBotHandler(func() *ArbitrageScanner { return s })

	if r := h("/arb"); !strings.Contains(r.HTML, "BTC") || !strings.Contains(r.HTML, "ETH") || !strings.Contains(r.HTML, "김프") || len(r.Buttons) == 0 {
		t.Fatalf("/arb: %+v", r)
	}
	if r := h("/arb@MyBot eth"); strings.Contains(r.HTML, "BTC") || !strings.Contains(r.HTML, "ETH") {
		t.Fatalf("/arb eth should filter: %q", r.HTML)
	}
	if r := h("/arb XRP"); !strings.Contains(r.HTML, "XRP") {
		t.Fatalf("empty coin reply: %q", r.HTML)
	}
	if r := h(arbCallbackRefresh); !strings.Contains(r.HTML, "BTC") {
		t.Fatalf("refresh: %q", r.HTML)
	}
	if r := h("/hedge"); r.HTML != "" {
		t.Fatalf("must ignore other commands: %q", r.HTML)
	}
	off := NewArbitrageBotHandler(func() *ArbitrageScanner { return nil })
	if r := off("/arb"); !strings.Contains(r.HTML, "꺼져") {
		t.Fatalf("disabled: %q", r.HTML)
	}
}

func TestBotHelpButtons(t *testing.T) {
	h := NewHedgeBotHandler(nil)
	for _, in := range []string{"/help", "/start", botCallbackHelp} {
		r := h(in)
		if !strings.Contains(r.HTML, "/arb") || len(r.Buttons) == 0 {
			t.Fatalf("%s: %+v", in, r)
		}
	}
}
