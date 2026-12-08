package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/londonpotato1/position-monitor/internal/config"
	"github.com/londonpotato1/position-monitor/internal/gap"
)

const (
	binanceFuturesTicker24hURL = "https://fapi.binance.com/fapi/v1/ticker/24hr"
	upbitMarketAllURL          = "https://api.upbit.com/v1/market/all"
	bithumbMarketAllURL        = "https://api.bithumb.com/v1/market/all"

	// suspectGapPct 이 값을 넘는 갭은 실제 차익이 아니라 티커 충돌(다른 토큰이 같은 심볼)이나
	// 데이터 오류일 가능성이 높아 알림/목록에서 제외한다. 거래량 상위 코인에서 50% 갭은 현실적으로 나오지 않는다.
	suspectGapPct = 50.0

	// arbKeepDuration 조건을 벗어난 갭을 목록에 남겨두는 시간. 임계값 근처에서 호가가 흔들려
	// 목록이 깜빡이는 것을 막는다. 알림 판정(연속 확인/쿨다운)에는 영향 없음.
	arbKeepDuration = 30 * time.Second
)

// arbMarket 스캐너가 쓰는 시세/구독 기능. *gap.Manager 가 그대로 만족한다.
type arbMarket interface {
	GetPrice(exchange, symbol string, marketType gap.MarketType) (bid, ask float64, ok bool)
	GetOrderbook(exchange, symbol string, marketType gap.MarketType) (bids, asks [][2]float64, ok bool)
	Subscribe(exchange, symbol string, marketType gap.MarketType) error
	Unsubscribe(exchange, symbol string, marketType gap.MarketType) error
}

// arbRate KRW/USDT 환율 제공. *gap.ExchangeRateManager 가 만족한다.
type arbRate interface {
	GetRate(ctx context.Context) float64
}

type arbSub struct {
	exchange string
	coin     string
	market   gap.MarketType
}

type arbKey struct {
	coin   string
	spotEx string
	futEx  string
	dir    string
}

type arbStreak struct {
	count int
}

// ArbitrageScanner 바이낸스 거래대금 상위 코인의 현물-선물 갭을 모든 거래소 조합에 대해 감시하고,
// 임계값을 연속으로 넘으면 텔레그램으로 알린다.
type ArbitrageScanner struct {
	cfg      config.ArbitrageConfig
	mkt      arbMarket
	rate     arbRate
	notifier asyncNotifier // nil 가능
	logger   zerolog.Logger

	spotExs  []string
	futExs   []string
	domestic map[string]bool

	// 외부 의존 — 테스트에서 교체.
	universe func(ctx context.Context, n int) ([]string, error)
	listed   func(ctx context.Context, exchange string) (map[string]bool, error)
	now      func() time.Time

	mu        sync.Mutex
	subs      map[arbSub]bool
	coins     []string
	streaks   map[arbKey]*arbStreak
	lastAlert map[arbKey]time.Time
	current   []gap.Opportunity
	lastSeen  map[arbKey]gap.Opportunity // 마지막으로 조건을 만족한 관측 (스캔 고루틴만 접근)
}

// NewArbitrageScanner spotExs/futExs 는 시세 WS 가 등록된(연결된) 거래소 이름이다.
// domesticEx 에 속한 현물 거래소는 KRW 마켓이라 환율을 곱해 비교한다.
func NewArbitrageScanner(
	cfg config.ArbitrageConfig,
	mkt arbMarket,
	rate arbRate,
	notifier asyncNotifier,
	spotExs, futExs []string,
	domesticEx map[string]bool,
	logger zerolog.Logger,
) *ArbitrageScanner {
	hc := &http.Client{Timeout: 10 * time.Second}
	s := &ArbitrageScanner{
		cfg:       cfg,
		mkt:       mkt,
		rate:      rate,
		notifier:  notifier,
		logger:    logger,
		spotExs:   spotExs,
		futExs:    futExs,
		domestic:  domesticEx,
		now:       time.Now,
		subs:      make(map[arbSub]bool),
		streaks:   make(map[arbKey]*arbStreak),
		lastAlert: make(map[arbKey]time.Time),
		lastSeen:  make(map[arbKey]gap.Opportunity),
	}
	s.universe = func(ctx context.Context, n int) ([]string, error) {
		return FetchBinanceTopCoins(ctx, hc, binanceFuturesTicker24hURL, n)
	}
	s.listed = func(ctx context.Context, ex string) (map[string]bool, error) {
		switch ex {
		case "upbit":
			return FetchKRWListedCoins(ctx, hc, upbitMarketAllURL)
		case "bithumb":
			return FetchKRWListedCoins(ctx, hc, bithumbMarketAllURL)
		}
		return nil, fmt.Errorf("no listing source for %s", ex)
	}
	return s
}

// Start 백그라운드 스캔 시작. ctx 취소 시 종료.
func (s *ArbitrageScanner) Start(ctx context.Context) {
	go s.run(ctx)
}

func (s *ArbitrageScanner) run(ctx context.Context) {
	scanEvery := time.Duration(maxInt(s.cfg.ScanIntervalSec, 1)) * time.Second
	refreshEvery := time.Duration(maxInt(s.cfg.UniverseRefreshMin, 1)) * time.Minute

	s.refreshUniverse(ctx)
	lastRefresh := s.now()

	t := time.NewTicker(scanEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if s.now().Sub(lastRefresh) >= refreshEvery {
			s.refreshUniverse(ctx)
			lastRefresh = s.now()
		}
		s.scan(ctx)
	}
}

// refreshUniverse 상위 코인 목록을 갱신하고 구독을 목록에 맞춘다.
func (s *ArbitrageScanner) refreshUniverse(ctx context.Context) {
	coins, err := s.universe(ctx, s.cfg.TopN)
	if err != nil {
		s.logger.Warn().Err(err).Msg("[arbitrage] 상위 코인 목록 조회 실패 — 기존 구독 유지")
		return
	}

	listedBy := make(map[string]map[string]bool)
	for _, ex := range s.spotExs {
		if !s.domestic[ex] {
			continue
		}
		l, err := s.listed(ctx, ex)
		if err != nil {
			// 상장 여부를 모르면 구독하지 않는다 (없는 마켓을 구독하면 WS 연결이 깨질 수 있음). 기존 구독은 유지.
			s.logger.Warn().Err(err).Str("exchange", ex).Msg("[arbitrage] 국내 상장 목록 조회 실패 — 이번 갱신에서 제외")
			continue
		}
		listedBy[ex] = l
	}

	want := s.desiredSubs(coins, listedBy)

	s.mu.Lock()
	// 상장 목록 조회에 실패한 국내 거래소는 기존 구독을 그대로 유지.
	for sub := range s.subs {
		if s.domestic[sub.exchange] && listedBy[sub.exchange] == nil {
			want[sub] = true
		}
	}
	var toAdd, toRemove []arbSub
	for sub := range want {
		if !s.subs[sub] {
			toAdd = append(toAdd, sub)
		}
	}
	for sub := range s.subs {
		if !want[sub] {
			toRemove = append(toRemove, sub)
		}
	}
	s.coins = coins
	s.mu.Unlock()

	added := 0
	for _, sub := range toAdd {
		if err := s.mkt.Subscribe(sub.exchange, sub.coin, sub.market); err != nil {
			s.logger.Debug().Err(err).Str("exchange", sub.exchange).Str("coin", sub.coin).Str("market", sub.market.String()).Msg("[arbitrage] 구독 실패")
			continue
		}
		s.mu.Lock()
		s.subs[sub] = true
		s.mu.Unlock()
		added++
	}
	for _, sub := range toRemove {
		_ = s.mkt.Unsubscribe(sub.exchange, sub.coin, sub.market)
		s.mu.Lock()
		delete(s.subs, sub)
		s.mu.Unlock()
	}
	s.logger.Info().Int("coins", len(coins)).Int("subscribed", added).Int("unsubscribed", len(toRemove)).Msg("[arbitrage] 감시 대상 갱신")
}

// desiredSubs 코인 × 거래소로 필요한 구독 집합. 국내 거래소는 상장된 코인만.
func (s *ArbitrageScanner) desiredSubs(coins []string, listedBy map[string]map[string]bool) map[arbSub]bool {
	want := make(map[arbSub]bool)
	for _, c := range coins {
		for _, ex := range s.spotExs {
			if s.domestic[ex] {
				if l := listedBy[ex]; l == nil || !l[c] {
					continue
				}
			}
			want[arbSub{ex, c, gap.MarketSpot}] = true
		}
		for _, ex := range s.futExs {
			want[arbSub{ex, c, gap.MarketFutures}] = true
		}
	}
	return want
}

// scan 한 번 훑어 임계값 이상 갭을 집계하고, 연속 확인 + 쿨다운을 만족하면 알린다.
func (s *ArbitrageScanner) scan(ctx context.Context) {
	s.mu.Lock()
	coins := append([]string(nil), s.coins...)
	s.mu.Unlock()
	if len(coins) == 0 {
		return
	}

	var krwRate float64
	for _, ex := range s.spotExs {
		if s.domestic[ex] {
			krwRate = s.rate.GetRate(ctx)
			break
		}
	}

	now := s.now()
	confirm := maxInt(s.cfg.ConfirmScans, 1)
	cooldown := time.Duration(s.cfg.CooldownMin) * time.Minute

	seen := make(map[arbKey]bool)
	var found []gap.Opportunity
	var toAlert []gap.Opportunity

	for _, coin := range coins {
		for _, sEx := range s.spotExs {
			sb, sa, ok := s.mkt.GetPrice(sEx, coin, gap.MarketSpot)
			if !ok {
				continue
			}
			rate := 1.0
			kimchi := s.domestic[sEx]
			if kimchi {
				if krwRate <= 0 {
					continue
				}
				rate = krwRate
			}
			for _, fEx := range s.futExs {
				fb, fa, ok := s.mkt.GetPrice(fEx, coin, gap.MarketFutures)
				if !ok {
					continue
				}
				dir, g, ok := gap.EvaluateGap(gap.Quote{Bid: sb, Ask: sa}, gap.Quote{Bid: fb, Ask: fa}, rate)
				if !ok || g < s.cfg.MinGapPct || g > suspectGapPct {
					continue
				}
				l1 := s.l1Notional(sEx, fEx, coin, dir, fb, fa)
				if s.cfg.MinNotionalUSDT > 0 && l1 < s.cfg.MinNotionalUSDT {
					continue // 호가가 얇아 실제로 잡을 수 없는 갭
				}

				key := arbKey{coin, sEx, fEx, dir}
				seen[key] = true
				st := s.streaks[key]
				if st == nil {
					st = &arbStreak{}
					s.streaks[key] = st
				}
				st.count++

				opp := gap.Opportunity{
					Coin: coin, SpotEx: sEx, FutEx: fEx, Kimchi: kimchi, Direction: dir,
					GapPct: g, SpotBid: sb, SpotAsk: sa, FutBid: fb, FutAsk: fa,
					Rate: rate, L1USDT: l1, Confirmed: st.count, At: now,
				}
				found = append(found, opp)
				s.lastSeen[key] = opp

				if st.count >= confirm && now.Sub(s.lastAlert[key]) >= cooldown {
					s.lastAlert[key] = now
					toAlert = append(toAlert, opp)
				}
			}
		}
	}

	// 이번 스캔에서 조건을 벗어난 조합은 연속 카운트를 리셋한다.
	for k := range s.streaks {
		if !seen[k] {
			delete(s.streaks, k)
		}
	}

	// 조건을 벗어났어도 마지막 관측 후 arbKeepDuration 안이면 stale 로 남겨 목록 깜빡임을 막는다.
	for k, o := range s.lastSeen {
		if seen[k] {
			continue
		}
		if now.Sub(o.At) > arbKeepDuration {
			delete(s.lastSeen, k)
			continue
		}
		o.Stale = true
		found = append(found, o)
	}

	sort.Slice(found, func(i, j int) bool { return found[i].GapPct > found[j].GapPct })
	s.mu.Lock()
	s.current = found
	s.mu.Unlock()

	for _, o := range toAlert {
		s.logger.Info().Str("coin", o.Coin).Str("spot", o.SpotEx).Str("fut", o.FutEx).Str("dir", o.Direction).Float64("gapPct", o.GapPct).Msg("[arbitrage] 갭 감지")
		if s.cfg.NotifyTelegram && s.notifier != nil {
			s.notifier.SendAsync(formatArbitrageAlert(o))
		}
	}
}

// l1Notional 최우선 호가 양쪽에서 동시에 체결 가능한 규모(USDT). 오더북이 없으면 0.
// 갭이 나는 쪽 호가끼리 본다 (spot_rich: 현물 bid + 선물 ask, futures_rich: 현물 ask + 선물 bid).
func (s *ArbitrageScanner) l1Notional(spotEx, futEx, coin, dir string, futBid, futAsk float64) float64 {
	sBids, sAsks, ok := s.mkt.GetOrderbook(spotEx, coin, gap.MarketSpot)
	if !ok {
		return 0
	}
	fBids, fAsks, ok := s.mkt.GetOrderbook(futEx, coin, gap.MarketFutures)
	if !ok {
		return 0
	}
	var spotSide, futSide [][2]float64
	var futPx float64
	if dir == gap.DirSpotRich {
		spotSide, futSide, futPx = sBids, fAsks, futAsk
	} else {
		spotSide, futSide, futPx = sAsks, fBids, futBid
	}
	if len(spotSide) == 0 || len(futSide) == 0 {
		return 0
	}
	qty := spotSide[0][1]
	if futSide[0][1] < qty {
		qty = futSide[0][1]
	}
	return qty * futPx
}

// Opportunities 현재 임계값 이상인 갭 목록 (갭 큰 순). 복사본을 반환한다.
func (s *ArbitrageScanner) Opportunities() []gap.Opportunity {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]gap.Opportunity, len(s.current))
	copy(out, s.current)
	return out
}

// formatArbitrageAlert 텔레그램 알림 본문. SendAsync 는 plain text 이므로 마크업을 쓰지 않는다.
func formatArbitrageAlert(o gap.Opportunity) string {
	var title, action string
	switch {
	case o.Direction == gap.DirSpotRich && o.Kimchi:
		title, action = "김프", "현물 매도 + 선물 매수"
	case o.Direction == gap.DirFuturesRich && o.Kimchi:
		title, action = "역프", "현물 매수 + 선물 매도"
	case o.Direction == gap.DirSpotRich:
		title, action = "현물 고평가", "현물 매도 + 선물 매수"
	default:
		title, action = "선물 고평가", "현물 매수 + 선물 매도"
	}
	spotCcy := "USDT"
	if o.Kimchi {
		spotCcy = "KRW"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[포지션매니저] 📊 현물-선물 갭 감지 (%s)\n", title)
	fmt.Fprintf(&b, "• 코인: %s\n", o.Coin)
	fmt.Fprintf(&b, "• 현물: %s / 선물: %s\n", o.SpotEx, o.FutEx)
	fmt.Fprintf(&b, "• 갭: %+.2f%% (%s)\n", o.GapPct, action)
	fmt.Fprintf(&b, "• 현물 bid/ask: %s / %s %s\n", fmtPrice(o.SpotBid), fmtPrice(o.SpotAsk), spotCcy)
	fmt.Fprintf(&b, "• 선물 bid/ask: %s / %s USDT\n", fmtPrice(o.FutBid), fmtPrice(o.FutAsk))
	if o.Kimchi {
		fmt.Fprintf(&b, "• 환율: %.1f KRW/USDT\n", o.Rate)
	}
	if o.L1USDT > 0 {
		fmt.Fprintf(&b, "• 최우선 호가 체결 가능: $%.0f", o.L1USDT)
	}
	return strings.TrimRight(b.String(), "\n")
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ---------- 외부 데이터 조회 ----------

var usdtPerpBase = regexp.MustCompile(`^([A-Z]{2,})USDT$`)

// 갭 차익 대상이 아닌 스테이블/래핑 계열.
var arbExcludedBases = map[string]bool{
	"USDC": true, "FDUSD": true, "TUSD": true, "USDP": true, "BUSD": true, "DAI": true, "USDE": true,
}

// FetchBinanceTopCoins 바이낸스 USDT 무기한 선물의 24h 거래대금(quoteVolume) 상위 n 개 base 코인.
// 알파벳만으로 된 심볼만 쓴다: 1000PEPE 같은 배수 토큰과 분기물(BTCUSDT_250627)은 현물과 단가 환산이
// 필요해 현재 WS 클라이언트(coin+"USDT" 변환)로는 맞게 구독할 수 없으므로 제외한다.
func FetchBinanceTopCoins(ctx context.Context, hc *http.Client, url string, n int) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("binance 24hr ticker: status %d", resp.StatusCode)
	}
	var rows []struct {
		Symbol      string `json:"symbol"`
		QuoteVolume string `json:"quoteVolume"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		return nil, fmt.Errorf("binance 24hr ticker decode: %w", err)
	}

	type cv struct {
		coin string
		vol  float64
	}
	var list []cv
	for _, r := range rows {
		m := usdtPerpBase.FindStringSubmatch(r.Symbol)
		if m == nil || arbExcludedBases[m[1]] {
			continue
		}
		v, err := strconv.ParseFloat(r.QuoteVolume, 64)
		if err != nil || v <= 0 {
			continue
		}
		list = append(list, cv{m[1], v})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].vol > list[j].vol })
	if n > 0 && len(list) > n {
		list = list[:n]
	}
	out := make([]string, len(list))
	for i, c := range list {
		out[i] = c.coin
	}
	return out, nil
}

// FetchKRWListedCoins 업비트/빗썸 계열 /market/all 응답에서 KRW 마켓에 상장된 base 코인 집합.
func FetchKRWListedCoins(ctx context.Context, hc *http.Client, url string) (map[string]bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("market/all: status %d", resp.StatusCode)
	}
	var rows []struct {
		Market string `json:"market"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		return nil, fmt.Errorf("market/all decode: %w", err)
	}
	out := make(map[string]bool)
	for _, r := range rows {
		if base, ok := strings.CutPrefix(r.Market, "KRW-"); ok {
			out[strings.ToUpper(base)] = true
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("market/all: no KRW markets in response")
	}
	return out, nil
}
