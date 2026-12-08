package mexc

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestContractsToCoins(t *testing.T) {
	cases := []struct {
		name      string
		spec      contractSpec
		contracts float64
		want      float64
	}{
		{"ZETA 1195 contracts x10 = 11950 coins (the real mismatch)", contractSpec{Size: 10, VolUnit: 1, MinVol: 1}, 1195, 11950},
		{"size 1 coin is unchanged", contractSpec{Size: 1, VolUnit: 1, MinVol: 1}, 500, 500},
		{"BTC 0.0001 has no float tail", contractSpec{Size: 0.0001, VolUnit: 1, MinVol: 1}, 3, 0.0003},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.spec.contractsToCoins(tc.contracts); !near(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCoinsToContracts(t *testing.T) {
	cases := []struct {
		name    string
		spec    contractSpec
		coins   float64
		want    float64
		wantErr string
	}{
		{"ZETA close of the whole 11950-coin position sends 1195 contracts", contractSpec{Size: 10, VolUnit: 1, MinVol: 1}, 11950, 1195, ""},
		{"floors to whole contracts", contractSpec{Size: 10, VolUnit: 1, MinVol: 1}, 11959.9, 1195, ""},
		{"size 1 unchanged", contractSpec{Size: 1, VolUnit: 1, MinVol: 1}, 42, 42, ""},
		// 1195 * 0.1 / 0.1 은 부동소수점으로 1194.9999999999998 — 보정 없이 floor 하면 한 계약 덜 나간다.
		{"float residue does not drop a contract", contractSpec{Size: 0.1, VolUnit: 1, MinVol: 1}, 1195 * 0.1, 1195, ""},
		{"BTC 0.0001: 0.0123 coins = 123 contracts", contractSpec{Size: 0.0001, VolUnit: 1, MinVol: 1}, 0.0123, 123, ""},
		{"volUnit 5 floors to a multiple", contractSpec{Size: 1, VolUnit: 5, MinVol: 5}, 23, 20, ""},
		{"below one contract is an error, not 0 or 1", contractSpec{Size: 10, VolUnit: 1, MinVol: 1}, 9.5, 0, "최소 주문 단위"},
		{"zero size spec is an error", contractSpec{}, 10, 0, "계약 크기"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.spec.coinsToContracts(tc.coins)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !near(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// 포지션(계약→코인)과 청산 주문(코인→계약)은 서로 역변환이어야 한다 — 어긋나면 청산 크기가 틀린다.
func TestPositionToOrderRoundTrip(t *testing.T) {
	for _, spec := range []contractSpec{
		{Size: 10, VolUnit: 1, MinVol: 1},
		{Size: 1, VolUnit: 1, MinVol: 1},
		{Size: 0.1, VolUnit: 1, MinVol: 1},
		{Size: 0.0001, VolUnit: 1, MinVol: 1},
		{Size: 0.01, VolUnit: 1, MinVol: 1},
	} {
		for _, hold := range []float64{1, 3, 7, 1195, 14000, 123457} {
			coins := spec.contractsToCoins(hold)
			back, err := spec.coinsToContracts(coins)
			if err != nil || !near(back, hold) {
				t.Errorf("size=%v hold=%v: coins=%v back=%v err=%v", spec.Size, hold, coins, back, err)
			}
		}
	}
}

func TestParseContractSpecs(t *testing.T) {
	body := []byte(`{"success":true,"code":0,"data":[
		{"symbol":"ZETA_USDT","contractSize":10,"volUnit":1,"minVol":1},
		{"symbol":"BTC_USDT","contractSize":0.0001,"volUnit":1,"minVol":1},
		{"symbol":"BAD_USDT","contractSize":0,"volUnit":1,"minVol":1}]}`)
	got, err := parseContractSpecs(body)
	if err != nil {
		t.Fatal(err)
	}
	if got["ZETA_USDT"].Size != 10 || got["BTC_USDT"].Size != 0.0001 {
		t.Errorf("specs = %+v", got)
	}
	if _, ok := got["BAD_USDT"]; ok {
		t.Error("zero-size contract must be dropped")
	}
	if _, err := parseContractSpecs([]byte(`{"success":false,"data":[]}`)); err == nil {
		t.Error("failure response must be an error")
	}
}

func newTestCache(fetch func(context.Context) (map[string]contractSpec, error), now *time.Time) *specCache {
	return &specCache{fetch: fetch, now: func() time.Time { return *now }}
}

func TestSpecCacheLoadsOnceAndReuses(t *testing.T) {
	now := time.Now()
	calls := 0
	c := newTestCache(func(context.Context) (map[string]contractSpec, error) {
		calls++
		return map[string]contractSpec{"ZETA_USDT": {Size: 10, VolUnit: 1, MinVol: 1}}, nil
	}, &now)

	for i := 0; i < 3; i++ {
		s, err := c.get(context.Background(), "ZETA_USDT")
		if err != nil || s.Size != 10 {
			t.Fatalf("get = %+v, %v", s, err)
		}
	}
	if calls != 1 {
		t.Errorf("fetch calls = %d, want 1", calls)
	}
}

// 모르는 심볼이 반복돼도 대용량 목록을 매번 받지 않는다.
func TestSpecCacheThrottlesRefreshForUnknownSymbol(t *testing.T) {
	now := time.Now()
	calls := 0
	c := newTestCache(func(context.Context) (map[string]contractSpec, error) {
		calls++
		return map[string]contractSpec{"ZETA_USDT": {Size: 10}}, nil
	}, &now)

	if _, err := c.get(context.Background(), "NOPE_USDT"); err == nil {
		t.Fatal("unknown symbol must error")
	}
	if _, err := c.get(context.Background(), "NOPE_USDT"); err == nil {
		t.Fatal("unknown symbol must error")
	}
	if calls != 1 {
		t.Errorf("fetch calls = %d within throttle window, want 1", calls)
	}
	now = now.Add(2 * time.Minute)
	_, _ = c.get(context.Background(), "NOPE_USDT")
	if calls != 2 {
		t.Errorf("fetch calls = %d after throttle window, want 2", calls)
	}
}

// 캐시가 오래됐고 갱신이 실패해도 이미 아는 규격은 계속 쓴다. 처음부터 실패하면 에러 (틀린 수량 방지).
func TestSpecCacheStaleFallbackAndColdFailure(t *testing.T) {
	now := time.Now()
	fail := false
	c := newTestCache(func(context.Context) (map[string]contractSpec, error) {
		if fail {
			return nil, errors.New("network down")
		}
		return map[string]contractSpec{"ZETA_USDT": {Size: 10}}, nil
	}, &now)

	if _, err := c.get(context.Background(), "ZETA_USDT"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(7 * time.Hour) // TTL 경과
	fail = true
	s, err := c.get(context.Background(), "ZETA_USDT")
	if err != nil || s.Size != 10 {
		t.Fatalf("stale fallback failed: %+v, %v", s, err)
	}

	cold := newTestCache(func(context.Context) (map[string]contractSpec, error) { return nil, errors.New("network down") }, &now)
	if _, err := cold.get(context.Background(), "ZETA_USDT"); err == nil {
		t.Fatal("cold cache + fetch failure must be an error, not a guessed size")
	}
}
