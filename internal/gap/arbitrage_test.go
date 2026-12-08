package gap

import (
	"math"
	"testing"
)

func TestEvaluateGap(t *testing.T) {
	cases := []struct {
		name    string
		spot    Quote
		fut     Quote
		rate    float64
		wantDir string
		wantGap float64
		wantOK  bool
	}{
		{
			name:    "overseas spot rich: sell spot bid 102 vs buy fut ask 100",
			spot:    Quote{Bid: 102, Ask: 102.1},
			fut:     Quote{Bid: 99.9, Ask: 100},
			rate:    1,
			wantDir: DirSpotRich,
			wantGap: 2.0,
			wantOK:  true,
		},
		{
			name:    "overseas futures rich: buy spot ask 100 vs sell fut bid 103",
			spot:    Quote{Bid: 99.9, Ask: 100},
			fut:     Quote{Bid: 103, Ask: 103.1},
			rate:    1,
			wantDir: DirFuturesRich,
			wantGap: 3.0,
			wantOK:  true,
		},
		{
			name:    "kimchi premium: KRW spot vs USDT futures converted by rate",
			spot:    Quote{Bid: 1_515_000, Ask: 1_516_000},
			fut:     Quote{Bid: 999, Ask: 1000},
			rate:    1500,
			wantDir: DirSpotRich,
			wantGap: 1.0, // (1_515_000 - 1_500_000) / 1_500_000
			wantOK:  true,
		},
		{
			name:    "reverse kimchi: futures priced above converted spot",
			spot:    Quote{Bid: 1_469_000, Ask: 1_470_000},
			fut:     Quote{Bid: 1000, Ask: 1001},
			rate:    1500,
			wantDir: DirFuturesRich,
			wantGap: (1000*1500 - 1_470_000.0) / 1_470_000.0 * 100,
			wantOK:  true,
		},
		{
			name:   "crossed spot book rejected",
			spot:   Quote{Bid: 101, Ask: 100},
			fut:    Quote{Bid: 99, Ask: 100},
			rate:   1,
			wantOK: false,
		},
		{
			name:   "zero futures ask rejected",
			spot:   Quote{Bid: 100, Ask: 101},
			fut:    Quote{Bid: 99, Ask: 0},
			rate:   1,
			wantOK: false,
		},
		{
			name:   "zero rate rejected",
			spot:   Quote{Bid: 100, Ask: 101},
			fut:    Quote{Bid: 99, Ask: 100},
			rate:   0,
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, g, ok := EvaluateGap(tc.spot, tc.fut, tc.rate)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if dir != tc.wantDir {
				t.Errorf("direction = %q, want %q", dir, tc.wantDir)
			}
			if math.Abs(g-tc.wantGap) > 1e-9 {
				t.Errorf("gap = %.10f, want %.10f", g, tc.wantGap)
			}
		})
	}
}

// 스프레드를 양쪽 다 건너는 보수적 계산이므로, 가격이 같고 스프레드만 있으면 갭은 음수여야 한다.
func TestEvaluateGapIsConservativeOnSpread(t *testing.T) {
	_, g, ok := EvaluateGap(Quote{Bid: 99.9, Ask: 100.1}, Quote{Bid: 99.9, Ask: 100.1}, 1)
	if !ok {
		t.Fatal("expected ok")
	}
	if g >= 0 {
		t.Errorf("gap = %.6f, want negative when prices are identical but spreads exist", g)
	}
}
