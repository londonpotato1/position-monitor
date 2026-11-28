package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/londonpotato1/position-monitor/internal/exchange"

	"github.com/rs/zerolog"
)

// priceDomestic 코인별 GetTicker 만 있는 국내 거래소 (빗썸·기존 경로). 그 밖의 메서드는 쓰지 않는다.
type priceDomestic struct {
	exchange.DomesticExchange
	balances    map[string]float64
	prices      map[string]float64 // USDT 포함, 없는 코인은 조회 실패
	tickerCalls int                // USDT 환율 조회 제외
}

func (f *priceDomestic) IsConnected() bool { return true }
func (f *priceDomestic) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	out := make(map[string]*exchange.Balance)
	for c, v := range f.balances {
		out[c] = &exchange.Balance{Currency: c, Total: v}
	}
	return out, nil
}
func (f *priceDomestic) GetTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	if symbol != "USDT" {
		f.tickerCalls++
	}
	p, ok := f.prices[symbol]
	if !ok {
		return nil, fmt.Errorf("티커 없음: %s", symbol)
	}
	return &exchange.Ticker{Symbol: symbol, Price: p}, nil
}

// batchDomestic 일괄 가격 조회가 있는 국내 거래소 (업비트).
type batchDomestic struct {
	*priceDomestic
	batch      map[string]float64
	batchErr   error
	batchCalls int
}

func (f *batchDomestic) GetKRWPrices(ctx context.Context) (map[string]float64, error) {
	f.batchCalls++
	return f.batch, f.batchErr
}

func newSummaryService(doms map[string]exchange.DomesticExchange) (*PortfolioService, *bytes.Buffer) {
	em := NewExchangeManager(zerolog.Nop())
	for n, d := range doms {
		em.domesticExchanges[n] = d
	}
	var buf bytes.Buffer
	return &PortfolioService{exchangeMgr: em, logger: zerolog.New(&buf)}, &buf
}

func spotOf(t *testing.T, s *PortfolioSummary, name string) float64 {
	t.Helper()
	for _, es := range s.Exchanges {
		if es.Exchange == name {
			return es.SpotValueUSD
		}
	}
	t.Fatalf("exchange %s missing in summary", name)
	return 0
}

const summaryRate = 1250.0

// 보유: BTC 2, ETH 0.5, NOKRW 100 (KRW 마켓 없음). 가격이 있는 두 코인만 합산.
var wantUpbitSpot = (2*100000000.0 + 0.5*5000000.0) / summaryRate

func upbitHoldings() *priceDomestic {
	return &priceDomestic{
		balances: map[string]float64{"BTC": 2, "ETH": 0.5, "NOKRW": 100},
		prices:   map[string]float64{"USDT": summaryRate, "BTC": 100000000, "ETH": 5000000},
	}
}

func assertSpot(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("SpotValueUSD = %v, want %v", got, want)
	}
}

// T3.1: 일괄 1회, 코인별 0회, 대체 Warn 없음. 일괄 기능이 없는 거래소는 코인별 조회 유지.
func TestGetSummaryUpbitOneBatchRequest(t *testing.T) {
	up := &batchDomestic{
		priceDomestic: upbitHoldings(),
		batch:         map[string]float64{"XRP": 800, "ETH": 5000000, "BTC": 100000000},
	}
	bt := &priceDomestic{
		balances: map[string]float64{"BTC": 1, "ETH": 2},
		prices:   map[string]float64{"BTC": 100000000, "ETH": 5000000},
	}
	svc, logs := newSummaryService(map[string]exchange.DomesticExchange{"upbit": up, "bithumb": bt})

	sum, err := svc.GetSummary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if up.batchCalls != 1 || up.tickerCalls != 0 {
		t.Fatalf("upbit batch=%d per-coin=%d, want 1 and 0", up.batchCalls, up.tickerCalls)
	}
	if bt.tickerCalls != 2 {
		t.Fatalf("bithumb per-coin=%d, want 2", bt.tickerCalls)
	}
	if strings.Contains(logs.String(), "일괄 가격 조회 실패") {
		t.Fatalf("unexpected fallback warn: %s", logs.String())
	}
	assertSpot(t, spotOf(t, sum, "upbit"), wantUpbitSpot)
	assertSpot(t, spotOf(t, sum, "bithumb"), (100000000.0+2*5000000.0)/summaryRate)
}

// T3.2: 일괄 요청 실패 → 코인별 경로로 대체, 숫자는 코인별 결과와 같다.
func TestGetSummaryUpbitBatchErrorFallsBack(t *testing.T) {
	up := &batchDomestic{priceDomestic: upbitHoldings(), batchErr: errors.New("API 오류 (429)")}
	svc, logs := newSummaryService(map[string]exchange.DomesticExchange{"upbit": up})

	sum, err := svc.GetSummary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if up.batchCalls != 1 || up.tickerCalls != 3 {
		t.Fatalf("batch=%d per-coin=%d, want 1 and 3", up.batchCalls, up.tickerCalls)
	}
	if strings.Count(logs.String(), "일괄 가격 조회 실패") != 1 {
		t.Fatalf("want one fallback warn, logs: %s", logs.String())
	}
	assertSpot(t, spotOf(t, sum, "upbit"), wantUpbitSpot)
}

// T3.3: 일괄 응답의 0 이하 가격 코인은 건너뛰고 나머지는 합산.
func TestGetSummaryUpbitBatchSkipsNonPositive(t *testing.T) {
	up := &batchDomestic{
		priceDomestic: upbitHoldings(),
		batch:         map[string]float64{"BTC": 100000000, "ETH": 0, "NOKRW": -1},
	}
	svc, _ := newSummaryService(map[string]exchange.DomesticExchange{"upbit": up})

	sum, err := svc.GetSummary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if up.batchCalls != 1 || up.tickerCalls != 0 {
		t.Fatalf("batch=%d per-coin=%d, want 1 and 0", up.batchCalls, up.tickerCalls)
	}
	assertSpot(t, spotOf(t, sum, "upbit"), 2*100000000.0/summaryRate)
}
