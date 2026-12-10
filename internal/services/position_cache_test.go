package services

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/internal/gap"

	"github.com/rs/zerolog"
)

// gatedOverseas GetAllPositions 호출마다 그 호출만 푸는 채널을 entered 로 내보내고, 풀릴 때까지 막는다.
// 돌려주는 BTC 숏 수량 = 호출 순번이라 어느 rebuild 의 결과가 캐시에 남았는지 알 수 있다.
type gatedOverseas struct {
	*fakeOverseasExchange
	calls   atomic.Int32
	entered chan chan struct{}
}

func (f *gatedOverseas) GetAllPositions(ctx context.Context) ([]*exchange.Position, error) {
	n := f.calls.Add(1)
	release := make(chan struct{})
	f.entered <- release
	<-release
	return []*exchange.Position{{Symbol: "BTCUSDT", Side: "short", Size: float64(n)}}, nil
}

// enter 다음 GetAllPositions 진입을 2초까지 기다려 그 호출의 release 채널을 돌려준다.
func (f *gatedOverseas) enter(t *testing.T) chan struct{} {
	t.Helper()
	select {
	case rel := <-f.entered:
		return rel
	case <-time.After(2 * time.Second):
		t.Fatal("rebuild did not reach GetAllPositions within 2s")
		return nil
	}
}

// noEnter 200ms 동안 새 GetAllPositions 진입이 없어야 한다.
func (f *gatedOverseas) noEnter(t *testing.T, why string) {
	t.Helper()
	select {
	case <-f.entered:
		t.Fatalf("%s: unexpected extra rebuild (GetAllPositions calls=%d)", why, f.calls.Load())
	case <-time.After(200 * time.Millisecond):
	}
}

func newGatedCache() (*PositionCache, *gatedOverseas) {
	em := NewExchangeManager(zerolog.Nop())
	f := &gatedOverseas{fakeOverseasExchange: &fakeOverseasExchange{}, entered: make(chan chan struct{}, 16)}
	em.overseasExchanges["binance"] = f
	return NewPositionCache(em, 5*time.Second, zerolog.Nop()), f
}

func goRefresh(pc *PositionCache) chan struct{} {
	done := make(chan struct{})
	go func() { pc.Refresh(context.Background()); close(done) }()
	return done
}

func within(t *testing.T, done chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not return within 2s", what)
	}
}

// cachedSize 캐시에 남은 BTC 숏 수량 (= 그 결과를 만든 GetAllPositions 순번). 없으면 0.
func cachedSize(pc *PositionCache) float64 {
	resp, _ := pc.Snapshot()
	if len(resp.Unmatched) != 1 {
		return 0
	}
	return resp.Unmatched[0].Size
}

// T2.1 (D-2b, R-C4): full rebuild 가 도는 중 오래된(초기화된) 캐시에서 Get 은 즉시 캐시를 돌려주고 rebuild 를 더 만들지 않는다. Snapshot 도 기다리지 않는다.
func TestPositionCacheGetDoesNotRebuildStaleCache(t *testing.T) {
	pc, f := newGatedCache()
	old := time.Now().Add(-time.Hour)
	pc.cached = HedgedPositionsResponse{UpdatedAt: "old"}
	pc.lastRefresh = old

	done := goRefresh(pc)
	rel := f.enter(t)

	got := make(chan HedgedPositionsResponse, 1)
	go func() { got <- pc.Get(context.Background()) }()
	select {
	case resp := <-got:
		if resp.UpdatedAt != "old" {
			t.Fatalf("Get must return the cached value, got UpdatedAt=%q", resp.UpdatedAt)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Get on an initialized stale cache must return at once without rebuilding (GetAllPositions calls=%d)", f.calls.Load())
	}
	f.noEnter(t, "Get on a stale cache")

	snap := make(chan time.Time, 1)
	go func() { _, at := pc.Snapshot(); snap <- at }()
	select {
	case at := <-snap:
		if !at.Equal(old) {
			t.Fatalf("Snapshot during a rebuild must return the committed time, got %v", at)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Snapshot must not wait on a running rebuild")
	}

	close(rel)
	within(t, done, "Refresh")
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("want exactly 1 rebuild, got %d", n)
	}
}

// T2.2 (D-2a): full rebuild 끼리 겹치지 않고, 뒤에 시작한 #2 는 #1 커밋 뒤에야 조회를 시작해 최종 캐시는 #2 의 결과다.
func TestPositionCacheFullRebuildsExclusive(t *testing.T) {
	pc, f := newGatedCache()

	done1 := goRefresh(pc)
	rel1 := f.enter(t)
	done2 := goRefresh(pc)
	f.noEnter(t, "Refresh #2 while #1 is fetching")

	close(rel1)
	within(t, done1, "Refresh #1")
	rel2 := f.enter(t)
	if s := cachedSize(pc); s != 1 {
		t.Fatalf("#2 must start fetching only after #1 committed: cache size=%v, want 1", s)
	}
	close(rel2)
	within(t, done2, "Refresh #2")
	if s := cachedSize(pc); s != 2 {
		t.Fatalf("final cache must hold the newer rebuild #2, got size %v", s)
	}
}

// T2.3 (D-2c): rebuild 가 도는 중 호출된 Refresh 는 호출 뒤에 시작한 조회가 커밋된 다음에야 돌아온다.
func TestPositionCacheRefreshWaitsForOwnFetch(t *testing.T) {
	pc, f := newGatedCache()

	done1 := goRefresh(pc)
	rel1 := f.enter(t)
	done2 := goRefresh(pc)

	close(rel1)
	within(t, done1, "running rebuild")
	select {
	case <-done2:
		t.Fatal("forced Refresh returned without a fetch started after the call")
	case rel2 := <-f.entered:
		select {
		case <-done2:
			t.Fatal("forced Refresh returned before its own fetch finished")
		default:
		}
		close(rel2)
	case <-time.After(2 * time.Second):
		t.Fatal("forced Refresh neither fetched nor returned within 2s")
	}
	within(t, done2, "forced Refresh")
	if s := cachedSize(pc); s != 2 {
		t.Fatalf("forced Refresh must leave its own fetch in the cache, got size %v", s)
	}
}

// T2.4 (D-2b 예외): 한 번도 갱신 안 된 캐시에서 시작 rebuild 가 도는 중 동시에 부른 Get 3개는 그 결과를 받고, rebuild 는 1번뿐이다.
func TestPositionCacheFirstGetWaitsForStartupRebuild(t *testing.T) {
	pc, f := newGatedCache()

	done := goRefresh(pc)
	rel := f.enter(t)

	got := make(chan HedgedPositionsResponse, 3)
	for i := 0; i < 3; i++ {
		go func() { got <- pc.Get(context.Background()) }()
	}
	f.noEnter(t, "first Gets during the startup rebuild")

	close(rel)
	within(t, done, "startup Refresh")
	for i := 0; i < 3; i++ {
		select {
		case resp := <-got:
			if len(resp.Unmatched) != 1 || resp.Unmatched[0].Size != 1 {
				t.Fatalf("first Get must return the startup rebuild's data, got %+v", resp)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("first Get #%d did not return within 2s after the startup rebuild", i+1)
		}
	}
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("want exactly 1 rebuild in total, got %d", n)
	}
}

// stubOverseas fakeOverseasExchange 에 조회 호출 수(잔고+포지션)와 포지션 실패 주입을 더한다. 필드는 rebuild 가 돌지 않을 때만 바꾼다.
type stubOverseas struct {
	*fakeOverseasExchange
	calls  atomic.Int32
	posErr error
}

func (f *stubOverseas) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	f.calls.Add(1)
	return f.fakeOverseasExchange.GetAllBalances(ctx)
}

func (f *stubOverseas) GetAllPositions(ctx context.Context) ([]*exchange.Position, error) {
	f.calls.Add(1)
	if f.posErr != nil {
		return nil, f.posErr
	}
	return f.fakeOverseasExchange.GetAllPositions(ctx)
}

// countedDomestic fakeDomesticExchange 에 GetAllBalances 호출 수를 더한다.
type countedDomestic struct {
	*fakeDomesticExchange
	calls atomic.Int32
}

func (f *countedDomestic) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	f.calls.Add(1)
	return f.fakeDomesticExchange.GetAllBalances(ctx)
}

// newStubCache binance·bybit(해외 stub)와 upbit(국내, BTC 1 보유) 로 캐시를 만든다.
func newStubCache() (*PositionCache, *stubOverseas, *stubOverseas, *countedDomestic) {
	em := NewExchangeManager(zerolog.Nop())
	a := &stubOverseas{fakeOverseasExchange: &fakeOverseasExchange{}}
	b := &stubOverseas{fakeOverseasExchange: &fakeOverseasExchange{}}
	up := &countedDomestic{fakeDomesticExchange: &fakeDomesticExchange{balance: &exchange.Balance{Currency: "BTC", Free: 1, Total: 1}}}
	em.overseasExchanges["binance"], em.overseasExchanges["bybit"], em.domesticExchanges["upbit"] = a, b, up
	return NewPositionCache(em, 5*time.Second, zerolog.Nop()), a, b, up
}

// newGatedPairCache binance=gatedOverseas(BTC 숏 = 호출 순번), bybit=stubOverseas(ETH 숏 1). 첫 full rebuild(binance 1) 커밋까지 마친다.
func newGatedPairCache(t *testing.T) (*PositionCache, *gatedOverseas, *stubOverseas) {
	t.Helper()
	pc, a := newGatedCache()
	b := &stubOverseas{fakeOverseasExchange: &fakeOverseasExchange{position: &exchange.Position{Symbol: "ETHUSDT", Side: "short", Size: 1}}}
	pc.exchangeMgr.overseasExchanges["bybit"] = b
	done := goRefresh(pc)
	close(a.enter(t))
	within(t, done, "initial Refresh")
	return pc, a, b
}

func goRebuild(pc *PositionCache, ex string) chan struct{} {
	done := make(chan struct{})
	go func() { pc.rebuild(context.Background(), false, ex); close(done) }()
	return done
}

// legSize 캐시 Unmatched 에서 ex 거래소 선물 다리의 수량. 없으면 0.
func legSize(pc *PositionCache, ex string) float64 {
	resp, _ := pc.Snapshot()
	for _, l := range resp.Unmatched {
		if l.Exchange == ex && l.MarketType == "futures" {
			return l.Size
		}
	}
	return 0
}

// T1.1 (D-1b, D-1c): binance 거래소별 rebuild 는 binance 만 조회하고, 새 binance 현물을 bybit 의 옛 숏과 다시 매칭한다. 데이터가 같으면 결과도 full 과 같다.
func TestPositionCacheExchangeRebuildFetchesOnlyThatExchange(t *testing.T) {
	pc, a, b, up := newStubCache()
	a.spotBalances = map[string]*exchange.Balance{"BTC": {Currency: "BTC", Free: 2, Total: 2}}
	b.position = &exchange.Position{Symbol: "BTCUSDT", Side: "short", Size: 5}
	ctx := context.Background()
	pc.Refresh(ctx)
	full, _ := pc.Snapshot()

	pc.rebuild(ctx, false, "binance")
	same, _ := pc.Snapshot()
	if !reflect.DeepEqual(same.Pairs, full.Pairs) || !reflect.DeepEqual(same.Unmatched, full.Unmatched) {
		t.Fatalf("unchanged data must re-match to the full result:\nfull=%+v\ngot=%+v", full, same)
	}

	a.spotBalances = map[string]*exchange.Balance{"BTC": {Currency: "BTC", Free: 3, Total: 3}}
	pc.rebuild(ctx, false, "binance")
	if na, nb, nu := a.calls.Load(), b.calls.Load(), up.calls.Load(); na != 6 || nb != 2 || nu != 1 {
		t.Fatalf("exchange rebuilds must read only binance: calls binance=%d (want 6) bybit=%d (want 2) upbit=%d (want 1)", na, nb, nu)
	}
	resp, _ := pc.Snapshot()
	if len(resp.Pairs) != 2 || resp.Pairs[0].PairID != "binance_bybit_BTC" || resp.Pairs[0].MatchedSize != 3 ||
		resp.Pairs[1].PairID != "upbit_bybit_BTC" || resp.Pairs[1].MatchedSize != 1 || legSize(pc, "bybit") != 1 {
		t.Fatalf("new binance spot 3 must re-match against bybit's short 5: %+v", resp)
	}
}

// T1.2 (D-1d): 거래소별 커밋은 Snapshot 시각도 UpdatedAt 도 앞당기지 않는다.
func TestPositionCacheExchangeRebuildKeepsFreshness(t *testing.T) {
	pc, a, b, _ := newStubCache()
	b.position = &exchange.Position{Symbol: "BTCUSDT", Side: "short", Size: 5}
	ctx := context.Background()
	pc.Refresh(ctx)
	pc.mu.Lock()
	pc.cached.UpdatedAt = "full" // RFC3339 초 단위라 같은 초 안의 갱신과 구별되게
	pc.mu.Unlock()
	_, fullAt := pc.Snapshot()

	a.spotBalances = map[string]*exchange.Balance{"BTC": {Currency: "BTC", Free: 2, Total: 2}}
	pc.rebuild(ctx, false, "binance")
	resp, at := pc.Snapshot()
	if len(resp.Pairs) != 2 {
		t.Fatalf("exchange rebuild must publish the new binance pair: %+v", resp)
	}
	if !at.Equal(fullAt) || resp.UpdatedAt != "full" {
		t.Fatalf("exchange commit must keep the full rebuild's freshness: at=%v want %v, UpdatedAt=%q want \"full\"", at, fullAt, resp.UpdatedAt)
	}
}

// T1.3 (D-1e): 거래소별 rebuild 는 그 거래소의 실패만 바꾸고 다른 거래소 실패는 그대로 둔다.
func TestPositionCacheExchangeRebuildReplacesOnlyItsFailures(t *testing.T) {
	pc, a, b, _ := newStubCache()
	a.position = &exchange.Position{Symbol: "ETHUSDT", Side: "short", Size: 1}
	a.posErr, b.posErr = errors.New("binance down"), errors.New("bybit down")
	failed := func() string {
		resp, _ := pc.Snapshot()
		var s []string
		for _, f := range resp.FailedExchanges {
			s = append(s, f.Exchange+"/"+f.Scope)
		}
		sort.Strings(s)
		return strings.Join(s, ",")
	}
	ctx := context.Background()
	pc.Refresh(ctx)
	if got := failed(); got != "binance/futures,bybit/futures" {
		t.Fatalf("full rebuild failures = %q", got)
	}

	a.posErr = nil
	pc.rebuild(ctx, false, "binance")
	if got, s := failed(), legSize(pc, "binance"); got != "bybit/futures" || s != 1 {
		t.Fatalf("binance recovered: failures=%q (want bybit/futures), binance short=%v (want 1)", got, s)
	}

	a.posErr = errors.New("binance down again")
	pc.rebuild(ctx, false, "binance")
	if got, s := failed(), legSize(pc, "binance"); got != "binance/futures,bybit/futures" || s != 0 {
		t.Fatalf("binance failed again: failures=%q, binance short=%v (want absent)", got, s)
	}
}

// T1.4 (D-1g): 500ms debounce 는 거래소별 — 같은 거래소 반복은 1회, 다른 거래소 이벤트는 삼키지 않는다.
func TestPositionCacheTriggerDebouncePerExchange(t *testing.T) {
	em := NewExchangeManager(zerolog.Nop())
	a := &gatedOverseas{fakeOverseasExchange: &fakeOverseasExchange{}, entered: make(chan chan struct{}, 16)}
	b := &gatedOverseas{fakeOverseasExchange: &fakeOverseasExchange{}, entered: make(chan chan struct{}, 16)}
	em.overseasExchanges["binance"], em.overseasExchanges["bybit"] = a, b
	pc := NewPositionCache(em, 5*time.Second, zerolog.Nop())
	pc.lastRefresh = time.Now() // 첫 full rebuild 커밋 뒤 (D-1f)

	ctx := context.Background()
	pc.TriggerRefresh(ctx, "binance")
	pc.TriggerRefresh(ctx, "binance")
	pc.TriggerRefresh(ctx, "bybit")
	relA, relB := a.enter(t), b.enter(t)
	a.noEnter(t, "repeat binance event within 500ms")
	b.noEnter(t, "single bybit event")
	close(relA)
	close(relB)
}

// T1.5 (D-1c): 범위가 달라도 거래소마다 조회를 더 늦게 시작한 결과가 남는다 (커밋 순서가 아니라).
func TestPositionCacheLaterFetchStartWinsAcrossScopes(t *testing.T) {
	t.Run("exchange fetch started before a full rebuild commits after it", func(t *testing.T) {
		pc, a, _ := newGatedPairCache(t)
		doneP := goRebuild(pc, "binance")
		relP := a.enter(t) // binance 2: 거래소별 조회
		doneF := goRefresh(pc)
		close(a.enter(t)) // binance 3: 뒤에 시작한 full
		within(t, doneF, "full Refresh")
		close(relP)
		within(t, doneP, "exchange rebuild")
		if s := legSize(pc, "binance"); s != 3 {
			t.Fatalf("older exchange fetch must not overwrite the newer full rebuild: binance short=%v, want 3", s)
		}
	})
	t.Run("exchange fetch started after a full rebuild commits before it", func(t *testing.T) {
		pc, a, b := newGatedPairCache(t)
		b.position = &exchange.Position{Symbol: "ETHUSDT", Side: "short", Size: 7}
		doneF := goRefresh(pc)
		relF := a.enter(t) // binance 2: full 조회
		doneP := goRebuild(pc, "binance")
		close(a.enter(t)) // binance 3: 뒤에 시작한 거래소별
		within(t, doneP, "exchange rebuild while a full rebuild is fetching")
		if s := legSize(pc, "binance"); s != 3 {
			t.Fatalf("exchange rebuild must publish without waiting for the full rebuild: binance short=%v, want 3", s)
		}
		close(relF)
		within(t, doneF, "full Refresh")
		if sa, sb := legSize(pc, "binance"), legSize(pc, "bybit"); sa != 3 || sb != 7 {
			t.Fatalf("full commit must keep the newer binance data and update bybit: binance=%v (want 3) bybit=%v (want 7)", sa, sb)
		}
	})
}

// T1.6 (D-1g): 거래소별 조회가 막혀 있어도 full Refresh 는 조회·커밋하고 돌아온다.
func TestPositionCacheFullRebuildNotBlockedByExchangeRebuild(t *testing.T) {
	pc, a, _ := newGatedPairCache(t)
	doneP := goRebuild(pc, "binance")
	relP := a.enter(t)
	doneF := goRefresh(pc)
	close(a.enter(t))
	within(t, doneF, "full Refresh while an exchange rebuild is blocked")
	select {
	case <-doneP:
		t.Fatal("blocked exchange rebuild returned before its fetch was released")
	default:
	}
	close(relP)
	within(t, doneP, "exchange rebuild")
}

// 업비트만 MEME2 로 상장 (해외 선물은 MEME, 같은 토큰) — 공통 코드로 짝짓되
// 현물 다리·PairID·Coin 은 업비트 코드 그대로 (청산 현물 주문 KRW-MEME2), 선물 쪽은 공통 코드로 되돌린다.
// UP2·MET2·AMP2 는 별칭 아님 — UP2·AMP2 는 Gate UP·AMP 선물과 다른 토큰이라 짝지으면 가짜 헷지가 된다.
func TestMatchPairsUpbitCoinAlias(t *testing.T) {
	short := func(ex, sym string, size float64) futuresPos {
		return futuresPos{exchange: ex, coin: extractCoin(sym), position: &exchange.Position{Symbol: sym, Side: "short", Size: size}}
	}
	for _, tc := range []struct {
		name          string
		spot          spotHolding
		fut           futuresPos
		wantPair      string   // "" = 짝 없음
		wantUnmatched []string // "exchange/symbol"
	}{
		{"upbit MEME2 + binance MEME (현물 초과분은 MEME2 미매칭)", spotHolding{exchange: "upbit", coin: "MEME2", total: 1500, isDomestic: true},
			short("binance", "MEMEUSDT", 1000), "upbit_binance_MEME2", []string{"upbit/MEME2"}},
		{"upbit UP2 는 gate UP 과 짝짓지 않음", spotHolding{exchange: "upbit", coin: "UP2", total: 100, isDomestic: true},
			short("gate", "UP_USDT", 100), "", []string{"gate/UP_USDT", "upbit/UP2"}},
		{"upbit MET2 는 okx MET 와 짝짓지 않음", spotHolding{exchange: "upbit", coin: "MET2", total: 100, isDomestic: true},
			short("okx", "MET-USDT-SWAP", 100), "", []string{"okx/MET-USDT-SWAP", "upbit/MET2"}},
		{"upbit AMP2 는 gate AMP 와 짝짓지 않음", spotHolding{exchange: "upbit", coin: "AMP2", total: 100, isDomestic: true},
			short("gate", "AMP_USDT", 100), "", []string{"gate/AMP_USDT", "upbit/AMP2"}},
		{"bithumb MEME2 는 별칭 아님", spotHolding{exchange: "bithumb", coin: "MEME2", total: 100, isDomestic: true},
			short("binance", "MEMEUSDT", 100), "", []string{"binance/MEMEUSDT", "bithumb/MEME2"}},
		{"binance 현물 MEME2 는 별칭 아님", spotHolding{exchange: "binance", coin: "MEME2", total: 100},
			short("binance", "MEMEUSDT", 100), "", []string{"binance/MEME2", "binance/MEMEUSDT"}},
		{"upbit 일반 MEME 는 그대로 짝", spotHolding{exchange: "upbit", coin: "MEME", total: 100, isDomestic: true},
			short("binance", "MEMEUSDT", 100), "upbit_binance_MEME", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := NewPositionCache(nil, 0, zerolog.Nop()).matchPairs([]spotHolding{tc.spot}, []futuresPos{tc.fut})
			var unmatched []string
			for _, leg := range result.Unmatched {
				unmatched = append(unmatched, leg.Exchange+"/"+leg.Symbol)
			}
			if !reflect.DeepEqual(unmatched, tc.wantUnmatched) {
				t.Fatalf("unmatched %v, want %v", unmatched, tc.wantUnmatched)
			}
			if tc.wantPair == "" {
				if len(result.Pairs) != 0 {
					t.Fatalf("expected no pair: %+v", result.Pairs)
				}
				return
			}
			if len(result.Pairs) != 1 {
				t.Fatalf("expected one pair %s: %+v", tc.wantPair, result)
			}
			p := result.Pairs[0]
			if p.PairID != tc.wantPair || p.PairType != "spot_futures" || p.Coin != tc.spot.coin ||
				p.SpotLeg.Symbol != tc.spot.coin || p.FuturesLeg.Symbol != tc.fut.position.Symbol {
				t.Fatalf("pair %s coin=%s spot=%s futures=%s, want %s coin/spot=%s futures=%s",
					p.PairID, p.Coin, p.SpotLeg.Symbol, p.FuturesLeg.Symbol, tc.wantPair, tc.spot.coin, tc.fut.position.Symbol)
			}
			// 청산 경로: PairID 코인 → 공통 코드 → 선물 base 가 보유 계약과 같아야 한다
			if base, _ := exchange.ResolveFuturesMapping(tc.fut.exchange, exchange.ResolveCommonCoin(tc.spot.exchange, p.Coin)); base != tc.fut.coin {
				t.Fatalf("close path futures base %s, want %s", base, tc.fut.coin)
			}
		})
	}

	// 청산 알림 안전망: 업비트 MEME2 짝을 이 앱이 청산 중이면 바이낸스 MEMEUSDT 급감은 제 청산이다
	cs := NewCloseService(nil, zerolog.Nop())
	release, err := cs.acquireInFlight("upbit_binance_MEME2", "manual_close")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if !cs.ClosingFutures("binance", "MEMEUSDT") || cs.ClosingFutures("bybit", "MEMEUSDT") {
		t.Fatalf("ClosingFutures upbit_binance_MEME2: want binance MEMEUSDT true, bybit false")
	}
}

// Gensyn: 업비트·빗썸·OKX·Bitget·KuCoin·MEXC 는 AI, 바이낸스·Gate 현물과 바이낸스·Gate·바이빗 선물은 AIGENSYN, OKX 선물은 AI.
// 바이낸스·Gate 현물 AI(Sleepless)와 Gate 선물 AI_USDT 는 다른 토큰이라 Gensyn 과 짝짓지 않는다.
func TestMatchPairsGensyn(t *testing.T) {
	fut := func(ex, sym, side string) futuresPos {
		return futuresPos{exchange: ex, coin: extractCoin(sym), position: &exchange.Position{Symbol: sym, Side: side, Size: 100}}
	}
	spot := func(ex, coin string) spotHolding {
		return spotHolding{exchange: ex, coin: coin, total: 100, isDomestic: ex == "upbit" || ex == "bithumb"}
	}
	gensynFutures := []futuresPos{fut("binance", "AIGENSYNUSDT", "short"), fut("gate", "AIGENSYN_USDT", "short"),
		fut("bybit", "AIGENSYNUSDT", "short"), fut("okx", "AI-USDT-SWAP", "short")}
	type tc struct {
		name     string
		spots    []spotHolding // nil = 선선
		futures  []futuresPos
		wantPair string // "" = 짝 없음
	}
	cases := []tc{
		{"binance AIGENSYN + binance AIGENSYN", []spotHolding{spot("binance", "AIGENSYN")}, gensynFutures[:1], "binance_binance_AIGENSYN"},
		{"gate AIGENSYN + gate AIGENSYN", []spotHolding{spot("gate", "AIGENSYN")}, gensynFutures[1:2], "gate_gate_AIGENSYN"},
		{"upbit AI + binance AIGENSYN", []spotHolding{spot("upbit", "AI")}, gensynFutures[:1], "upbit_binance_AI"},
		{"upbit AI + gate AIGENSYN", []spotHolding{spot("upbit", "AI")}, gensynFutures[1:2], "upbit_gate_AI"},
		{"upbit AI + bybit AIGENSYN", []spotHolding{spot("upbit", "AI")}, gensynFutures[2:3], "upbit_bybit_AI"},
		{"bithumb AI + okx AI", []spotHolding{spot("bithumb", "AI")}, gensynFutures[3:], "bithumb_okx_AI"},
		{"okx AI + bybit AIGENSYN", []spotHolding{spot("okx", "AI")}, gensynFutures[2:3], "okx_bybit_AI"},
		{"bitget AI + gate AIGENSYN", []spotHolding{spot("bitget", "AI")}, gensynFutures[1:2], "bitget_gate_AI"},
		{"kucoin AI + binance AIGENSYN", []spotHolding{spot("kucoin", "AI")}, gensynFutures[:1], "kucoin_binance_AI"},
		{"mexc AI + okx AI", []spotHolding{spot("mexc", "AI")}, gensynFutures[3:], "mexc_okx_AI"},
		{"binance AIGENSYN + okx AI", []spotHolding{spot("binance", "AIGENSYN")}, gensynFutures[3:], "binance_okx_AIGENSYN"},
		{"gate AIGENSYN + okx AI", []spotHolding{spot("gate", "AIGENSYN")}, gensynFutures[3:], "gate_okx_AIGENSYN"},
		{"upbit AI 는 gate AI_USDT(다른 토큰)와 짝짓지 않음", []spotHolding{spot("upbit", "AI")}, []futuresPos{fut("gate", "AI_USDT", "short")}, ""},
		{"gate AI_USDT 롱은 바이낸스 AIGENSYN 숏과 선선 짝짓지 않음", nil, []futuresPos{fut("gate", "AI_USDT", "long"), gensynFutures[0]}, ""},
		{"바이낸스 AIGENSYN 롱 + OKX AI 숏은 선선 짝", nil, []futuresPos{fut("binance", "AIGENSYNUSDT", "long"), gensynFutures[3]}, "binance_okx_AI_ff"},
	}
	for _, sleepless := range []string{"binance", "gate"} {
		for _, f := range gensynFutures {
			cases = append(cases, tc{sleepless + " 현물 AI(Sleepless) 는 " + f.exchange + " " + f.position.Symbol + " 와 짝짓지 않음",
				[]spotHolding{spot(sleepless, "AI")}, []futuresPos{f}, ""})
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			result := NewPositionCache(nil, 0, zerolog.Nop()).matchPairs(c.spots, c.futures)
			if c.wantPair == "" {
				if len(result.Pairs) != 0 {
					t.Fatalf("expected no pair: %+v", result.Pairs)
				}
				return
			}
			if len(result.Pairs) != 1 || result.Pairs[0].PairID != c.wantPair {
				t.Fatalf("expected one pair %s: %+v", c.wantPair, result)
			}
			p := result.Pairs[0]
			if c.spots == nil {
				// 선선 청산은 롱 거래소 기준으로 공통 코드를 선물 base 로 바꾼다
				if base, _ := exchange.ResolveFuturesMapping(p.LongLeg.Exchange, p.Coin); base != extractCoin(p.LongLeg.Symbol) {
					t.Fatalf("ff close path long base %s, want %s", base, extractCoin(p.LongLeg.Symbol))
				}
				return
			}
			// 청산 경로: PairID 코인 → 공통 코드 → 선물 base 가 보유 계약과 같아야 한다
			if base, factor := exchange.ResolveFuturesMapping(p.FuturesLeg.Exchange, exchange.ResolveCommonCoin(p.SpotLeg.Exchange, p.Coin)); base != extractCoin(p.FuturesLeg.Symbol) || factor != 1 {
				t.Fatalf("close path futures (%s, %v), want (%s, 1)", base, factor, extractCoin(p.FuturesLeg.Symbol))
			}
		})
	}

	// 청산 알림 안전망: 바이낸스 현물 AIGENSYN 짝을 청산 중이면 바이낸스 AIGENSYNUSDT 급감은 제 청산
	cs := NewCloseService(nil, zerolog.Nop())
	release, err := cs.acquireInFlight("binance_binance_AIGENSYN", "manual_close")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if !cs.ClosingFutures("binance", "AIGENSYNUSDT") || cs.ClosingFutures("gate", "AI_USDT") {
		t.Fatalf("ClosingFutures binance_binance_AIGENSYN: want binance AIGENSYNUSDT true, gate AI_USDT false")
	}
	// 업비트 AI ↔ Gate AIGENSYN 청산 중에도 같은 Gate 의 다른 토큰 AI_USDT 급감 경보는 묻지 않는다
	release2, err := cs.acquireInFlight("upbit_gate_AI", "manual_close")
	if err != nil {
		t.Fatal(err)
	}
	defer release2()
	if !cs.ClosingFutures("gate", "AIGENSYN_USDT") || cs.ClosingFutures("gate", "AI_USDT") {
		t.Fatalf("ClosingFutures upbit_gate_AI: want gate AIGENSYN_USDT true, gate AI_USDT false")
	}
}

// recordingWS 구독한 오더북 키를 "거래소/심볼/시장" 으로 기록하는 공개 WS 가짜 (연결·수신 없음)
type recordingWS struct {
	name string
	subs *[]string
}

func (r recordingWS) Name() string                                                        { return r.name }
func (recordingWS) Connect(context.Context) error                                         { return nil }
func (recordingWS) Disconnect() error                                                     { return nil }
func (recordingWS) SubscribeTicker(string, gap.MarketType) error                          { return nil }
func (recordingWS) UnsubscribeTicker(string, gap.MarketType) error                        { return nil }
func (recordingWS) UnsubscribeOrderbook(string, gap.MarketType) error                     { return nil }
func (recordingWS) IsConnected() bool                                                     { return true }
func (recordingWS) SetOnTicker(func(string, gap.MarketType, float64, float64, time.Time)) {}
func (recordingWS) SetOnOrderbook(func(string, gap.MarketType, [][2]float64, [][2]float64, time.Time)) {
}
func (r recordingWS) SubscribeOrderbook(symbol string, mt gap.MarketType) error {
	*r.subs = append(*r.subs, r.name+"/"+symbol+"/"+mt.String())
	return nil
}

// 이름만 바뀐 계약(factor 1)은 WS 구독도 분할 청산 갭 게이트도 실제 선물 base 로 — Gensyn 짝이 Gate AI_USDT·바이낸스 AIUSDT 호가를 보지 않는다.
// 1000x 는 갭 계산이 배율 보정 없이 가격을 비교하므로 지금처럼 공통 코드 그대로. 같은 짝의 구독 키와 게이트 조회 키는 같아야 한다.
func TestGapFuturesKeySubscribeMatchesGate(t *testing.T) {
	newWS := func(subs *[]string, names ...string) (*gap.Manager, *gap.OrderbookCache) {
		obs := gap.NewOrderbookCache()
		m := gap.NewManager(gap.NewPriceCache(), obs, zerolog.Nop())
		for _, ex := range names {
			m.RegisterClient(recordingWS{ex, subs})
		}
		return m, obs
	}
	for _, c := range []struct {
		spotCoin, futEx, futSym, want string
		spotTotal                     float64
	}{
		{"AI", "gate", "AIGENSYN_USDT", "AIGENSYN", 100},
		{"AI", "binance", "AIGENSYNUSDT", "AIGENSYN", 100},
		{"SHIB", "binance", "1000SHIBUSDT", "SHIB", 100_000},
	} {
		t.Run(c.futEx+"_"+c.futSym, func(t *testing.T) {
			var subs []string
			m, obs := newWS(&subs, "okx", c.futEx)
			em := NewExchangeManager(zerolog.Nop())
			em.overseasExchanges["okx"] = &fakeOverseasExchange{spotBalances: map[string]*exchange.Balance{c.spotCoin: {Currency: c.spotCoin, Free: c.spotTotal, Total: c.spotTotal}}}
			em.overseasExchanges[c.futEx] = &fakeOverseasExchange{position: &exchange.Position{Symbol: c.futSym, Side: "short", Size: 100}}
			pc := NewPositionCache(em, 5*time.Second, zerolog.Nop())
			pc.SetWSManager(m)
			pc.Refresh(context.Background())
			pairID := "okx_" + c.futEx + "_" + c.spotCoin
			if resp, _ := pc.Snapshot(); len(resp.Pairs) != 1 || resp.Pairs[0].PairID != pairID {
				t.Fatalf("want one pair %s: %+v", pairID, resp)
			}
			if want := []string{"okx/" + c.spotCoin + "/spot", c.futEx + "/" + c.want + "/futures"}; !slices.Equal(subs, want) {
				t.Fatalf("WS subscriptions %q, want %q", subs, want)
			}

			// 갭 게이트: 현물 호가만 있으면 선물 호가 조회 키가 실패 메시지에 찍힌다
			obs.Set("okx", c.spotCoin, gap.MarketSpot, [][2]float64{{1, 1}}, [][2]float64{{1.01, 1}}, time.Now())
			cs := NewCloseService(em, zerolog.Nop())
			cs.SetGapCalculator(gap.NewGapCalculator(m, nil))
			tm := NewTaskManager(zerolog.Nop())
			cs.SetTaskManager(tm)
			if _, err := cs.GradualCloseHedgedPair(context.Background(), pairID, 1, false, 0.5); err != nil {
				t.Fatal(err)
			}
			var msg string
			for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && !strings.Contains(msg, "fut orderbook"); time.Sleep(10 * time.Millisecond) {
				if tasks := tm.GetAll(); len(tasks) == 1 {
					msg = tasks[0].Message
					if strings.Contains(msg, "fut orderbook") {
						_ = tm.Cancel(tasks[0].ID)
					}
				}
			}
			for deadline := time.Now().Add(2 * time.Second); cs.IsInFlight(pairID) && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
			}
			if want := "fut orderbook unavailable or delayed: " + c.futEx + "/" + c.want; !strings.Contains(msg, want) {
				t.Fatalf("gap gate message %q, want %q (same key as the WS subscription)", msg, want)
			}
		})
	}

	// 선선 짝: 각 다리는 자기 거래소의 실제 선물 base 로 구독
	var subs []string
	m, _ := newWS(&subs, "binance", "okx")
	em := NewExchangeManager(zerolog.Nop())
	em.overseasExchanges["binance"] = &fakeOverseasExchange{position: &exchange.Position{Symbol: "AIGENSYNUSDT", Side: "long", Size: 100}}
	em.overseasExchanges["okx"] = &fakeOverseasExchange{position: &exchange.Position{Symbol: "AI-USDT-SWAP", Side: "short", Size: 100}}
	pc := NewPositionCache(em, 5*time.Second, zerolog.Nop())
	pc.SetWSManager(m)
	pc.Refresh(context.Background())
	if want := []string{"binance/AIGENSYN/futures", "okx/AI/futures"}; !slices.Equal(subs, want) {
		t.Fatalf("ff WS subscriptions %q, want %q", subs, want)
	}
}

// fundingRecorder 펀딩비 조회 코인을 기록하는 해외 거래소 가짜
type fundingRecorder struct {
	*fakeOverseasExchange
	coin string
}

func (f *fundingRecorder) GetFundingRate(ctx context.Context, symbol string) (float64, error) {
	f.coin = symbol
	return 0.01, nil
}

// 선선 Gensyn 짝 (롱 = 바이낸스·Gate AIGENSYN, 숏 = OKX AI): 롱 거래소는 현물 거래소가 아니므로 현물 별칭(바이낸스·Gate AI→SLEEPLESSAI)을
// 타면 안 된다 — 청산 중 두 다리 모두 ClosingFutures, 펀딩비 규칙은 공통 코드 AI 로 조회.
func TestGensynFuturesPairCommonCoin(t *testing.T) {
	for _, c := range []struct{ longEx, longSym string }{{"binance", "AIGENSYNUSDT"}, {"gate", "AIGENSYN_USDT"}} {
		t.Run(c.longEx, func(t *testing.T) {
			result := NewPositionCache(nil, 0, zerolog.Nop()).matchPairs(nil, []futuresPos{
				{exchange: c.longEx, coin: extractCoin(c.longSym), position: &exchange.Position{Symbol: c.longSym, Side: "long", Size: 100}},
				{exchange: "okx", coin: "AI", position: &exchange.Position{Symbol: "AI-USDT-SWAP", Side: "short", Size: 100}},
			})
			if len(result.Pairs) != 1 || result.Pairs[0].PairID != c.longEx+"_okx_AI_ff" {
				t.Fatalf("want one pair %s_okx_AI_ff: %+v", c.longEx, result)
			}
			pair := result.Pairs[0]

			cs := NewCloseService(nil, zerolog.Nop())
			release, err := cs.acquireInFlight(pair.PairID, "gradual_close")
			if err != nil {
				t.Fatal(err)
			}
			if !cs.ClosingFutures(c.longEx, c.longSym) || !cs.ClosingFutures("okx", "AI-USDT-SWAP") {
				t.Errorf("ClosingFutures %s: want true for %s %s and okx AI-USDT-SWAP", pair.PairID, c.longEx, c.longSym)
			}
			release()

			em := NewExchangeManager(zerolog.Nop())
			okx := &fundingRecorder{fakeOverseasExchange: &fakeOverseasExchange{}}
			em.overseasExchanges["okx"] = okx
			re := &RuleEngine{exchangeMgr: em, logger: zerolog.Nop()}
			if _, ok := re.computeValue("funding_rate", pair); !ok || okx.coin != "AI" {
				t.Errorf("funding_rate %s: ok=%v coin=%q, want okx AI", pair.PairID, ok, okx.coin)
			}
		})
	}

	// 현선 짝은 그대로 현물 별칭을 탄다 (업비트 MEME2 → MEME)
	result := NewPositionCache(nil, 0, zerolog.Nop()).matchPairs(
		[]spotHolding{{exchange: "upbit", coin: "MEME2", total: 100, isDomestic: true}},
		[]futuresPos{{exchange: "okx", coin: "MEME", position: &exchange.Position{Symbol: "MEME-USDT-SWAP", Side: "short", Size: 100}}})
	em := NewExchangeManager(zerolog.Nop())
	okx := &fundingRecorder{fakeOverseasExchange: &fakeOverseasExchange{}}
	em.overseasExchanges["okx"] = okx
	re := &RuleEngine{exchangeMgr: em, logger: zerolog.Nop()}
	if len(result.Pairs) != 1 {
		t.Fatalf("want one upbit_okx_MEME2 pair: %+v", result)
	}
	if _, ok := re.computeValue("funding_rate", result.Pairs[0]); !ok || okx.coin != "MEME" {
		t.Errorf("funding_rate upbit_okx_MEME2: ok=%v coin=%q, want MEME", ok, okx.coin)
	}
}
