package mexc

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"time"
)

// MEXC 선물은 수량을 "계약 수" 로 주고받는다 (포지션 holdVol, 주문 vol, 오더북 수량 모두).
// 1 계약 = contractSize 코인 (ZETA=10, BTC=0.0001 ...). 앱 전체는 코인 수량을 쓰므로
// 어댑터 경계에서 변환한다. 변환하지 않으면 현물과 매칭이 틀어지고, 청산 주문이 의도와 다른 크기로 나간다.

const (
	contractSpecTTL        = 6 * time.Hour    // 계약 정보 캐시 유효 시간
	contractSpecMinRefresh = 1 * time.Minute  // 모르는 심볼 때문에 목록을 다시 받는 최소 간격
	qtyEpsilon             = 1e-9             // 부동소수점 잔차 허용 (floor 직전 보정)
)

// contractSpec 선물 계약 하나의 수량 규격.
type contractSpec struct {
	Size    float64 // 1 계약 = Size 코인
	VolUnit float64 // 주문 수량 단위 (계약). 보통 1
	MinVol  float64 // 최소 주문 수량 (계약)
}

// contractsToCoins 계약 수 → 코인 수량.
func (s contractSpec) contractsToCoins(contracts float64) float64 {
	return roundQty(contracts * s.Size)
}

// coinsToContracts 코인 수량 → 주문 계약 수. 주문 단위(VolUnit)로 내림한다.
// 코인 수량이 최소 주문 단위보다 작으면 에러 (조용히 0 이나 1 계약으로 바꾸지 않는다).
func (s contractSpec) coinsToContracts(coins float64) (float64, error) {
	if s.Size <= 0 {
		return 0, fmt.Errorf("MEXC 계약 크기 정보 없음")
	}
	unit := s.VolUnit
	if unit <= 0 {
		unit = 1
	}
	// qtyEpsilon: 1195*0.1/0.1 같은 계산이 1194.9999999… 로 떨어져 한 단위 덜 나가는 것 방지.
	contracts := math.Floor(coins/s.Size/unit+qtyEpsilon) * unit
	contracts = roundQty(contracts)
	min := s.MinVol
	if min <= 0 {
		min = unit
	}
	if contracts < min {
		return 0, fmt.Errorf("MEXC 주문 수량 %.8g 코인은 최소 주문 단위 미만 (최소 %.8g 계약 = %.8g 코인)", coins, min, min*s.Size)
	}
	return contracts, nil
}

// roundQty 부동소수점 꼬리(0.30000000000000004 등)를 8자리에서 잘라낸다.
func roundQty(v float64) float64 {
	return math.Round(v*1e8) / 1e8
}

// parseContractSpecs /api/v1/contract/detail (심볼 지정 없음) 응답 → symbol → 규격.
func parseContractSpecs(body []byte) (map[string]contractSpec, error) {
	var resp struct {
		Success bool `json:"success"`
		Data    []struct {
			Symbol       string  `json:"symbol"`
			ContractSize float64 `json:"contractSize"`
			VolUnit      float64 `json:"volUnit"`
			MinVol       float64 `json:"minVol"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("MEXC 계약 정보 파싱 실패: %w", err)
	}
	if !resp.Success || len(resp.Data) == 0 {
		return nil, fmt.Errorf("MEXC 계약 정보 조회 실패 (success=%v, 계약 수=%d)", resp.Success, len(resp.Data))
	}
	out := make(map[string]contractSpec, len(resp.Data))
	for _, d := range resp.Data {
		if d.Symbol == "" || d.ContractSize <= 0 {
			continue
		}
		out[d.Symbol] = contractSpec{Size: d.ContractSize, VolUnit: d.VolUnit, MinVol: d.MinVol}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("MEXC 계약 정보에 유효한 계약이 없음")
	}
	return out, nil
}

// specCache 계약 규격 캐시. fetch 는 테스트에서 교체한다.
type specCache struct {
	mu          sync.Mutex
	specs       map[string]contractSpec
	loadedAt    time.Time
	lastAttempt time.Time
	fetch       func(ctx context.Context) (map[string]contractSpec, error)
	now         func() time.Time
}

func (c *specCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// get symbol 의 계약 규격. 캐시가 없거나 오래됐거나 모르는 심볼이면 목록을 다시 받는다
// (모르는 심볼로 매번 대용량 목록을 받지 않도록 최소 간격 적용). 갱신에 실패해도 캐시가 있으면 그걸 쓴다.
func (c *specCache) get(ctx context.Context, symbol string) (contractSpec, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.clock()
	spec, ok := c.specs[symbol]
	stale := c.specs == nil || now.Sub(c.loadedAt) > contractSpecTTL
	if ok && !stale {
		return spec, nil
	}
	if now.Sub(c.lastAttempt) >= contractSpecMinRefresh {
		c.lastAttempt = now
		if fresh, err := c.fetch(ctx); err == nil {
			c.specs, c.loadedAt = fresh, now
			spec, ok = fresh[symbol]
		} else if !ok {
			return contractSpec{}, err
		}
	}
	if !ok {
		return contractSpec{}, fmt.Errorf("MEXC 계약 정보에 %s 없음", symbol)
	}
	return spec, nil
}
