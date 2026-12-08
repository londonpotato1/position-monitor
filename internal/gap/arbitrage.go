package gap

import "time"

// 갭 방향. 어느 쪽이 비싼지에 따라 실제로 잡을 수 있는 차익 방향이 다르다.
const (
	// DirSpotRich 현물이 선물보다 비쌈 → 현물 매도(bid) + 선물 매수(ask). 김프가 여기에 해당.
	DirSpotRich = "spot_rich"
	// DirFuturesRich 선물이 현물보다 비쌈 → 현물 매수(ask) + 선물 매도(bid). 역프가 여기에 해당.
	DirFuturesRich = "futures_rich"
)

// Quote 단일 마켓의 최우선 호가.
type Quote struct {
	Bid float64
	Ask float64
}

// valid bid/ask 가 모두 양수이고 호가가 교차(bid > ask)하지 않은 정상 호가인지.
// 교차 호가는 WS 지연·갱신 순서 꼬임으로 생기는 가짜 데이터라 갭 계산에 쓰지 않는다.
func (q Quote) valid() bool {
	return q.Bid > 0 && q.Ask > 0 && q.Bid <= q.Ask
}

// EvaluateGap 현물/선물 최우선 호가로 양방향 갭(%)을 계산해 더 큰 쪽을 반환한다.
//
// 체결 가능한 쪽 호가끼리 비교하는 보수적 계산이다 (스프레드를 양쪽 다 건넌다):
//   - DirSpotRich:    (spot.Bid - fut.Ask*rate) / (fut.Ask*rate) * 100
//   - DirFuturesRich: (fut.Bid*rate - spot.Ask) / spot.Ask       * 100
//
// rate 는 선물 가격(USDT)을 현물 통화로 환산하는 값이다. 국내 현물(KRW)은 KRW/USDT 환율,
// 해외 현물(USDT)은 1. 입력이 비정상(0 이하 가격, 교차 호가, rate<=0)이면 ok=false.
func EvaluateGap(spot, fut Quote, rate float64) (direction string, gapPct float64, ok bool) {
	if rate <= 0 || !spot.valid() || !fut.valid() {
		return "", 0, false
	}
	futAskConv := fut.Ask * rate
	futBidConv := fut.Bid * rate

	spotRich := (spot.Bid - futAskConv) / futAskConv * 100
	futRich := (futBidConv - spot.Ask) / spot.Ask * 100

	if futRich > spotRich {
		return DirFuturesRich, futRich, true
	}
	return DirSpotRich, spotRich, true
}

// Opportunity 임계값을 넘은 현물-선물 갭 1건.
type Opportunity struct {
	Coin      string    `json:"coin"`
	SpotEx    string    `json:"spotExchange"`
	FutEx     string    `json:"futuresExchange"`
	Kimchi    bool      `json:"kimchi"`    // 국내 현물 ↔ 해외 선물 (환율 반영)
	Direction string    `json:"direction"` // DirSpotRich | DirFuturesRich
	GapPct    float64   `json:"gapPct"`
	SpotBid   float64   `json:"spotBid"` // 현물 통화 기준 (국내=KRW, 해외=USDT)
	SpotAsk   float64   `json:"spotAsk"`
	FutBid    float64   `json:"futBid"` // USDT
	FutAsk    float64   `json:"futAsk"`
	Rate      float64   `json:"rate"`      // KRW/USDT (해외-해외는 1)
	L1USDT    float64   `json:"l1Usdt"`    // 최우선 호가 양쪽에서 동시에 체결 가능한 규모 (USDT). 오더북 없으면 0
	Confirmed int       `json:"confirmed"` // 임계값 이상이 연속으로 관측된 스캔 횟수
	Stale     bool      `json:"stale"`     // 이번 스캔에서는 조건을 벗어났지만 유지 시간 안이라 목록에 남아 있는 건 (At = 마지막 관측 시각)
	At        time.Time `json:"at"`
}
