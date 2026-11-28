// Package okx provides OKX exchange adapter.
// OKX 인터페이스 어댑터 - OverseasExchange 구현
package okx

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/pkg/logger"
)

// Adapter OKX 어댑터 (OverseasExchange 인터페이스 구현)
type Adapter struct {
	client *Client

	// TradFi 선물 심볼 캐시 — GetAllPositions 가 Position.TradFi 설정 (주식 선물을 같은 티커 코인과 짝짓지 않게)
	tradFi exchange.TradFiSet
}

// NewAdapter 새 어댑터 생성
func NewAdapter(apiKey, apiSecret, passphrase string) *Adapter {
	return &Adapter{
		client: NewClient(apiKey, apiSecret, passphrase),
	}
}

// Connect 연결
func (a *Adapter) Connect(ctx context.Context) error {
	return a.client.Connect(ctx)
}

// IsConnected 연결 상태
func (a *Adapter) IsConnected() bool {
	return a.client.IsConnected()
}

// ========== 현물 ==========

// GetSpotTicker 현물 티커 조회
func (a *Adapter) GetSpotTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	return a.client.GetSpotTicker(ctx, symbol+"-USDT")
}

// GetSpotOrderbook 현물 오더북 조회
func (a *Adapter) GetSpotOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	return a.client.GetSpotOrderbook(ctx, symbol+"-USDT")
}

// ========== 선물 ==========

// GetFuturesTicker 선물 티커 조회
func (a *Adapter) GetFuturesTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	return a.client.GetFuturesTicker(ctx, exchange.ResolveFuturesSymbol("okx", symbol)+"-USDT-SWAP")
}

// GetFuturesOrderbook 선물 오더북 조회
func (a *Adapter) GetFuturesOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	return a.client.GetFuturesOrderbook(ctx, exchange.ResolveFuturesSymbol("okx", symbol)+"-USDT-SWAP")
}

// ========== 잔고 ==========

// GetSpotBalance 현물 잔고 조회
func (a *Adapter) GetSpotBalance(ctx context.Context, currency string) (*exchange.Balance, error) {
	return a.client.GetSpotBalance(ctx, currency)
}

// GetFuturesBalance 선물 잔고 (USDT) 조회
func (a *Adapter) GetFuturesBalance(ctx context.Context) (*exchange.Balance, error) {
	return a.client.GetFuturesBalance(ctx)
}

// GetAllBalances 전체 잔고 조회
func (a *Adapter) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	return a.client.GetAllBalances(ctx)
}

// ========== 현물 주문 ==========

// PlaceSpotOrder 현물 주문 (REST)
func (a *Adapter) PlaceSpotOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	clientReq := &exchange.OrderRequest{
		Symbol:    req.Symbol + "-USDT",
		Side:      req.Side,
		OrderType: req.OrderType,
		Amount:    req.Amount,
		Price:     req.Price,
	}
	return a.client.PlaceSpotOrder(ctx, clientReq)
}

// ========== 선물 주문 ==========

// PlaceFuturesOrder 선물 주문 (REST)
// OKX SWAP은 코인 수량이 아닌 계약 수(contract count)로 주문
func (a *Adapter) PlaceFuturesOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	symbol := exchange.ResolveFuturesSymbol("okx", req.Symbol) + "-USDT-SWAP"

	contracts, err := a.client.ConvertToContracts(ctx, req.Symbol, req.Amount)
	if err != nil {
		return nil, fmt.Errorf("OKX contract conversion failed: %w", err)
	}

	clientReq := &exchange.OrderRequest{
		Symbol:        symbol,
		Side:          req.Side,
		OrderType:     req.OrderType,
		Amount:        contracts,
		Price:         req.Price,
		ReduceOnly:    req.ReduceOnly,
		TimeInForce:   req.TimeInForce,
		ClientOrderID: req.ClientOrderID,
	}
	return a.client.PlaceFuturesOrder(ctx, clientReq)
}

// ========== 포지션 ==========

// GetAllPositions 전체 선물 포지션 조회 (TradFi 선물 표시 포함)
func (a *Adapter) GetAllPositions(ctx context.Context) ([]*exchange.Position, error) {
	positions, err := a.client.GetAllPositions(ctx)
	if err != nil {
		return nil, err
	}
	a.tradFi.Mark("okx", positions, a.loadTradFi)
	return positions, nil
}

// loadTradFi SWAP 상품정보에서 instCategory 가 주식(3)·원자재(4)·외환(5)·채권(6)인 instId 수집
// docs: instType=SWAP 은 한 번에 전체 반환 (페이지네이션 없음), 폐기 예정인 category 필드는 쓰지 않는다
func (a *Adapter) loadTradFi() (map[string]bool, error) {
	data, err := a.client.publicRequest("/api/v5/public/instruments?instType=SWAP")
	if err != nil {
		return nil, err
	}
	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	if !resp.IsSuccess() {
		return nil, fmt.Errorf("instruments code=%s msg=%s", resp.Code, resp.Msg)
	}
	var instruments []struct {
		InstID       string `json:"instId"`
		InstCategory string `json:"instCategory"`
	}
	if err := json.Unmarshal(resp.Data, &instruments); err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, s := range instruments {
		switch s.InstCategory {
		case "3", "4", "5", "6":
			set[s.InstID] = true
		}
	}
	return set, nil
}

// GetPosition 포지션 조회
func (a *Adapter) GetPosition(ctx context.Context, symbol string) (*exchange.Position, error) {
	return a.client.GetPosition(ctx, exchange.ResolveFuturesSymbol("okx", symbol)+"-USDT-SWAP")
}

// ClosePosition 포지션 청산
func (a *Adapter) ClosePosition(symbol string, side exchange.PositionSide) error {
	ctx := context.Background()

	pos, err := a.GetPosition(ctx, symbol)
	if err != nil {
		return err
	}

	if pos == nil || pos.Size == 0 {
		return nil
	}

	orderSide := "sell"
	if pos.Side == "short" {
		orderSide = "buy"
	}

	req := &exchange.OrderRequest{
		Symbol:     exchange.ResolveFuturesSymbol("okx", symbol) + "-USDT-SWAP",
		Side:       orderSide,
		OrderType:  exchange.OrderTypeMarket,
		Amount:     pos.Size,
		ReduceOnly: true,
	}

	_, err = a.client.PlaceFuturesOrder(ctx, req)
	return err
}

// IsUnifiedAccount 이 거래소는 통합 계정이 아님
func (a *Adapter) IsUnifiedAccount() bool { return false }

// StartPrivateWS OKX V5 private WS 시작 (비블로킹)
// account + positions 이벤트 수신 시 onUpdate() 호출
func (a *Adapter) StartPrivateWS(ctx context.Context, onUpdate func()) {
	stream := NewPrivateWS(a.client, onUpdate)
	stream.Start(ctx)
}

// GetAdditionalBalances 추가 지갑 잔고 조회 (earn, funding)
func (a *Adapter) GetAdditionalBalances(ctx context.Context) (map[string]float64, error) {
	result := make(map[string]float64)

	// Earn (Savings)
	earnUSD, err := a.client.GetEarnBalance()
	if err != nil {
		logger.Warnf("[OKX] Earn 잔고 조회 실패: %v", err)
	} else if earnUSD > 0.01 {
		result["earn"] = earnUSD
	}

	// Funding
	fundingUSD, err := a.client.GetFundingBalance()
	if err != nil {
		logger.Warnf("[OKX] Funding 잔고 조회 실패: %v", err)
	} else if fundingUSD > 0.01 {
		result["funding"] = fundingUSD
	}

	return result, nil
}
