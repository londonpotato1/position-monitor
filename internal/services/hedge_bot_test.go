package services

import (
	"strings"
	"testing"
)

func testPairs() HedgedPositionsResponse {
	liq := 120.0
	pnl := 5.5
	return HedgedPositionsResponse{
		Pairs: []HedgedPositionPair{
			{
				PairID: "upbit_binance_ETH", Coin: "ETH", PairType: "spot_futures", MatchedSize: 2, FuturesPnL: -3.25,
				SpotLeg:    &HedgedPositionLeg{Exchange: "upbit", MarketType: "spot", Side: "holding", Size: 2, ValueUSD: 6000, SpotPnlUSD: &pnl},
				FuturesLeg: &HedgedPositionLeg{Exchange: "binance", MarketType: "futures", Side: "short", Size: 2, EntryPrice: 3000, MarkPrice: 100, LiquidationPrice: &liq, PnL: -3.25, Leverage: 3},
			},
			{
				PairID: "upbit_bybit_BTC", Coin: "BTC", PairType: "spot_futures", MatchedSize: 0.5, FuturesPnL: 10,
				SpotLeg:    &HedgedPositionLeg{Exchange: "upbit", MarketType: "spot", Side: "holding", Size: 0.5},
				FuturesLeg: &HedgedPositionLeg{Exchange: "bybit", MarketType: "futures", Side: "short", Size: 0.5, EntryPrice: 60000, MarkPrice: 61000},
			},
			{
				PairID: "binance_okx_SOL_ff", Coin: "SOL", PairType: "futures_futures", MatchedSize: 10,
				LongLeg:  &HedgedPositionLeg{Exchange: "binance", MarketType: "futures", Side: "long", Size: 10},
				ShortLeg: &HedgedPositionLeg{Exchange: "okx", MarketType: "futures", Side: "short", Size: 10},
			},
		},
		FailedExchanges: []FailedExchange{{Exchange: "gate", Scope: "futures"}},
	}
}

func TestHedgeListReply(t *testing.T) {
	r := hedgeListReply(testPairs())
	// 코인 알파벳순: BTC, ETH, SOL
	b, e, s := strings.Index(r.HTML, "BTC"), strings.Index(r.HTML, "ETH"), strings.Index(r.HTML, "SOL")
	if !(b >= 0 && b < e && e < s) {
		t.Fatalf("정렬 순서 오류: %s", r.HTML)
	}
	for _, want := range []string{"3건", "합계 🟢 +$12.25", "UPBIT 현물 ↔ BINANCE 선물(SHORT)", "BINANCE 선물(LONG) ↔ OKX 선물(SHORT)", "+$2.25", "gate/futures"} {
		if !strings.Contains(r.HTML, want) {
			t.Errorf("%q 없음: %s", want, r.HTML)
		}
	}
	if len(r.Buttons) != 2 || len(r.Buttons[0]) != 3 { // 코인 1행 + 메뉴 행
		t.Fatalf("코인 버튼 3개 1행 + 메뉴 행 기대: %+v", r.Buttons)
	}
	if got := r.Buttons[0][0].Data; got != "h:upbit_bybit_BTC" {
		t.Errorf("callback data = %q", got)
	}
}

func TestHedgeListReply_Empty(t *testing.T) {
	r := hedgeListReply(HedgedPositionsResponse{})
	if !strings.Contains(r.HTML, "없습니다") || len(r.Buttons) != 0 {
		t.Fatalf("빈 목록 응답 오류: %+v", r)
	}
}

func TestHedgeListReply_ButtonRows(t *testing.T) {
	var resp HedgedPositionsResponse
	for _, c := range []string{"A", "B", "C", "D"} {
		resp.Pairs = append(resp.Pairs, HedgedPositionPair{PairID: "x_" + c, Coin: c})
	}
	r := hedgeListReply(resp)
	// 코인 버튼 3+1 배치 뒤에 새로고침/도움말 메뉴 행이 붙는다.
	if len(r.Buttons) != 3 || len(r.Buttons[0]) != 3 || len(r.Buttons[1]) != 1 || r.Buttons[2][1].Data != botCallbackHelp {
		t.Fatalf("3+1 + 메뉴 행 배치 기대: %+v", r.Buttons)
	}
}

func TestHedgeDetailReply_ByPairID(t *testing.T) {
	r := hedgeDetailReply(testPairs(), "upbit_binance_ETH", false)
	for _, want := range []string{"ETH", "총 PnL 🟢 +$2.25", "[현물] UPBIT", "≈$6000.00", "PnL +$5.50", "[선물] BINANCE", "SHORT 3x", "진입 3000 → 마크 100", "청산 120 (마크 대비 +20.0%)", "PnL -$3.25"} {
		if !strings.Contains(r.HTML, want) {
			t.Errorf("%q 없음: %s", want, r.HTML)
		}
	}
	if strings.Contains(r.HTML, "BTC") {
		t.Errorf("다른 쌍이 섞임: %s", r.HTML)
	}
}

func TestHedgeDetailReply_FuturesFuturesLegs(t *testing.T) {
	r := hedgeDetailReply(testPairs(), "SOL", true)
	if !strings.Contains(r.HTML, "[선물] BINANCE</b> LONG") || !strings.Contains(r.HTML, "[선물] OKX</b> SHORT") {
		t.Fatalf("Long/Short 다리 누락: %s", r.HTML)
	}
}

func TestHedgeDetailReply_ByCoinMultiplePairs(t *testing.T) {
	resp := testPairs()
	resp.Pairs = append(resp.Pairs, HedgedPositionPair{PairID: "bithumb_okx_ETH", Coin: "ETH", MatchedSize: 1,
		SpotLeg: &HedgedPositionLeg{Exchange: "bithumb", MarketType: "spot", Size: 1}})
	r := hedgeDetailReply(resp, "ETH", true)
	if strings.Count(r.HTML, "<b>ETH</b>") != 2 {
		t.Fatalf("ETH 쌍 2개 기대: %s", r.HTML)
	}
}

func TestHedgeDetailReply_NotFound(t *testing.T) {
	r := hedgeDetailReply(testPairs(), "DOGE", true)
	if !strings.Contains(r.HTML, "찾을 수 없습니다") {
		t.Fatalf("not found 안내 누락: %s", r.HTML)
	}
}

func TestHedgeDetailReply_EscapesHTML(t *testing.T) {
	resp := HedgedPositionsResponse{Pairs: []HedgedPositionPair{{PairID: "p", Coin: "<X>",
		SpotLeg: &HedgedPositionLeg{Exchange: "a&b", MarketType: "spot"}}}}
	r := hedgeDetailReply(resp, "p", false)
	if strings.Contains(r.HTML, "<X>") || !strings.Contains(r.HTML, "&lt;X&gt;") || !strings.Contains(r.HTML, "A&amp;B") {
		t.Fatalf("이스케이프 오류: %s", r.HTML)
	}
}

func TestFmtUSD(t *testing.T) {
	if fmtUSD(1.5) != "+$1.50" || fmtUSD(-2) != "-$2.00" || fmtUSD(0) != "+$0.00" {
		t.Fatal("fmtUSD 형식 오류")
	}
}

func TestPairTotalPnL(t *testing.T) {
	pnl := 5.5
	sf := HedgedPositionPair{FuturesPnL: -3, SpotLeg: &HedgedPositionLeg{SpotPnlUSD: &pnl}}
	if got, known := pairTotalPnL(sf); got != 2.5 || !known {
		t.Errorf("현물+선물 합산 오류: %v %v", got, known)
	}
	unknown := HedgedPositionPair{FuturesPnL: -3, SpotLeg: &HedgedPositionLeg{}}
	if got, known := pairTotalPnL(unknown); got != -3 || known {
		t.Errorf("현물 PnL 미확인 처리 오류: %v %v", got, known)
	}
	ff := HedgedPositionPair{PairType: "futures_futures", FuturesPnL: 4, SpotLeg: &HedgedPositionLeg{SpotPnlUSD: &pnl}}
	if got, known := pairTotalPnL(ff); got != 4 || !known {
		t.Errorf("선물-선물은 현물 PnL 을 더하면 안 됨: %v %v", got, known)
	}
}
