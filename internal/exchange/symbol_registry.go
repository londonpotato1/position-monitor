package exchange

import "strings"

// FuturesMapping 현물→선물 심볼 매핑 정보
type FuturesMapping struct {
	FuturesBase string  // 선물 base 심볼
	ScaleFactor float64 // 1.0 = 동일가격, 1000.0 = 1000x 토큰
}

// FuturesRegistry 거래소별 선물 심볼 매핑 (spotBase → FuturesMapping)
var FuturesRegistry = map[string]map[string]FuturesMapping{
	"binance": {
		// 이름 변경
		"RAY":      {FuturesBase: "RAYSOL", ScaleFactor: 1},
		"RON":      {FuturesBase: "RONIN", ScaleFactor: 1},
		"LUNA":     {FuturesBase: "LUNA2", ScaleFactor: 1},
		"BEAM":     {FuturesBase: "BEAMX", ScaleFactor: 1},
		"BROCCOLI": {FuturesBase: "BROCCOLI714", ScaleFactor: 1},
		"PROS":     {FuturesBase: "PHAROS", ScaleFactor: 1},   // Pharos Network (구 Prosper 토큰 아님)
		"AI":       {FuturesBase: "AIGENSYN", ScaleFactor: 1}, // Gensyn (공통 코드 AI). 바이낸스 현물 AI 는 Sleepless — spotCoinAlias
		// 1000x 토큰
		"SHIB":   {FuturesBase: "1000SHIB", ScaleFactor: 1000},
		"PEPE":   {FuturesBase: "1000PEPE", ScaleFactor: 1000},
		"FLOKI":  {FuturesBase: "1000FLOKI", ScaleFactor: 1000},
		"BONK":   {FuturesBase: "1000BONK", ScaleFactor: 1000},
		"LUNC":   {FuturesBase: "1000LUNC", ScaleFactor: 1000},
		"SATS":   {FuturesBase: "1000SATS", ScaleFactor: 1000},
		"CAT":    {FuturesBase: "1000CAT", ScaleFactor: 1000},
		"RATS":   {FuturesBase: "1000RATS", ScaleFactor: 1000},
		"CHEEMS": {FuturesBase: "1000CHEEMS", ScaleFactor: 1000},
	},
	"bybit": {
		// 이름 변경
		"RAY":   {FuturesBase: "RAYDIUM", ScaleFactor: 1},
		"RON":   {FuturesBase: "RONIN", ScaleFactor: 1},
		"LUNA":  {FuturesBase: "LUNA2", ScaleFactor: 1},
		"TST":   {FuturesBase: "TSTBSC", ScaleFactor: 1},
		"PUMP":  {FuturesBase: "PUMPFUN", ScaleFactor: 1},
		"NEIRO": {FuturesBase: "NEIROCTO", ScaleFactor: 1},
		"AI":    {FuturesBase: "AIGENSYN", ScaleFactor: 1}, // OKX 현물 AI(Gensyn) ↔ Bybit 선물 AIGENSYN
		"PROS":  {FuturesBase: "PHAROS", ScaleFactor: 1},   // Pharos Network (구 Prosper 토큰 아님)
		// 1000x 토큰
		"SHIB":  {FuturesBase: "SHIB1000", ScaleFactor: 1000},
		"PEPE":  {FuturesBase: "1000PEPE", ScaleFactor: 1000},
		"FLOKI": {FuturesBase: "1000FLOKI", ScaleFactor: 1000},
		"BONK":  {FuturesBase: "1000BONK", ScaleFactor: 1000},
		"LUNC":  {FuturesBase: "1000LUNC", ScaleFactor: 1000},
		"SATS":  {FuturesBase: "1000SATS", ScaleFactor: 1000},
		"CAT":   {FuturesBase: "1000CAT", ScaleFactor: 1000},
		"RATS":  {FuturesBase: "1000RATS", ScaleFactor: 1000},
		// 1000000x 토큰
		"CHEEMS": {FuturesBase: "1000000CHEEMS", ScaleFactor: 1000000},
	},
	"gate": {
		"AI": {FuturesBase: "AIGENSYN", ScaleFactor: 1}, // Gensyn. Gate 선물 AI_USDT 는 다른 토큰 — matchPairs 가 짝짓지 않는다
	},
}

// spotCoinAlias 거래소별 현물 코드 → 해외 선물 공통 코드 (같은 토큰인데 거래소마다 다른 코드로 상장).
// 업비트 UP2·AMP2 는 Gate UP·AMP 선물과 다른 토큰이라 넣지 않는다 (짝지으면 가짜 헷지).
// SLEEPLESSAI 는 어떤 선물에도 없는 코드 — 바이낸스·Gate 현물 AI(Sleepless AI)가 Gensyn(공통 AI) 선물과 짝지어지지 않게 한다.
var spotCoinAlias = map[string]map[string]string{
	"upbit": {
		"MEME2": "MEME", // Memecoin(ERC-20 contract address 0xb131f4a55907b10d1f0a50d8ab8fa09ec342cd74): 바이낸스·Gate·Bitget MEME 와 컨트랙트 동일 (업비트 공지 6853)
	},
	"binance": {"AIGENSYN": "AI", "AI": "SLEEPLESSAI"},
	"gate":    {"AIGENSYN": "AI", "AI": "SLEEPLESSAI"},
}

// ResolveCommonCoin 현물 거래소 코드 → 해외 공통 코드 (별칭 없으면 그대로). 선물 쪽 조회·매칭에만 쓴다 — 현물 주문은 거래소 코드 그대로.
func ResolveCommonCoin(exchangeName, coin string) string {
	if common, ok := spotCoinAlias[strings.ToLower(exchangeName)][strings.ToUpper(coin)]; ok {
		return common
	}
	return coin
}

// reverseRegistry 역방향 매핑 캐시: map[exchange]map[futuresBase]{spotBase, factor}
// init()에서 FuturesRegistry로부터 자동 생성
var reverseRegistry map[string]map[string]FuturesMapping

func init() {
	reverseRegistry = make(map[string]map[string]FuturesMapping)
	for exName, spotMap := range FuturesRegistry {
		reverseRegistry[exName] = make(map[string]FuturesMapping)
		for spotBase, mapping := range spotMap {
			reverseRegistry[exName][strings.ToUpper(mapping.FuturesBase)] = FuturesMapping{
				FuturesBase: spotBase, // 역방향이므로 spotBase를 저장
				ScaleFactor: mapping.ScaleFactor,
			}
		}
	}
}

// ResolveFuturesSymbol 현물 base를 거래소별 선물 base로 변환 (기존 시그니처 유지, string만 반환)
func ResolveFuturesSymbol(exchangeName, base string) string {
	futBase, _ := ResolveFuturesMapping(exchangeName, base)
	return futBase
}

// ResolveFuturesMapping 현물 base → (선물 base, scaleFactor) 반환
func ResolveFuturesMapping(exchangeName, base string) (futuresBase string, factor float64) {
	exKey := strings.ToLower(exchangeName)
	baseKey := strings.ToUpper(base)
	if exMap, ok := FuturesRegistry[exKey]; ok {
		if mapping, ok := exMap[baseKey]; ok {
			return mapping.FuturesBase, mapping.ScaleFactor
		}
	}
	return base, 1.0
}

// ResolveSpotSymbol 선물 base → (현물 base, scaleFactor) 역방향 조회
// 모든 거래소를 검색하여 첫 번째 매칭 반환 (거래소 지정 불필요)
func ResolveSpotSymbol(futuresBase string) (spotBase string, factor float64) {
	key := strings.ToUpper(futuresBase)
	for _, revMap := range reverseRegistry {
		if mapping, ok := revMap[key]; ok {
			return mapping.FuturesBase, mapping.ScaleFactor
		}
	}
	return futuresBase, 1.0
}

// ResolveSpotSymbolForExchange 특정 거래소의 선물 base → (현물 base, scaleFactor)
func ResolveSpotSymbolForExchange(exchangeName, futuresBase string) (spotBase string, factor float64) {
	exKey := strings.ToLower(exchangeName)
	key := strings.ToUpper(futuresBase)
	if revMap, ok := reverseRegistry[exKey]; ok {
		if mapping, ok := revMap[key]; ok {
			return mapping.FuturesBase, mapping.ScaleFactor
		}
	}
	return futuresBase, 1.0
}

// GetScaleFactor 현물 base의 scaleFactor만 조회
func GetScaleFactor(exchangeName, base string) float64 {
	_, factor := ResolveFuturesMapping(exchangeName, base)
	return factor
}
