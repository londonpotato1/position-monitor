// Package htx provides HTX (Huobi) exchange adapter.
// HTX 인터페이스 어댑터 - OverseasExchange 구현
package htx

import (
	"context"
	"fmt"
	"strings"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

type Adapter struct {
	client *Client
}

func NewAdapter(apiKey, apiSecret string) *Adapter {
	return &Adapter{client: NewClient(apiKey, apiSecret)}
}

func (a *Adapter) Connect(ctx context.Context) error { return a.client.Connect(ctx) }
func (a *Adapter) IsConnected() bool                 { return a.client.IsConnected() }

func (a *Adapter) GetSpotTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	return a.client.GetSpotTicker(ctx, strings.ToLower(symbol)+"usdt")
}
func (a *Adapter) GetSpotOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	return a.client.GetSpotOrderbook(ctx, strings.ToLower(symbol)+"usdt")
}
func (a *Adapter) GetFuturesTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	return a.client.GetFuturesTicker(ctx, strings.ToUpper(symbol)+"-USDT")
}
func (a *Adapter) GetFuturesOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	return a.client.GetFuturesOrderbook(ctx, strings.ToUpper(symbol)+"-USDT")
}
func (a *Adapter) GetSpotBalance(ctx context.Context, currency string) (*exchange.Balance, error) {
	return a.client.GetSpotBalance(ctx, currency)
}
func (a *Adapter) GetFuturesBalance(ctx context.Context) (*exchange.Balance, error) {
	return a.client.GetFuturesBalance(ctx)
}
func (a *Adapter) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	return a.client.GetAllBalances(ctx)
}

func (a *Adapter) PlaceSpotOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	clientReq := &exchange.OrderRequest{
		Symbol: strings.ToLower(req.Symbol) + "usdt", Side: req.Side,
		OrderType: req.OrderType, Amount: req.Amount, Price: req.Price,
	}
	return a.client.PlaceSpotOrder(ctx, clientReq)
}

func (a *Adapter) PlaceFuturesOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	clientReq := &exchange.OrderRequest{
		Symbol: strings.ToUpper(req.Symbol) + "-USDT", Side: req.Side,
		OrderType: req.OrderType, Amount: req.Amount, Price: req.Price,
		ReduceOnly: req.ReduceOnly,
	}
	return a.client.PlaceFuturesOrder(ctx, clientReq)
}

func (a *Adapter) GetAllPositions(ctx context.Context) ([]*exchange.Position, error) {
	return a.client.GetAllPositions(ctx)
}

func (a *Adapter) GetPosition(ctx context.Context, symbol string) (*exchange.Position, error) {
	return a.client.GetPosition(ctx, strings.ToUpper(symbol)+"-USDT")
}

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
		Symbol: strings.ToUpper(symbol) + "-USDT", Side: orderSide,
		OrderType: exchange.OrderTypeMarket, Amount: pos.Size, ReduceOnly: true,
	}
	_, err = a.client.PlaceFuturesOrder(ctx, req)
	return err
}

// IsUnifiedAccount 이 거래소는 통합 계정이 아님
func (a *Adapter) IsUnifiedAccount() bool { return false }
