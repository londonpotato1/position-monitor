// Package bitget provides Bitget exchange adapter.
// Bitget 인터페이스 어댑터 - OverseasExchange 구현
package bitget

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

// 발주 직후 체결 확인 poll 간격/상한 (테스트가 바꾸는 package var).
var (
	fillPollInterval = 250 * time.Millisecond
	fillPollTimeout  = 2 * time.Second
)

// Adapter Bitget 어댑터 (OverseasExchange 인터페이스 구현)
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
	return a.client.GetSpotTicker(ctx, symbol+"USDT")
}

// GetSpotOrderbook 현물 오더북 조회
func (a *Adapter) GetSpotOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	return a.client.GetSpotOrderbook(ctx, symbol+"USDT")
}

// ========== 선물 ==========

// GetFuturesTicker 선물 티커 조회
func (a *Adapter) GetFuturesTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	return a.client.GetFuturesTicker(ctx, exchange.ResolveFuturesSymbol("bitget", symbol)+"USDT")
}

// GetFuturesOrderbook 선물 오더북 조회
func (a *Adapter) GetFuturesOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	return a.client.GetFuturesOrderbook(ctx, exchange.ResolveFuturesSymbol("bitget", symbol)+"USDT")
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

// PlaceSpotOrder 현물 주문
func (a *Adapter) PlaceSpotOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	clientReq := &exchange.OrderRequest{
		Symbol:      req.Symbol + "USDT",
		Side:        req.Side,
		OrderType:   req.OrderType,
		Amount:      req.Amount,
		Price:       req.Price,
		TimeInForce: req.TimeInForce,
	}
	res, err := a.client.PlaceSpotOrder(ctx, clientReq)
	if err != nil {
		return res, err
	}
	// G1 spot 종료 상태: filled, cancelled. baseVolume 은 코인 (시장가 매수도) = req.Amount 단위.
	return awaitFill(ctx, res, func(ctx context.Context) (string, float64, float64, error) {
		return a.client.getSpotOrderFill(ctx, res.OrderID)
	}, "filled", "cancelled")
}

// ========== 선물 주문 ==========

// PlaceFuturesOrder 선물 주문
func (a *Adapter) PlaceFuturesOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	clientReq := &exchange.OrderRequest{
		Symbol:      exchange.ResolveFuturesSymbol("bitget", req.Symbol) + "USDT",
		Side:        req.Side,
		OrderType:   req.OrderType,
		Amount:      req.Amount,
		Price:       req.Price,
		ReduceOnly:  req.ReduceOnly,
		TimeInForce: req.TimeInForce,
	}
	res, err := a.client.PlaceFuturesOrder(ctx, clientReq)
	if err != nil {
		return res, err
	}
	// G1 mix 종료 상태: filled, canceled.
	return awaitFill(ctx, res, func(ctx context.Context) (string, float64, float64, error) {
		return a.client.getFuturesOrderFill(ctx, clientReq.Symbol, res.OrderID)
	}, "filled", "canceled")
}

// awaitFill 발주 성공 후 주문 상태를 bounded poll 한다 (첫 조회는 즉시).
// 문서화된 종료 상태면 Success, Filled=baseVolume (0 가능), Status=원문.
// bound 또는 ctx 안에 종료 상태를 못 보면 ErrOrderOutcomeUnknown — OrderID 보존, Success=false, Filled=0.
func awaitFill(ctx context.Context, res *exchange.OrderResult, query func(context.Context) (string, float64, float64, error), final ...string) (*exchange.OrderResult, error) {
	pollCtx, cancel := context.WithTimeout(ctx, fillPollTimeout)
	defer cancel()
	reason := "not queried"
	for pollCtx.Err() == nil {
		status, filled, avgPrice, err := query(pollCtx)
		switch {
		case err != nil:
			reason = err.Error()
		case slices.Contains(final, status):
			res.Filled, res.AvgPrice, res.Status = filled, avgPrice, status
			return res, nil
		case status == "":
			reason = "order not found"
		default:
			reason = "status " + status
		}
		select {
		case <-pollCtx.Done():
		case <-time.After(fillPollInterval):
		}
	}
	err := fmt.Errorf("Bitget %s orderId=%s 체결 확인 불가 (%s): %w", res.Symbol, res.OrderID, reason, exchange.ErrOrderOutcomeUnknown)
	res.Success = false
	res.Message = err.Error()
	return res, err
}

// ========== 포지션 ==========

// GetAllPositions 전체 선물 포지션 조회 (TradFi 선물 표시 포함)
func (a *Adapter) GetAllPositions(ctx context.Context) ([]*exchange.Position, error) {
	positions, err := a.client.GetAllPositions(ctx)
	if err != nil {
		return nil, err
	}
	a.tradFi.Mark("bitget", positions, a.loadTradFi)
	return positions, nil
}

// loadTradFi USDT-FUTURES 상품정보에서 isRwa 가 "YES"(주식·원자재·외환 등 RWA)인 symbol 수집
// docs: symbol 을 생략하면 한 번에 전체 반환 (페이지네이션 없음)
func (a *Adapter) loadTradFi() (map[string]bool, error) {
	data, err := a.client.publicRequest("/api/v2/mix/market/contracts?productType=USDT-FUTURES")
	if err != nil {
		return nil, err
	}
	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	if !resp.IsSuccess() {
		return nil, fmt.Errorf("contracts code=%s msg=%s", resp.Code, resp.Msg)
	}
	var contracts []struct {
		Symbol string `json:"symbol"`
		IsRwa  string `json:"isRwa"`
	}
	if err := json.Unmarshal(resp.Data, &contracts); err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, c := range contracts {
		if c.IsRwa == "YES" {
			set[c.Symbol] = true
		}
	}
	return set, nil
}

// GetPosition 포지션 조회
func (a *Adapter) GetPosition(ctx context.Context, symbol string) (*exchange.Position, error) {
	return a.client.GetPosition(ctx, exchange.ResolveFuturesSymbol("bitget", symbol)+"USDT")
}

// ClosePosition 포지션 청산
func (a *Adapter) ClosePosition(symbol string, side exchange.PositionSide) error {
	ctx := context.Background()

	pos, err := a.GetPosition(ctx, symbol)
	if err != nil {
		return fmt.Errorf("포지션 조회 실패: %w", err)
	}

	if pos == nil || pos.Size == 0 {
		return fmt.Errorf("청산할 포지션이 없음")
	}

	orderSide := "sell"
	if pos.Side == "short" {
		orderSide = "buy"
	}

	req := &exchange.OrderRequest{
		Symbol:     exchange.ResolveFuturesSymbol("bitget", symbol) + "USDT",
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
