package hyperliquid

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestGetAssetIndex_UnknownCoin_ReturnsError unknown coin 시 0 반환 금지 (silent BTC 라우팅 방지)
func TestGetAssetIndex_UnknownCoin_ReturnsError(t *testing.T) {
	c := &Client{
		metaCache: map[string]AssetMeta{
			"BTC": {Name: "BTC", Index: 0},
			"ETH": {Name: "ETH", Index: 1},
		},
	}

	// 알려진 코인은 정상 반환
	idx, err := c.getAssetIndex("BTC")
	if err != nil {
		t.Fatalf("BTC should succeed, got err: %v", err)
	}
	if idx != 0 {
		t.Errorf("BTC index want 0, got %d", idx)
	}

	idx, err = c.getAssetIndex("ETH")
	if err != nil {
		t.Fatalf("ETH should succeed, got err: %v", err)
	}
	if idx != 1 {
		t.Errorf("ETH index want 1, got %d", idx)
	}

	// 미지 코인은 에러 반환 (0 반환 금지)
	_, err = c.getAssetIndex("UNKNOWN")
	if err == nil {
		t.Fatal("unknown coin must return error, not 0 (silent BTC routing bug)")
	}
	if !strings.Contains(err.Error(), "UNKNOWN") {
		t.Errorf("error message should contain coin name, got: %v", err)
	}
}

// TestGetAssetIndex_HIP3_ReturnsOffsetIndex HIP-3 코인은 10000+TokenIndex 반환
func TestGetAssetIndex_HIP3_ReturnsOffsetIndex(t *testing.T) {
	c := &Client{
		metaCache: map[string]AssetMeta{
			"HIPTOKEN": {Name: "HIPTOKEN", Index: 0, IsHIP3: true, TokenIndex: 42},
		},
	}

	idx, err := c.getAssetIndex("HIPTOKEN")
	if err != nil {
		t.Fatalf("HIP3 coin should succeed, got err: %v", err)
	}
	if idx != 10042 {
		t.Errorf("HIP3 index want 10042, got %d", idx)
	}
}

// TestFormatPrice_RespectsMaxSigFigs Hyperliquid maxSigFigs=5 규칙 + 지수 표기 금지
func TestFormatPrice_RespectsMaxSigFigs(t *testing.T) {
	tests := []struct {
		name  string
		price float64
		want  string
	}{
		{"BTC at 100k", 100000.123456, "100000"},
		// 지수 표기 금지 검증: 'g',5 는 큰 수를 1e+05 로 출력 → 반드시 일반 표기로 변환
		{"BTC at 99999", 99999.0, "99999"},
		{"ETH at 3000.12", 3000.12345, "3000.1"},
		{"SOL at 150.1234", 150.1234, "150.12"},
		// 소수점 소액 코인: 지수 표기 금지만 검증 (정확한 반올림은 별도 케이스에서)
		{"small price 0.001234 no sci notation", 0.001234, ""},
		{"zero price", 0, "0"},
		{"negative price", -1.0, "0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatPrice(tt.price)
			// 지수 표기법 절대 금지 (핵심 안전 조건)
			if strings.ContainsAny(got, "eE") {
				t.Errorf("formatPrice(%v) = %q: must not use scientific notation", tt.price, got)
			}
			// want == "" 는 지수 표기 금지만 검증 (정확한 문자열 비교 생략)
			if tt.want != "" && got != tt.want {
				t.Errorf("formatPrice(%v) = %q, want %q", tt.price, got, tt.want)
			}
		})
	}
}

type positionsTransport func(*http.Request) (*http.Response, error)

func (f positionsTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// AC-10: Hyperliquid 숏 포지션은 liquidationPx 가 유한 양수 문자열일 때만 LiquidationPrice 를 갖는다.
func TestGetAllPositionsLiquidationPrice(t *testing.T) {
	for _, liqField := range []string{`,"liquidationPx":"2866.26936529"`, `,"liquidationPx":null`, `,"liquidationPx":2866.26`, `,"liquidationPx":""`, `,"liquidationPx":"0"`, `,"liquidationPx":"-1"`, `,"liquidationPx":"Inf"`, `,"liquidationPx":"bad"`, ``} {
		t.Run(liqField, func(t *testing.T) {
			c := &Client{baseURL: "https://fixture", client: &http.Client{Transport: positionsTransport(func(r *http.Request) (*http.Response, error) {
				reqBody, _ := io.ReadAll(r.Body)
				if r.URL.Path != "/info" || !strings.Contains(string(reqBody), `"clearinghouseState"`) {
					t.Fatalf("unexpected request %s %s", r.URL.Path, reqBody)
				}
				body := `{"assetPositions":[{"position":{"coin":"ETH","entryPx":"2986.3","leverage":{"rawUsd":"-95.059824","type":"isolated","value":20}` + liqField +
					`,"marginUsed":"4.967826","maxLeverage":50,"positionValue":"100.02765","returnOnEquity":"-0.0026789","szi":"-0.0335","unrealizedPnl":"-0.0134"}},` +
					`{"position":{"coin":"BTC","entryPx":"60000","leverage":{"type":"cross","value":10},"liquidationPx":null,"positionValue":"0","szi":"0.0","unrealizedPnl":"0"}}]}`
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})}}
			positions, err := c.GetAllPositions(context.Background())
			if err != nil || len(positions) != 1 {
				t.Fatalf("position lost or size-0 row kept: %v %v", positions, err)
			}
			p := positions[0]
			posVal, size := 100.02765, 0.0335
			if p.Symbol != "ETH" || p.Side != "short" || p.Size != size || p.EntryPrice != 2986.3 || p.MarkPrice != posVal/size || p.UnrealizedPL != -0.0134 || p.Leverage != 20 {
				t.Fatalf("existing semantics changed: %+v", p)
			}
			if liqField == `,"liquidationPx":"2866.26936529"` {
				if p.LiquidationPrice == nil || *p.LiquidationPrice != 2866.26936529 {
					t.Fatalf("liquidation price not parsed: %v", p.LiquidationPrice)
				}
			} else if p.LiquidationPrice != nil {
				t.Fatalf("invalid liquidationPx %s must be nil, got %v", liqField, *p.LiquidationPrice)
			}
		})
	}
}

// TestNewClient_WalletAddressList .env 의 "주소1,주소2" 값에서 첫 주소만 조회에 쓴다
// (통째로 보내면 /info 가 422 로 거부).
func TestNewClient_WalletAddressList(t *testing.T) {
	first := "0x" + strings.Repeat("a", 40)
	second := "0x" + strings.Repeat("b", 40)
	testKey := strings.Repeat("1", 64)

	for _, in := range []string{first, first + "," + second, " " + first + " ," + second} {
		c, err := NewClient(in, testKey, false)
		if err != nil {
			t.Fatalf("NewClient(%q): %v", in, err)
		}
		if c.address != first {
			t.Errorf("NewClient(%q) address = %q, want %q", in, c.address, first)
		}
	}

	c, err := NewClient("", testKey, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.address) != 42 || !strings.HasPrefix(c.address, "0x") {
		t.Errorf("empty wallet address should derive from key, got %q", c.address)
	}
}
