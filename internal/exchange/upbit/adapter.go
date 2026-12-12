// Package upbit provides Upbit exchange adapter.
// 업비트 인터페이스 어댑터 - DomesticExchange 구현
package upbit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/internal/price"
)

// Adapter 업비트 어댑터 (DomesticExchange 인터페이스 구현)
type Adapter struct {
	client    *Client
	connected atomic.Bool
}

// NewAdapter 새 어댑터 생성
func NewAdapter(accessKey, secretKey string) *Adapter {
	client := NewClient(accessKey, secretKey)
	return &Adapter{
		client: client,
	}
}

// Connect 연결
func (a *Adapter) Connect(ctx context.Context) error {
	// 연결 테스트 (계좌 조회)
	_, err := a.client.GetAccounts()
	if err != nil {
		return fmt.Errorf("업비트 연결 실패: %w", err)
	}
	a.connected.Store(true)
	return nil
}

// IsConnected 연결 상태
func (a *Adapter) IsConnected() bool {
	return a.connected.Load()
}

// GetTicker 티커 조회 (REST)
func (a *Adapter) GetTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	market := "KRW-" + symbol
	tickers, err := a.client.GetTicker(market)
	if err != nil {
		return nil, err
	}
	if len(tickers) == 0 {
		return nil, fmt.Errorf("티커 없음: %s", symbol)
	}

	t := tickers[0]
	return &exchange.Ticker{
		Symbol:    symbol,
		Price:     t.TradePrice,
		Volume24h: t.AccTradeVolume24h,
		Change24h: t.SignedChangeRate * 100,
		Timestamp: time.UnixMilli(t.Timestamp),
	}, nil
}

// GetKRWPrices KRW·BTC 마켓 전체 현재가를 한 번의 요청으로 조회 (코인 → 원화 가격)
// 원화 마켓 없는 BTC 마켓 전용 코인(INIT 등)은 BTC 가격 × KRW-BTC 로 환산. 둘 다 없으면 결과에 없다.
func (a *Adapter) GetKRWPrices(ctx context.Context) (map[string]float64, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", BaseURL+"/ticker/all?quote_currencies=KRW,BTC", nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("API 오류 (%d): %s", resp.StatusCode, string(body))
	}

	var tickers []TickerResponse
	if err := json.Unmarshal(body, &tickers); err != nil {
		return nil, err
	}
	prices := make(map[string]float64, len(tickers))
	inBTC := make(map[string]float64)
	for _, t := range tickers {
		if coin, ok := strings.CutPrefix(t.Market, "KRW-"); ok {
			prices[coin] = t.TradePrice
		} else if coin, ok := strings.CutPrefix(t.Market, "BTC-"); ok {
			inBTC[coin] = t.TradePrice
		}
	}
	for coin, p := range inBTC {
		if _, ok := prices[coin]; !ok && prices["BTC"] > 0 {
			prices[coin] = p * prices["BTC"]
		}
	}
	return prices, nil
}

// GetOrderbook 오더북 조회 (REST)
func (a *Adapter) GetOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	market := "KRW-" + symbol

	data, err := a.client.request("GET", "/orderbook", map[string]string{"markets": market}, nil)
	if err != nil {
		return nil, err
	}

	var result []struct {
		Market         string `json:"market"`
		OrderbookUnits []struct {
			AskPrice float64 `json:"ask_price"`
			BidPrice float64 `json:"bid_price"`
			AskSize  float64 `json:"ask_size"`
			BidSize  float64 `json:"bid_size"`
		} `json:"orderbook_units"`
	}

	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}

	if len(result) == 0 || len(result[0].OrderbookUnits) == 0 {
		return nil, fmt.Errorf("오더북 데이터 없음")
	}

	orderbook := &exchange.Orderbook{
		Symbol:    symbol,
		Timestamp: time.Now(),
	}
	orderbook.UpdatedAt = time.Now()

	for _, unit := range result[0].OrderbookUnits {
		orderbook.Bids = append(orderbook.Bids, exchange.OrderbookEntry{
			Price:    unit.BidPrice,
			Quantity: unit.BidSize,
		})
		orderbook.Asks = append(orderbook.Asks, exchange.OrderbookEntry{
			Price:    unit.AskPrice,
			Quantity: unit.AskSize,
		})
	}

	return orderbook, nil
}

// GetBalance 잔고 조회
func (a *Adapter) GetBalance(ctx context.Context, currency string) (*exchange.Balance, error) {
	accounts, err := a.client.GetAccounts()
	if err != nil {
		return nil, err
	}

	for _, acc := range accounts {
		if acc.Currency == currency {
			balance, err := strconv.ParseFloat(acc.Balance, 64)
			if err != nil {
				log.Printf("[WARN] Upbit ParseFloat failed for balance %q (currency=%s): %v", acc.Balance, currency, err)
			}
			locked, err := strconv.ParseFloat(acc.Locked, 64)
			if err != nil {
				log.Printf("[WARN] Upbit ParseFloat failed for locked %q (currency=%s): %v", acc.Locked, currency, err)
			}
			return &exchange.Balance{
				Currency: currency,
				Free:     balance,
				Used:     locked,
				Total:    balance + locked,
			}, nil
		}
	}

	return &exchange.Balance{Currency: currency}, nil
}

// GetAllBalances 전체 잔고 조회
func (a *Adapter) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	accounts, err := a.client.GetAccounts()
	if err != nil {
		return nil, err
	}

	balances := make(map[string]*exchange.Balance)
	for _, acc := range accounts {
		balance, err := strconv.ParseFloat(acc.Balance, 64)
		if err != nil {
			log.Printf("[WARN] Upbit ParseFloat failed for balance %q (currency=%s): %v", acc.Balance, acc.Currency, err)
		}
		locked, err := strconv.ParseFloat(acc.Locked, 64)
		if err != nil {
			log.Printf("[WARN] Upbit ParseFloat failed for locked %q (currency=%s): %v", acc.Locked, acc.Currency, err)
		}
		balances[acc.Currency] = &exchange.Balance{
			Currency: acc.Currency,
			Free:     balance,
			Used:     locked,
			Total:    balance + locked,
		}
	}

	return balances, nil
}

// PlaceOrder 주문
func (a *Adapter) PlaceOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	market := "KRW-" + req.Symbol

	side := "bid"
	if req.Side == "sell" {
		side = "ask"
	}

	var ordType, volume, priceStr string

	if req.OrderType == exchange.OrderTypeMarket {
		if side == "bid" {
			ordType = "price"
			volume = ""
			priceStr = strconv.FormatInt(int64(req.Price), 10)
		} else {
			ordType = "market"
			volume = fmt.Sprintf("%.8f", req.Amount)
			priceStr = ""
		}
	} else {
		ordType = "limit"
		volume = fmt.Sprintf("%.8f", req.Amount)
		adjustedPrice := price.AdjustTickSize(req.Price, "upbit", req.Side)
		priceStr = strconv.FormatFloat(adjustedPrice, 'f', -1, 64)
	}

	order, err := a.client.PlaceOrder(market, side, volume, priceStr, ordType)
	if err != nil {
		return &exchange.OrderResult{
			Success: false,
			Message: err.Error(),
		}, err
	}

	filled, _ := strconv.ParseFloat(order.ExecutedVolume, 64)
	avgPrice, _ := strconv.ParseFloat(order.AvgPrice, 64)

	return &exchange.OrderResult{
		Success:  true,
		OrderID:  order.UUID,
		Symbol:   req.Symbol,
		Side:     req.Side,
		Amount:   req.Amount,
		Price:    req.Price,
		Filled:   filled,
		AvgPrice: avgPrice,
		Status:   order.State,
	}, nil
}

// CancelOrder 주문 취소
func (a *Adapter) CancelOrder(ctx context.Context, orderID, symbol string) error {
	_, err := a.client.CancelOrder(orderID)
	return err
}

// GetOrderStatus 주문 상태 조회
func (a *Adapter) GetOrderStatus(ctx context.Context, orderID, symbol string) (*exchange.OrderResult, error) {
	order, err := a.client.GetOrder(orderID)
	if err != nil {
		return nil, err
	}

	filled, _ := strconv.ParseFloat(order.ExecutedVolume, 64)
	avgPrice, _ := strconv.ParseFloat(order.AvgPrice, 64)
	amount, _ := strconv.ParseFloat(order.Volume, 64)
	price, _ := strconv.ParseFloat(order.Price, 64)

	status := order.State
	success := status == "done" || status == "cancel"

	return &exchange.OrderResult{
		Success:  success,
		OrderID:  order.UUID,
		Symbol:   symbol,
		Side:     order.Side,
		Amount:   amount,
		Price:    price,
		Filled:   filled,
		AvgPrice: avgPrice,
		Status:   status,
	}, nil
}

// GetAvailableMarkets 마켓 목록
func (a *Adapter) GetAvailableMarkets() []string {
	return []string{"BTC", "ETH", "XRP", "USDT"}
}

// StartAssetStream WS 실시간 잔고 스트림 시작 (비블로킹)
// 연결 실패 시 로그만 남기고 REST 폴링 계속
func (a *Adapter) StartAssetStream(ctx context.Context, onUpdate func(map[string]*exchange.Balance)) {
	stream := NewAssetStream(a.client, onUpdate)
	stream.Start(ctx)
}

// compile-time interface check
var _ exchange.DomesticExchange = (*Adapter)(nil)
