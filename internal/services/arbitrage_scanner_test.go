package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/londonpotato1/position-monitor/internal/config"
	"github.com/londonpotato1/position-monitor/internal/gap"
)

type fakeArbMarket struct {
	prices map[string][2]float64 // key: ex|coin|market -> bid, ask
	books  map[string][2][][2]float64
	subs   []string
}

func akey(ex, coin string, mt gap.MarketType) string { return ex + "|" + coin + "|" + mt.String() }

func (f *fakeArbMarket) setBook(ex, coin string, mt gap.MarketType, bid, ask, bidQty, askQty float64) {
	if f.prices == nil {
		f.prices = map[string][2]float64{}
		f.books = map[string][2][][2]float64{}
	}
	f.prices[akey(ex, coin, mt)] = [2]float64{bid, ask}
	f.books[akey(ex, coin, mt)] = [2][][2]float64{{{bid, bidQty}}, {{ask, askQty}}}
}

func (f *fakeArbMarket) GetPrice(ex, coin string, mt gap.MarketType) (float64, float64, bool) {
	p, ok := f.prices[akey(ex, coin, mt)]
	return p[0], p[1], ok
}
func (f *fakeArbMarket) GetOrderbook(ex, coin string, mt gap.MarketType) ([][2]float64, [][2]float64, bool) {
	b, ok := f.books[akey(ex, coin, mt)]
	return b[0], b[1], ok
}
func (f *fakeArbMarket) Subscribe(ex, coin string, mt gap.MarketType) error {
	f.subs = append(f.subs, "+"+akey(ex, coin, mt))
	return nil
}
func (f *fakeArbMarket) Unsubscribe(ex, coin string, mt gap.MarketType) error {
	f.subs = append(f.subs, "-"+akey(ex, coin, mt))
	return nil
}

type fixedRate float64

func (r fixedRate) GetRate(context.Context) float64 { return float64(r) }

type recNotifier struct{ msgs []string }

func (n *recNotifier) SendAsync(m string) { n.msgs = append(n.msgs, m) }

func testCfg() config.ArbitrageConfig {
	return config.ArbitrageConfig{
		Enabled: true, TopN: 10, MinGapPct: 1.0, MinNotionalUSDT: 300,
		ScanIntervalSec: 5, ConfirmScans: 2, CooldownMin: 10, UniverseRefreshMin: 30, NotifyTelegram: true,
	}
}

func newTestScanner(m *fakeArbMarket, n *recNotifier, cfg config.ArbitrageConfig) *ArbitrageScanner {
	s := NewArbitrageScanner(cfg, m, fixedRate(1500), n,
		[]string{"upbit", "binance"}, []string{"binance", "bybit"},
		map[string]bool{"upbit": true}, zerolog.Nop())
	s.coins = []string{"ETH"}
	return s
}

// 임계값 이상이 연속 ConfirmScans 번 관측돼야 알리고, 쿨다운 안에서는 다시 알리지 않는다.
func TestScanConfirmAndCooldown(t *testing.T) {
	m := &fakeArbMarket{}
	// binance 현물 bid 102 vs bybit 선물 ask 100 → +2% (spot_rich). 수량 충분(10개 × $100 = $1000).
	m.setBook("binance", "ETH", gap.MarketSpot, 102, 102.1, 10, 10)
	m.setBook("bybit", "ETH", gap.MarketFutures, 99.9, 100, 10, 10)
	n := &recNotifier{}
	s := newTestScanner(m, n, testCfg())
	now := time.Now()
	s.now = func() time.Time { return now }

	s.scan(context.Background())
	if len(n.msgs) != 0 {
		t.Fatalf("1st scan alerted early: %v", n.msgs)
	}
	if got := s.Opportunities(); len(got) != 1 || got[0].Confirmed != 1 {
		t.Fatalf("opportunities after 1st scan = %+v", got)
	}

	s.scan(context.Background())
	if len(n.msgs) != 1 {
		t.Fatalf("2nd scan should alert once, got %d", len(n.msgs))
	}
	if !strings.Contains(n.msgs[0], "ETH") || !strings.Contains(n.msgs[0], "+2.00%") {
		t.Errorf("unexpected message: %s", n.msgs[0])
	}

	s.scan(context.Background()) // 쿨다운 중
	if len(n.msgs) != 1 {
		t.Fatalf("alerted again inside cooldown: %d", len(n.msgs))
	}

	now = now.Add(11 * time.Minute)
	s.scan(context.Background())
	if len(n.msgs) != 2 {
		t.Fatalf("should alert again after cooldown, got %d", len(n.msgs))
	}
}

// 갭이 한 번 사라지면 연속 카운트가 리셋된다 (WS 순간 튐 방지).
func TestScanStreakResetsWhenGapDisappears(t *testing.T) {
	m := &fakeArbMarket{}
	m.setBook("binance", "ETH", gap.MarketSpot, 102, 102.1, 10, 10)
	m.setBook("bybit", "ETH", gap.MarketFutures, 99.9, 100, 10, 10)
	n := &recNotifier{}
	s := newTestScanner(m, n, testCfg())

	s.scan(context.Background()) // streak 1
	m.setBook("binance", "ETH", gap.MarketSpot, 100, 100.1, 10, 10)
	s.scan(context.Background()) // 갭 사라짐 → 리셋
	m.setBook("binance", "ETH", gap.MarketSpot, 102, 102.1, 10, 10)
	s.scan(context.Background()) // 다시 streak 1
	if len(n.msgs) != 0 {
		t.Fatalf("alerted despite non-consecutive observations: %v", n.msgs)
	}
}

// 최우선 호가 규모가 MinNotionalUSDT 미만이면 제외한다.
func TestScanSkipsThinBook(t *testing.T) {
	m := &fakeArbMarket{}
	m.setBook("binance", "ETH", gap.MarketSpot, 102, 102.1, 1, 1) // 1 × $100 = $100 < 300
	m.setBook("bybit", "ETH", gap.MarketFutures, 99.9, 100, 1, 1)
	s := newTestScanner(m, &recNotifier{}, testCfg())
	s.scan(context.Background())
	if got := s.Opportunities(); len(got) != 0 {
		t.Fatalf("thin book should be skipped, got %+v", got)
	}
}

// 25% 를 넘는 갭은 티커 충돌/데이터 오류로 보고 제외한다.
func TestScanSkipsSuspectGap(t *testing.T) {
	m := &fakeArbMarket{}
	m.setBook("binance", "ETH", gap.MarketSpot, 160, 160.1, 10, 10) // +60% (상한 50% 초과)
	m.setBook("bybit", "ETH", gap.MarketFutures, 99.9, 100, 10, 10)
	s := newTestScanner(m, &recNotifier{}, testCfg())
	s.scan(context.Background())
	if got := s.Opportunities(); len(got) != 0 {
		t.Fatalf("suspect gap should be skipped, got %+v", got)
	}
}

// 국내 현물은 환율을 곱해 비교하고 김프로 표기한다.
func TestScanKimchi(t *testing.T) {
	m := &fakeArbMarket{}
	// 선물 ask 100 USDT × 1500 = 150,000 KRW. 업비트 bid 151,800 → +1.2%
	m.setBook("upbit", "ETH", gap.MarketSpot, 151_800, 151_900, 10, 10)
	m.setBook("binance", "ETH", gap.MarketFutures, 99.9, 100, 10, 10)
	n := &recNotifier{}
	cfg := testCfg()
	cfg.ConfirmScans = 1
	s := newTestScanner(m, n, cfg)
	s.scan(context.Background())
	if len(n.msgs) != 1 || !strings.Contains(n.msgs[0], "김프") || !strings.Contains(n.msgs[0], "KRW") {
		t.Fatalf("want 김프 alert in KRW, got %v", n.msgs)
	}
}

// 국내 거래소는 상장된 코인만 구독하고, 선물은 전 거래소를 구독한다.
func TestDesiredSubsRespectsDomesticListing(t *testing.T) {
	s := newTestScanner(&fakeArbMarket{}, nil, testCfg())
	want := s.desiredSubs([]string{"ETH", "NEWCOIN"}, map[string]map[string]bool{"upbit": {"ETH": true}})
	if !want[arbSub{"upbit", "ETH", gap.MarketSpot}] {
		t.Error("upbit ETH spot should be subscribed")
	}
	if want[arbSub{"upbit", "NEWCOIN", gap.MarketSpot}] {
		t.Error("upbit NEWCOIN is not listed and must not be subscribed")
	}
	if !want[arbSub{"bybit", "NEWCOIN", gap.MarketFutures}] || !want[arbSub{"binance", "NEWCOIN", gap.MarketSpot}] {
		t.Error("overseas venues should be subscribed for every coin")
	}
}

// 상장 목록 조회가 실패하면 기존 국내 구독을 끊지 않는다.
func TestRefreshKeepsDomesticSubsOnListingFailure(t *testing.T) {
	m := &fakeArbMarket{}
	s := newTestScanner(m, nil, testCfg())
	s.universe = func(context.Context, int) ([]string, error) { return []string{"ETH"}, nil }
	s.listed = func(context.Context, string) (map[string]bool, error) { return map[string]bool{"ETH": true}, nil }
	s.refreshUniverse(context.Background())
	if !s.subs[arbSub{"upbit", "ETH", gap.MarketSpot}] {
		t.Fatal("setup: upbit ETH should be subscribed")
	}

	s.listed = func(context.Context, string) (map[string]bool, error) { return nil, context.DeadlineExceeded }
	m.subs = nil
	s.refreshUniverse(context.Background())
	for _, e := range m.subs {
		if strings.HasPrefix(e, "-upbit") {
			t.Fatalf("domestic sub dropped on listing failure: %v", m.subs)
		}
	}
}

func TestFetchBinanceTopCoins(t *testing.T) {
	body := `[
	 {"symbol":"BTCUSDT","quoteVolume":"9000"},
	 {"symbol":"ETHUSDT","quoteVolume":"5000"},
	 {"symbol":"1000PEPEUSDT","quoteVolume":"99999"},
	 {"symbol":"BTCUSDT_250627","quoteVolume":"88888"},
	 {"symbol":"USDCUSDT","quoteVolume":"77777"},
	 {"symbol":"BTCUSDC","quoteVolume":"66666"},
	 {"symbol":"SOLUSDT","quoteVolume":"7000"},
	 {"symbol":"DOGEUSDT","quoteVolume":"0"}
	]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer srv.Close()

	got, err := FetchBinanceTopCoins(context.Background(), srv.Client(), srv.URL, 2)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "BTC,SOL" {
		t.Errorf("top coins = %v, want [BTC SOL] (volume order; no 1000x, quarterly, stable, USDC-quoted, zero-volume)", got)
	}
}

func TestFetchKRWListedCoins(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"market":"KRW-BTC"},{"market":"BTC-ETH"},{"market":"KRW-xrp"}]`))
	}))
	defer srv.Close()
	got, err := FetchKRWListedCoins(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !got["BTC"] || !got["XRP"] || got["ETH"] {
		t.Errorf("listed = %v, want BTC and XRP only (KRW markets)", got)
	}
}

// 조건을 벗어난 갭은 30초 동안 stale 로 목록에 남고, 그 뒤에 사라진다.
func TestScanKeepsStaleGapForGracePeriod(t *testing.T) {
	m := &fakeArbMarket{}
	m.setBook("binance", "ETH", gap.MarketSpot, 102, 102.1, 10, 10)
	m.setBook("bybit", "ETH", gap.MarketFutures, 99.9, 100, 10, 10)
	s := newTestScanner(m, &recNotifier{}, testCfg())
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }

	s.scan(context.Background())
	if o := s.Opportunities(); len(o) == 0 || o[0].Stale {
		t.Fatalf("want fresh gap, got %+v", o)
	}

	m.setBook("binance", "ETH", gap.MarketSpot, 100, 100.1, 10, 10) // 갭 사라짐
	now = now.Add(20 * time.Second)
	s.scan(context.Background())
	if o := s.Opportunities(); len(o) == 0 || !o[0].Stale {
		t.Fatalf("want stale gap kept at 20s, got %+v", o)
	}

	now = now.Add(11 * time.Second) // 마지막 관측 후 31초
	s.scan(context.Background())
	if o := s.Opportunities(); len(o) != 0 {
		t.Fatalf("want gap dropped after 30s, got %+v", o)
	}
}
