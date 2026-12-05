package exchange

import "testing"

func TestSymbolRegistryMappings(t *testing.T) {
	cases := []struct {
		name       string
		resolve    func() (string, float64)
		wantBase   string
		wantFactor float64
	}{
		// PROS(Pharos Network): Binance/Bybit 선물만 PHAROS로 상장
		{"binance PROS→PHAROS", func() (string, float64) { return ResolveFuturesMapping("binance", "PROS") }, "PHAROS", 1},
		{"bybit PROS→PHAROS", func() (string, float64) { return ResolveFuturesMapping("bybit", "PROS") }, "PHAROS", 1},
		{"okx PROS unchanged", func() (string, float64) { return ResolveFuturesMapping("okx", "PROS") }, "PROS", 1},
		{"gate PROS unchanged", func() (string, float64) { return ResolveFuturesMapping("gate", "PROS") }, "PROS", 1},
		{"bitget PROS unchanged", func() (string, float64) { return ResolveFuturesMapping("bitget", "PROS") }, "PROS", 1},
		{"reverse PHAROS→PROS", func() (string, float64) { return ResolveSpotSymbol("PHAROS") }, "PROS", 1},
		// 회귀 가드: 기존 이름 변경 매핑
		{"binance RAY→RAYSOL", func() (string, float64) { return ResolveFuturesMapping("binance", "RAY") }, "RAYSOL", 1},
	}
	for _, tc := range cases {
		gotBase, gotFactor := tc.resolve()
		if gotBase != tc.wantBase || gotFactor != tc.wantFactor {
			t.Errorf("%s: got (%s, %v), want (%s, %v)", tc.name, gotBase, gotFactor, tc.wantBase, tc.wantFactor)
		}
	}
}

// 업비트 MEME2 만 해외 공통 코드 MEME 로. UP2·MET2·AMP2 는 별칭 아님 (UP2·AMP2 는 Gate UP·AMP 와 다른 토큰). 다른 거래소의 같은 이름은 바꾸지 않는다.
func TestResolveCommonCoin(t *testing.T) {
	for _, tc := range []struct{ ex, coin, want string }{
		{"upbit", "MEME2", "MEME"}, {"upbit", "UP2", "UP2"}, {"upbit", "MET2", "MET2"}, {"upbit", "AMP2", "AMP2"},
		{"upbit", "MEME", "MEME"}, {"upbit", "BTC", "BTC"},
		{"bithumb", "MEME2", "MEME2"}, {"binance", "MEME2", "MEME2"}, {"binance", "UP2", "UP2"},
	} {
		if got := ResolveCommonCoin(tc.ex, tc.coin); got != tc.want {
			t.Errorf("ResolveCommonCoin(%s, %s) = %s, want %s", tc.ex, tc.coin, got, tc.want)
		}
	}
}

// 청산 경로는 이미 변환된 선물 base를 어댑터에 넘기고 어댑터가 다시 변환한다 → 선물 base가 같은 거래소의 현물 키이면 이중 변환된다.
func TestSymbolRegistryFuturesBaseNotSpotKey(t *testing.T) {
	for exName, spotMap := range FuturesRegistry {
		for spotBase, mapping := range spotMap {
			if _, ok := spotMap[mapping.FuturesBase]; ok {
				t.Errorf("%s: %s→%s, but %s is also a spot key (double resolve)", exName, spotBase, mapping.FuturesBase, mapping.FuturesBase)
			}
		}
	}
}
