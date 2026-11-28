package gap

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

// defaultRateTTL 환율 캐시 TTL (5초).
const defaultRateTTL = 5 * time.Second

// defaultFallbackRate 모든 소스 실패 시 사용할 USD/KRW 환율 fallback.
const defaultFallbackRate = 1400.0

// RateSource USD/KRW 환율 소스. Phase 2 에서 upbit/bithumb USDT ticker 기반 구현체 추가.
type RateSource interface {
	Name() string
	GetRate(ctx context.Context) (float64, error)
	Priority() int // 낮을수록 우선
}

// ExchangeRateManager 환율 캐시 (TTL) + 우선순위 fallback.
type ExchangeRateManager struct {
	sources  []RateSource // Priority 오름차순 정렬 유지
	cached   float64
	cachedAt time.Time
	ttl      time.Duration
	fallback float64
	mu       sync.RWMutex
}

// NewExchangeRateManager 새 환율 매니저. TTL=5s, fallback=1400.
func NewExchangeRateManager() *ExchangeRateManager {
	return &ExchangeRateManager{
		sources:  make([]RateSource, 0),
		ttl:      defaultRateTTL,
		fallback: defaultFallbackRate,
	}
}

// AddSource 환율 소스 추가 (priority 오름차순 삽입).
func (m *ExchangeRateManager) AddSource(src RateSource) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 우선순위 오름차순 삽입 (단순 insertion)
	inserted := false
	for i, s := range m.sources {
		if src.Priority() < s.Priority() {
			m.sources = append(m.sources[:i], append([]RateSource{src}, m.sources[i:]...)...)
			inserted = true
			break
		}
	}
	if !inserted {
		m.sources = append(m.sources, src)
	}
}

// GetRate 캐시 유효 시 캐시 값, 아니면 fetch. 실패 시 fallback.
func (m *ExchangeRateManager) GetRate(ctx context.Context) float64 {
	m.mu.RLock()
	cached := m.cached
	fresh := cached > 0 && time.Since(m.cachedAt) < m.ttl
	m.mu.RUnlock()

	if fresh {
		return cached
	}

	if err := m.ForceRefresh(ctx); err != nil {
		// 실패 시 만료된 캐시라도 있으면 사용, 없으면 fallback
		m.mu.RLock()
		defer m.mu.RUnlock()
		if m.cached > 0 {
			return m.cached
		}
		return m.fallback
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cached
}

// ForceRefresh 우선순위대로 소스 시도. 첫 성공 시 캐시 업데이트.
func (m *ExchangeRateManager) ForceRefresh(ctx context.Context) error {
	m.mu.RLock()
	sources := make([]RateSource, len(m.sources))
	copy(sources, m.sources)
	m.mu.RUnlock()

	var lastErr error
	for _, src := range sources {
		rate, err := src.GetRate(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		if rate <= 0 {
			lastErr = errZeroRate
			continue
		}
		m.mu.Lock()
		m.cached = rate
		m.cachedAt = time.Now()
		m.mu.Unlock()
		return nil
	}

	if lastErr == nil {
		return errNoSource
	}
	return lastErr
}

// sentinel errors
var (
	errZeroRate = rateError("rate source returned <=0")
	errNoSource = rateError("no rate source configured")
)

type rateError string

func (e rateError) Error() string { return string(e) }

// UpbitUSDTSource 업비트 KRW-USDT 티커 기반 USD/KRW 환율 소스.
type UpbitUSDTSource struct {
	adapter  exchange.DomesticExchange
	priority int
}

// NewUpbitUSDTSource 새 UpbitUSDTSource 생성.
func NewUpbitUSDTSource(adapter exchange.DomesticExchange, priority int) *UpbitUSDTSource {
	return &UpbitUSDTSource{adapter: adapter, priority: priority}
}

func (s *UpbitUSDTSource) Name() string     { return "upbit_usdt" }
func (s *UpbitUSDTSource) Priority() int    { return s.priority }
func (s *UpbitUSDTSource) GetRate(ctx context.Context) (float64, error) {
	ticker, err := s.adapter.GetTicker(ctx, "USDT")
	if err != nil {
		return 0, fmt.Errorf("upbit USDT ticker: %w", err)
	}
	if ticker.Price <= 0 {
		return 0, fmt.Errorf("upbit USDT price invalid: %v", ticker.Price)
	}
	return ticker.Price, nil
}

// BithumbUSDTSource 빗썸 KRW-USDT 티커 기반 USD/KRW 환율 소스.
type BithumbUSDTSource struct {
	adapter  exchange.DomesticExchange
	priority int
}

// NewBithumbUSDTSource 새 BithumbUSDTSource 생성.
func NewBithumbUSDTSource(adapter exchange.DomesticExchange, priority int) *BithumbUSDTSource {
	return &BithumbUSDTSource{adapter: adapter, priority: priority}
}

func (s *BithumbUSDTSource) Name() string     { return "bithumb_usdt" }
func (s *BithumbUSDTSource) Priority() int    { return s.priority }
func (s *BithumbUSDTSource) GetRate(ctx context.Context) (float64, error) {
	ticker, err := s.adapter.GetTicker(ctx, "USDT")
	if err != nil {
		return 0, fmt.Errorf("bithumb USDT ticker: %w", err)
	}
	if ticker.Price <= 0 {
		return 0, fmt.Errorf("bithumb USDT price invalid: %v", ticker.Price)
	}
	return ticker.Price, nil
}
