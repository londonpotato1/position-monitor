// Package exchange provides exchange interface definitions.
// 거래소 인터페이스 정의 (포지션 관리에 필요한 메서드만 추출)
package exchange

import (
	"context"
	"errors"
	"time"
)

// ErrOrderOutcomeUnknown 주문은 전송됐지만 체결 결과를 확인하지 못함 — 이미 체결됐을 수 있다.
// 호출자는 이 결과에 rollback(반대 주문)이나 재발주를 하지 말고 작업을 멈춘 뒤 수동 확인을 알린다.
// 어댑터는 이 에러를 wrap 해서 반환하고 (문구에 orderId 포함), 함께 반환하는 OrderResult 는
// OrderID 를 보존하되 Success=false, Filled=0 으로 둔다. 판정은 errors.Is 로 한다.
var ErrOrderOutcomeUnknown = errors.New("order outcome unknown — do not roll back or retry")

// OrderType 주문 타입
type OrderType string

const (
	OrderTypeLimit  OrderType = "limit"
	OrderTypeMarket OrderType = "market"
)

// OrderState 주문 상태
type OrderState string

const (
	OrderStateWait      OrderState = "wait"      // 대기
	OrderStateFilled    OrderState = "filled"    // 체결 완료
	OrderStateCancelled OrderState = "cancelled" // 취소됨
	OrderStatePartial   OrderState = "partial"   // 부분 체결
)

// MarketType 마켓 타입
type MarketType string

const (
	MarketTypeSpot    MarketType = "spot"
	MarketTypeFutures MarketType = "futures"
	MarketTypeLinear  MarketType = "linear"
)

// PositionSide 포지션 방향
type PositionSide string

const (
	PositionLong  PositionSide = "long"
	PositionShort PositionSide = "short"
	PositionBoth  PositionSide = "both"
)

// Ticker 티커 정보
type Ticker struct {
	Symbol    string
	Price     float64
	Bid       float64
	Ask       float64
	Volume24h float64
	Change24h float64
	Timestamp time.Time
}

// OrderbookEntry 호가 항목
type OrderbookEntry struct {
	Price    float64
	Quantity float64
}

// Orderbook 오더북
type Orderbook struct {
	Symbol    string
	Bids      []OrderbookEntry // 매수 호가 (높은 가격순)
	Asks      []OrderbookEntry // 매도 호가 (낮은 가격순)
	Timestamp time.Time        // 거래소 timestamp
	UpdatedAt time.Time        // 우리쪽 수신/갱신 시각 (walk staleness guard용)
}

// BestBid 최우선 매수호가
func (o *Orderbook) BestBid() float64 {
	if len(o.Bids) > 0 {
		return o.Bids[0].Price
	}
	return 0
}

// BestAsk 최우선 매도호가
func (o *Orderbook) BestAsk() float64 {
	if len(o.Asks) > 0 {
		return o.Asks[0].Price
	}
	return 0
}

// Balance 잔고 정보
type Balance struct {
	Currency string
	Free     float64 // 사용 가능
	Used     float64 // 사용 중 (주문)
	Total    float64 // 총 잔고
	// AvgBuyPrice 거래소가 계산한 평균 매수가 (국내 거래소는 KRW). 0 = 모름/미제공 (외부 입금분 등).
	AvgBuyPrice float64
}

// TimeInForce 정책:
// - "" (빈 값): 어댑터의 default 사용 (현재 모든 어댑터 GTC).
// - "GTC": Good-Till-Cancelled, 명시적 취소 전까지 호가 유지.
// - "IOC": Immediate-Or-Cancel, 즉시 체결 가능한 만큼만 체결 후 나머지 취소.
// - "FOK": Fill-Or-Kill, 전량 즉시 체결 안 되면 전체 취소.
//
// walk-path 에서는 반드시 "IOC" 사용 (close_service.go).
// 일반 limit 은 "" 또는 "GTC".
// 시장가 주문 (OrderTypeMarket) 은 TimeInForce 무시됨.
const (
	TimeInForceGTC = "GTC"
	TimeInForceIOC = "IOC"
	TimeInForceFOK = "FOK"
)

// OrderRequest 주문 요청
type OrderRequest struct {
	Symbol    string
	Side      string    // buy, sell
	OrderType OrderType // limit, market
	Amount    float64   // 수량
	Price     float64   // 가격 (지정가)
	// ReduceOnly 선물 청산 전용 (포지션 축소만 허용)
	ReduceOnly bool
	// ClosePosition 선물 전량 청산 플래그 (Hyperliquid 등 일부 어댑터에서 사용).
	ClosePosition bool
	// ClientOrderID 멱등성 보장용 deterministic ID (Walk Plan #2.1, fix-plan #O2).
	// 거래소별 매핑: Binance newClientOrderId / Bybit orderLinkId / OKX clOrdId / Gate text /
	// Bitget clientOid / KuCoin clientOid / Hyperliquid cloid / Lighter client_order_index.
	// 빈 문자열이면 어댑터는 거래소 자동 생성에 위임. 같은 operation 재시도는 동일 ID 사용.
	ClientOrderID string
	// TimeInForce 주문 유효 시간 정책. "" (기본=어댑터 default, 보통 GTC), "GTC", "IOC", "FOK".
	// walk-path 의 limit 주문은 반드시 "IOC" 로 설정하여 미체결 시 즉시 취소되도록 한다.
	// 어댑터가 지원 안 하는 값이면 에러 또는 어댑터 default 로 fallback.
	TimeInForce string
}

// OrderResult 주문 결과
type OrderResult struct {
	Success  bool
	OrderID  string
	Symbol   string
	Side     string
	Amount   float64
	Price    float64
	Filled   float64
	AvgPrice float64
	Status   string
	Message  string
}

// Position 선물 포지션
type Position struct {
	Symbol           string
	Side             string   // long, short
	Size             float64  // 수량
	EntryPrice       float64  // 진입가
	MarkPrice        float64  // 현재가
	LiquidationPrice *float64 // 거래소 제공 청산가 (미제공 시 nil)
	UnrealizedPL     float64  // 미실현 손익
	Leverage         int      // 레버리지
	TradFi           bool     // 거래소 상품정보상 주식·ETF·원자재·외환 등 비암호 선물 (어댑터가 설정)
}

// MarketOrderSupport 시장가 주문 지원 여부
type MarketOrderSupport struct {
	BidMarketOrder bool // 시장가 매수 지원
	AskMarketOrder bool // 시장가 매도 지원
}

// FillEvent 체결 이벤트 (WS 체결 감시)
type FillEvent struct {
	OrderID         string
	State           string // done, cancel, trade
	ExecutedVolume  float64
	RemainingVolume float64
	AvgPrice        float64
}

// FillSubscriber WS 체결 감시 인터페이스
type FillSubscriber interface {
	SubscribeFill(orderID string) <-chan *FillEvent
	UnsubscribeFill(orderID string)
}

// OverseasFillEvent 해외 거래소 Private WS 체결 이벤트 (cumulative).
// Walk Plan #2.10 — 청산 timeout reconcile 시 WS push 우선, 미수신 시 REST fallback.
type OverseasFillEvent struct {
	OrderID       string
	ClientOrderID string
	Symbol        string
	Filled        float64 // 누적 체결량
	AvgPrice      float64 // 가중 평균가
	Status        string  // "open", "partially_filled", "filled", "cancelled" 등
	Timestamp     time.Time
}

// OverseasFillSubscriber 해외 거래소 Private WS order stream 인터페이스 (optional).
// 어댑터가 구현하면 발주 후 ws fill push를 짧은 timeout 안에 우선 사용,
// 미구현 또는 timeout 시 호출자가 기존 REST polling 경로로 fallback.
// orderID 또는 clientOrderID 둘 중 하나라도 있으면 subscribe 가능 (POST-ACK 패턴).
type OverseasFillSubscriber interface {
	SubscribeOrderUpdates(ctx context.Context, orderID, clientOrderID, symbol string) (<-chan *OverseasFillEvent, error)
	UnsubscribeOrderUpdates(orderID, clientOrderID string)
}

// MinNotionalProvider 거래소가 선물 심볼의 MIN_NOTIONAL 필터값($)을 노출하는 capability.
// 분할 청산 시 마지막 chunk가 minNotional 미만이라 거부되어 헷지 불균형이 발생하는 것을 방지한다.
// 구현 안 하면 close_service는 기존 동작(체크 없음)을 유지한다.
// coin은 사용자 기준 base 심볼 (예: "BTC") — 어댑터가 내부적으로 거래소별 pair format 으로 변환한다.
type MinNotionalProvider interface {
	GetFuturesMinNotional(ctx context.Context, coin string) (float64, error)
	// GetFuturesQtyStep LOT_SIZE.stepSize ($기준 아님, 수량 단위).
	// close_service 가 minNotional 만족용으로 chunk 를 bump 할 때, 어댑터의 floor truncate 가
	// 다시 minNotional 이하로 떨어뜨리지 않도록 호출자가 미리 stepSize 단위로 ceil 하기 위함.
	// 0 반환 시 caller 는 "알 수 없음 → 보수적 처리" 로 대응.
	GetFuturesQtyStep(ctx context.Context, coin string) (float64, error)
}

// DomesticExchange 국내 거래소 인터페이스 (업비트/빗썸)
// 포지션 관리에 필요한 메서드만 포함
type DomesticExchange interface {
	// 연결
	Connect(ctx context.Context) error
	IsConnected() bool

	// 가격 조회
	GetTicker(ctx context.Context, symbol string) (*Ticker, error)
	GetOrderbook(ctx context.Context, symbol string) (*Orderbook, error)

	// 잔고
	GetBalance(ctx context.Context, currency string) (*Balance, error)
	GetAllBalances(ctx context.Context) (map[string]*Balance, error)

	// 주문
	PlaceOrder(ctx context.Context, req *OrderRequest) (*OrderResult, error)
	CancelOrder(ctx context.Context, orderID, symbol string) error
	GetOrderStatus(ctx context.Context, orderID, symbol string) (*OrderResult, error)

	// 마켓 정보
	GetAvailableMarkets() []string
}

// OverseasExchange 해외 거래소 인터페이스 (바이빗/바이낸스)
// 포지션 관리에 필요한 메서드만 포함
type OverseasExchange interface {
	// 연결
	Connect(ctx context.Context) error
	IsConnected() bool

	// 현물 가격 조회
	GetSpotTicker(ctx context.Context, symbol string) (*Ticker, error)
	GetSpotOrderbook(ctx context.Context, symbol string) (*Orderbook, error)

	// 선물 가격 조회
	GetFuturesTicker(ctx context.Context, symbol string) (*Ticker, error)
	GetFuturesOrderbook(ctx context.Context, symbol string) (*Orderbook, error)

	// 잔고
	GetSpotBalance(ctx context.Context, currency string) (*Balance, error)
	GetAllBalances(ctx context.Context) (map[string]*Balance, error)
	GetFuturesBalance(ctx context.Context) (*Balance, error) // USDT 잔고

	// 현물 주문
	PlaceSpotOrder(ctx context.Context, req *OrderRequest) (*OrderResult, error)

	// 선물 주문
	PlaceFuturesOrder(ctx context.Context, req *OrderRequest) (*OrderResult, error)

	// 선물 포지션
	GetPosition(ctx context.Context, symbol string) (*Position, error)
	GetAllPositions(ctx context.Context) ([]*Position, error)

	// 포지션 청산
	ClosePosition(symbol string, side PositionSide) error

	// 계정 타입 — UTA(Unified Trading Account)면 true
	// GetAllBalances()가 선물 잔고를 포함하므로 GetFuturesBalance() 별도 합산 불필요
	IsUnifiedAccount() bool
}

// MultiWalletProvider 추가 지갑 잔고를 제공하는 거래소
// OverseasExchange 인터페이스와 별도로, type assertion으로 사용
type MultiWalletProvider interface {
	// GetAdditionalBalances 추가 지갑 잔고 조회 (earn, margin, funding, collateral 등)
	// 반환: 지갑타입 -> USD 가치 맵 (예: {"earn": 1500.0, "margin": 200.0})
	GetAdditionalBalances(ctx context.Context) (map[string]float64, error)
}

// FundingRateProvider 펀딩비 조회를 제공하는 거래소 (optional interface)
// OverseasExchange 인터페이스와 별도로, type assertion으로 사용
// 반환값: % 단위 (예: 0.01 = 0.01%)
type FundingRateProvider interface {
	GetFundingRate(ctx context.Context, symbol string) (float64, error)
}
