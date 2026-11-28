// Package bybit provides Bybit exchange adapter.
// 바이빗 인터페이스 어댑터 - OverseasExchange 구현
package bybit

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/pkg/logger"
)

// 발주 직후 체결 조회 (GET /v5/order/realtime) poll 간격 / 상한 — 테스트에서 단축
var (
	orderPollInterval = 250 * time.Millisecond
	orderPollBound    = 2 * time.Second
)

// Adapter 바이빗 어댑터 (OverseasExchange 인터페이스 구현)
type Adapter struct {
	client    *Client
	connected atomic.Bool

	// qtyStep 캐시: key="ICPUSDT:spot" -> stepSize (e.g. 0.01)
	qtyStepCache sync.Map

	// TradFi 선물 심볼 캐시 — GetAllPositions 가 Position.TradFi 설정 (주식 선물을 같은 티커 코인과 짝짓지 않게)
	tradFi exchange.TradFiSet
}

// NewAdapter 새 어댑터 생성
func NewAdapter(apiKey, apiSecret string) *Adapter {
	return &Adapter{
		client: NewClient(apiKey, apiSecret),
	}
}

// Connect 연결 (잔고 조회로 테스트)
func (a *Adapter) Connect(ctx context.Context) error {
	_, err := a.client.GetWalletBalance("UNIFIED")
	if err != nil {
		return fmt.Errorf("Bybit connection failed: %w", err)
	}
	a.connected.Store(true)
	logger.Warnf("[Bybit Adapter] connected. Ensure account is in one-way mode via Bybit UI (Futures > Settings > Position Mode)")
	return nil
}

// IsConnected 연결 상태
func (a *Adapter) IsConnected() bool {
	return a.connected.Load()
}

// ========== 현물 ==========

// GetSpotTicker 현물 티커 조회 (REST)
func (a *Adapter) GetSpotTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	symbol = symbol + "USDT"

	data, err := a.client.request("GET", "/v5/market/tickers", map[string]string{
		"category": "spot",
		"symbol":   symbol,
	})
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	if resp.RetCode != 0 {
		return nil, fmt.Errorf("ticker query failed: %s", resp.RetMsg)
	}

	var result struct {
		List []struct {
			Symbol    string `json:"symbol"`
			LastPrice string `json:"lastPrice"`
			Bid1Price string `json:"bid1Price"`
			Ask1Price string `json:"ask1Price"`
			Volume24h string `json:"volume24h"`
		} `json:"list"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, err
	}

	if len(result.List) == 0 {
		return nil, fmt.Errorf("ticker not found: %s", symbol)
	}

	t := result.List[0]
	price, _ := strconv.ParseFloat(t.LastPrice, 64)
	bid, _ := strconv.ParseFloat(t.Bid1Price, 64)
	ask, _ := strconv.ParseFloat(t.Ask1Price, 64)
	volume, _ := strconv.ParseFloat(t.Volume24h, 64)

	return &exchange.Ticker{
		Symbol:    symbol,
		Price:     price,
		Bid:       bid,
		Ask:       ask,
		Volume24h: volume,
		Timestamp: time.Now(),
	}, nil
}

// GetSpotOrderbook 현물 오더북 조회 (REST)
func (a *Adapter) GetSpotOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	symbol = symbol + "USDT"

	data, err := a.client.request("GET", "/v5/market/orderbook", map[string]string{
		"category": "spot",
		"symbol":   symbol,
		"limit":    "10",
	})
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	var result struct {
		B [][]string `json:"b"`
		A [][]string `json:"a"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, err
	}

	orderbook := &exchange.Orderbook{
		Symbol:    symbol,
		Timestamp: time.Now(),
	}
	orderbook.UpdatedAt = time.Now()

	for _, bid := range result.B {
		if len(bid) >= 2 {
			price, _ := strconv.ParseFloat(bid[0], 64)
			qty, _ := strconv.ParseFloat(bid[1], 64)
			orderbook.Bids = append(orderbook.Bids, exchange.OrderbookEntry{
				Price: price, Quantity: qty,
			})
		}
	}

	for _, ask := range result.A {
		if len(ask) >= 2 {
			price, _ := strconv.ParseFloat(ask[0], 64)
			qty, _ := strconv.ParseFloat(ask[1], 64)
			orderbook.Asks = append(orderbook.Asks, exchange.OrderbookEntry{
				Price: price, Quantity: qty,
			})
		}
	}

	return orderbook, nil
}

// ========== 선물 ==========

// GetFuturesTicker 선물 티커 조회 (REST)
// 1000x 토큰: 선물 가격을 현물 기준으로 보정 (price /= factor)
func (a *Adapter) GetFuturesTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	spotBase := symbol

	futSymbol := ResolveFuturesBase(symbol) + "USDT"

	data, err := a.client.request("GET", "/v5/market/tickers", map[string]string{
		"category": "linear",
		"symbol":   futSymbol,
	})
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	if resp.RetCode != 0 {
		return nil, fmt.Errorf("futures ticker query failed: %s", resp.RetMsg)
	}

	var result struct {
		List []struct {
			Symbol    string `json:"symbol"`
			LastPrice string `json:"lastPrice"`
			Bid1Price string `json:"bid1Price"`
			Ask1Price string `json:"ask1Price"`
			Volume24h string `json:"volume24h"`
		} `json:"list"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, err
	}

	if len(result.List) == 0 {
		return nil, fmt.Errorf("futures ticker not found: %s", futSymbol)
	}

	t := result.List[0]
	price, _ := strconv.ParseFloat(t.LastPrice, 64)
	bid, _ := strconv.ParseFloat(t.Bid1Price, 64)
	ask, _ := strconv.ParseFloat(t.Ask1Price, 64)
	volume, _ := strconv.ParseFloat(t.Volume24h, 64)

	ticker := &exchange.Ticker{
		Symbol:    futSymbol,
		Price:     price,
		Bid:       bid,
		Ask:       ask,
		Volume24h: volume,
		Timestamp: time.Now(),
	}

	// 1000x 보정: 선물 가격 -> 현물 기준
	factor := exchange.GetScaleFactor("bybit", spotBase)
	if factor > 1 {
		logger.Infof("[1000x] bybit GetFuturesTicker %s: price=%.8f (raw=%.8f, factor=%.0f)", spotBase, ticker.Price/factor, ticker.Price, factor)
		ticker.Price /= factor
		ticker.Bid /= factor
		ticker.Ask /= factor
	}
	return ticker, nil
}

// GetFuturesOrderbook 선물 오더북 조회 (REST)
// 1000x 토큰: 선물 가격을 현물 기준으로 보정
func (a *Adapter) GetFuturesOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	spotBase := symbol

	futSymbol := ResolveFuturesBase(symbol) + "USDT"

	data, err := a.client.request("GET", "/v5/market/orderbook", map[string]string{
		"category": "linear",
		"symbol":   futSymbol,
		"limit":    "10",
	})
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	var result struct {
		B [][]string `json:"b"`
		A [][]string `json:"a"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, err
	}

	orderbook := &exchange.Orderbook{
		Symbol:    futSymbol,
		Timestamp: time.Now(),
	}
	orderbook.UpdatedAt = time.Now()

	for _, bid := range result.B {
		if len(bid) >= 2 {
			price, _ := strconv.ParseFloat(bid[0], 64)
			qty, _ := strconv.ParseFloat(bid[1], 64)
			orderbook.Bids = append(orderbook.Bids, exchange.OrderbookEntry{
				Price: price, Quantity: qty,
			})
		}
	}

	for _, ask := range result.A {
		if len(ask) >= 2 {
			price, _ := strconv.ParseFloat(ask[0], 64)
			qty, _ := strconv.ParseFloat(ask[1], 64)
			orderbook.Asks = append(orderbook.Asks, exchange.OrderbookEntry{
				Price: price, Quantity: qty,
			})
		}
	}

	// 1000x 보정
	factor := exchange.GetScaleFactor("bybit", spotBase)
	if factor > 1 {
		for i := range orderbook.Bids {
			orderbook.Bids[i].Price /= factor
		}
		for i := range orderbook.Asks {
			orderbook.Asks[i].Price /= factor
		}
	}

	return orderbook, nil
}

// ========== 잔고 ==========

// GetSpotBalance 현물 잔고 조회
func (a *Adapter) GetSpotBalance(ctx context.Context, currency string) (*exchange.Balance, error) {
	balances, err := a.client.GetWalletBalance("UNIFIED")
	if err != nil {
		return nil, err
	}

	for _, b := range balances {
		if b.Coin == currency {
			wallet, _ := strconv.ParseFloat(b.WalletBalance, 64)
			free, _ := strconv.ParseFloat(b.Free, 64)
			locked, _ := strconv.ParseFloat(b.Locked, 64)
			// UTA UNIFIED 계정: free 필드가 빈 문자열로 반환될 수 있음
			if free == 0 && wallet > 0 {
				free = wallet - locked
			}
			return &exchange.Balance{
				Currency: currency,
				Free:     free,
				Used:     locked,
				Total:    wallet,
			}, nil
		}
	}

	return nil, nil
}

// GetFuturesBalance 선물 잔고 (USDT) 조회
func (a *Adapter) GetFuturesBalance(ctx context.Context) (*exchange.Balance, error) {
	acct, err := a.client.GetAccountBalance("UNIFIED")
	if err != nil {
		return nil, err
	}
	if acct == nil {
		return nil, nil
	}

	totalAvail, _ := strconv.ParseFloat(acct.TotalAvailableBalance, 64)
	totalWallet, _ := strconv.ParseFloat(acct.TotalWalletBalance, 64)

	return &exchange.Balance{
		Currency: "USDT",
		Free:     totalAvail,
		Used:     totalWallet - totalAvail,
		Total:    totalWallet,
	}, nil
}

// GetAllBalances UNIFIED 지갑 + Funding 지갑 통합 반환 (헷지 담보 후보)
func (a *Adapter) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	result, err := a.client.GetAllBalances(ctx)
	if err != nil {
		return nil, err
	}

	// Funding 지갑 코인별 잔고 병합
	fundingCoins, err := a.client.GetFundingWalletCoins(ctx)
	if err != nil {
		logger.Warnf("[Bybit] Funding 지갑 코인 조회 실패 (UNIFIED만 반환): %v", err)
	} else {
		for coin, fb := range fundingCoins {
			if existing, ok := result[coin]; ok {
				existing.Total += fb.Total
				existing.Free += fb.Free
				existing.Used += fb.Used
			} else {
				result[coin] = fb
			}
		}
	}

	return result, nil
}

// ========== 현물 주문 ==========

// PlaceSpotOrder 현물 주문 (REST, qtyStep 보정)
func (a *Adapter) PlaceSpotOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	symbol := req.Symbol + "USDT"

	side := "Buy"
	if req.Side == "sell" {
		side = "Sell"
	}

	orderType := "Limit"
	if req.OrderType == exchange.OrderTypeMarket {
		orderType = "Market"
	}

	bybitReq := &OrderRequest{
		Category:  "spot",
		Symbol:    symbol,
		Side:      side,
		OrderType: orderType,
		Qty:       a.formatQty(symbol, "spot", req.Amount),
	}

	if orderType == "Market" {
		bybitReq.MarketUnit = "baseCoin"
	}

	if orderType == "Limit" {
		bybitReq.Price = strconv.FormatFloat(req.Price, 'f', 8, 64)
	}

	switch req.TimeInForce {
	case "", exchange.TimeInForceGTC:
		// default: client.go PlaceOrder 에서 "" → "GTC" 처리
	case exchange.TimeInForceIOC:
		bybitReq.TimeInForce = "IOC"
	case exchange.TimeInForceFOK:
		bybitReq.TimeInForce = "FOK"
	default:
		return nil, fmt.Errorf("unsupported TimeInForce: %q", req.TimeInForce)
	}

	result, err := a.client.PlaceOrder(bybitReq)
	if err != nil {
		return &exchange.OrderResult{
			Success: false,
			Message: err.Error(),
		}, err
	}

	res := &exchange.OrderResult{
		OrderID: result.OrderID,
		Symbol:  req.Symbol,
		Side:    req.Side,
		Amount:  req.Amount,
		Price:   req.Price,
	}
	o, err := a.awaitFill(ctx, "spot", symbol, result.OrderID)
	if err != nil {
		res.Message = err.Error()
		return res, err
	}
	res.Success = true
	res.Filled = o.CumExecQty
	res.AvgPrice = o.AvgPrice
	res.Status = o.Status
	return res, nil
}

// ========== 선물 주문 ==========

// PlaceFuturesOrder 선물 주문 (REST, qtyStep 보정)
// 1000x 토큰: 현물 기준 수량을 선물 기준으로 변환
func (a *Adapter) PlaceFuturesOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	symbol := ResolveFuturesBase(req.Symbol) + "USDT"

	// 1000x 보정
	orderAmount := req.Amount
	factor := exchange.GetScaleFactor("bybit", req.Symbol)
	if factor > 1 {
		orderAmount /= factor
		logger.Infof("[1000x] bybit PlaceFuturesOrder %s: qty=%.8f (raw=%.8f, factor=%.0f)", req.Symbol, orderAmount, req.Amount, factor)
	}

	side := "Buy"
	if req.Side == "sell" {
		side = "Sell"
	}

	orderType := "Limit"
	if req.OrderType == exchange.OrderTypeMarket {
		orderType = "Market"
	}

	qtyStr := a.formatQty(symbol, "linear", orderAmount)
	if parsed, _ := strconv.ParseFloat(qtyStr, 64); parsed <= 0 && req.ReduceOnly && orderAmount > 0 {
		// reduce-only: 잔여가 LOT_SIZE 미만 → stepSize 올림 (거래소가 포지션만큼만 체결)
		cacheKey := symbol + ":linear"
		if v, ok := a.qtyStepCache.Load(cacheKey); ok {
			if step := v.(float64); step > 0 {
				decimals := stepToDecimals(step)
				qtyStr = strconv.FormatFloat(step, 'f', decimals, 64)
			}
		}
		if parsed2, _ := strconv.ParseFloat(qtyStr, 64); parsed2 <= 0 {
			if step := a.fetchQtyStep(symbol, "linear"); step > 0 {
				a.qtyStepCache.Store(cacheKey, step)
				decimals := stepToDecimals(step)
				qtyStr = strconv.FormatFloat(step, 'f', decimals, 64)
			}
		}
	}

	bybitReq := &OrderRequest{
		Category:    "linear",
		Symbol:      symbol,
		Side:        side,
		OrderType:   orderType,
		Qty:         qtyStr,
		ReduceOnly:  req.ReduceOnly,
		PositionIdx: 0,
	}

	if orderType == "Limit" {
		bybitReq.Price = strconv.FormatFloat(req.Price, 'f', 8, 64)
	}

	switch req.TimeInForce {
	case "", exchange.TimeInForceGTC:
		// default: client.go PlaceOrder 에서 "" → "GTC" 처리
	case exchange.TimeInForceIOC:
		bybitReq.TimeInForce = "IOC"
	case exchange.TimeInForceFOK:
		bybitReq.TimeInForce = "FOK"
	default:
		return nil, fmt.Errorf("unsupported TimeInForce: %q", req.TimeInForce)
	}

	result, err := a.client.PlaceOrder(bybitReq)
	if err != nil && strings.Contains(err.Error(), "position idx not match position mode") {
		return nil, fmt.Errorf("Bybit account in HEDGE mode — please switch to one-way in Bybit UI (Futures > Settings > Position Mode): %w", err)
	}
	if err != nil {
		return &exchange.OrderResult{
			Success: false,
			Message: err.Error(),
		}, err
	}

	res := &exchange.OrderResult{
		OrderID: result.OrderID,
		Symbol:  req.Symbol,
		Side:    req.Side,
		Amount:  req.Amount,
		Price:   req.Price,
	}
	o, err := a.awaitFill(ctx, "linear", symbol, result.OrderID)
	if err != nil {
		res.Message = err.Error()
		return res, err
	}
	// 1000x 보정 역변환: 선물 기준 체결 수량/가격 → 요청 (현물) 단위 (factor=1 이면 그대로)
	res.Success = true
	res.Filled = o.CumExecQty * factor
	res.AvgPrice = o.AvgPrice / factor
	res.Status = o.Status
	return res, nil
}

// awaitFill 발주 직후 GET /v5/order/realtime bounded poll (최대 orderPollBound, ctx deadline 이 더 짧으면 그쪽).
// 종료 상태 (Filled, Cancelled, PartiallyFilledCanceled, Rejected) 만 확정 — Cancelled 도 cumExecQty 가 체결량.
// 그 외 (New, PartiallyFilled, Untriggered, Triggered, Deactivated, not found, 조회 에러, ctx done) 는
// exchange.ErrOrderOutcomeUnknown wrap (orderId 포함). order history fallback 없음.
func (a *Adapter) awaitFill(ctx context.Context, category, symbol, orderID string) (*realtimeOrder, error) {
	pctx, cancel := context.WithTimeout(ctx, orderPollBound)
	defer cancel()

	last := "no response"
	for {
		o, err := a.client.getRealtimeOrder(pctx, category, symbol, orderID)
		if err == nil && o != nil {
			switch o.Status {
			case "Filled", "Cancelled", "PartiallyFilledCanceled", "Rejected":
				return o, nil
			}
		}
		if pctx.Err() != nil {
			break
		}
		switch {
		case err != nil:
			last = "query error: " + err.Error()
		case o == nil:
			last = "order not found"
		default:
			last = fmt.Sprintf("status %s, cumExecQty %g", o.Status, o.CumExecQty)
		}

		t := time.NewTimer(orderPollInterval)
		select {
		case <-pctx.Done():
			t.Stop()
		case <-t.C:
		}
		if pctx.Err() != nil {
			break
		}
	}
	return nil, fmt.Errorf("bybit %s order %s (%s) outcome not confirmed (last: %s; %v): %w",
		category, orderID, symbol, last, pctx.Err(), exchange.ErrOrderOutcomeUnknown)
}

// ========== 포지션 ==========

// GetPosition 포지션 조회
// 1000x 토큰: 선물 기준 -> 현물 기준으로 변환
func (a *Adapter) GetPosition(ctx context.Context, symbol string) (*exchange.Position, error) {
	spotBase := symbol
	futSymbol := ResolveFuturesBase(symbol) + "USDT"

	positions, err := a.client.GetPositions(futSymbol)
	if err != nil {
		return nil, err
	}

	for _, p := range positions {
		size, _ := strconv.ParseFloat(p.Size, 64)
		if size > 0 {
			entry, _ := strconv.ParseFloat(p.AvgPrice, 64)
			pnl, _ := strconv.ParseFloat(p.UnrealisedPnl, 64)
			leverage, _ := strconv.Atoi(p.Leverage)

			side := "long"
			if p.Side == "Sell" {
				side = "short"
			}

			pos := &exchange.Position{
				Symbol:       futSymbol,
				Side:         side,
				Size:         size,
				EntryPrice:   entry,
				UnrealizedPL: pnl,
				Leverage:     leverage,
			}

			// 1000x 보정
			factor := exchange.GetScaleFactor("bybit", spotBase)
			if factor > 1 {
				logger.Infof("[1000x] bybit GetPosition %s: size=%.8f (raw=%.8f), entryPrice=%.8f (raw=%.8f), factor=%.0f",
					spotBase, pos.Size/factor, pos.Size, pos.EntryPrice/factor, pos.EntryPrice, factor)
				pos.Size /= factor
				pos.EntryPrice /= factor
			}
			return pos, nil
		}
	}

	return nil, nil
}

// GetAllPositions 전체 선물 포지션 조회
func (a *Adapter) GetAllPositions(ctx context.Context) ([]*exchange.Position, error) {
	positions, err := a.client.GetAllPositions()
	if err != nil {
		return nil, err
	}

	var result []*exchange.Position
	for _, p := range positions {
		size, _ := strconv.ParseFloat(p.Size, 64)
		if size <= 0 {
			continue
		}
		entry, _ := strconv.ParseFloat(p.AvgPrice, 64)
		mark, _ := strconv.ParseFloat(p.MarkPrice, 64)
		pnl, _ := strconv.ParseFloat(p.UnrealisedPnl, 64)
		leverage, _ := strconv.Atoi(p.Leverage)

		var liq *float64
		var rawLiq string
		if json.Unmarshal(p.LiqPrice, &rawLiq) == nil {
			if v, err := strconv.ParseFloat(rawLiq, 64); err == nil && v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
				liq = &v
			}
		}

		side := "long"
		if p.Side == "Sell" {
			side = "short"
		}

		result = append(result, &exchange.Position{
			Symbol:           p.Symbol,
			Side:             side,
			Size:             size,
			EntryPrice:       entry,
			MarkPrice:        mark,
			LiquidationPrice: liq,
			UnrealizedPL:     pnl,
			Leverage:         leverage,
		})
	}

	a.tradFi.Mark("bybit", result, a.loadTradFi)
	return result, nil
}

// instrumentsMaxPages instruments-info 페이지 상한 — linear 는 현재 900여 개(1000개씩 1쪽). 넘으면 커서 순환으로 보고 중단
const instrumentsMaxPages = 20

// loadTradFi linear instruments-info 에서 symbolType 이 주식·ETF·원자재·외환인 심볼 수집
// docs: linear 기본 조회는 Trading/PendingOpen 만 반환 → 상장 전 주식 선물은 status=PreLaunch 로 따로 조회
func (a *Adapter) loadTradFi() (map[string]bool, error) {
	set := map[string]bool{}
	for _, status := range []string{"", "PreLaunch"} {
		cursor := ""
		for page := 0; ; page++ {
			// 커서가 끝없이 이어지면 포지션 조회가 멈춘다 — 실패로 처리해 이전 목록 유지
			if page == instrumentsMaxPages {
				return nil, fmt.Errorf("instruments-info %d쪽 초과 (status=%q)", instrumentsMaxPages, status)
			}
			params := map[string]string{"category": "linear", "limit": "1000"}
			if status != "" {
				params["status"] = status
			}
			if cursor != "" {
				params["cursor"] = cursor
			}
			data, err := a.client.publicRequest("GET", "/v5/market/instruments-info", params)
			if err != nil {
				return nil, err
			}
			var resp struct {
				RetCode int    `json:"retCode"`
				RetMsg  string `json:"retMsg"`
				Result  struct {
					List []struct {
						Symbol     string `json:"symbol"`
						SymbolType string `json:"symbolType"`
					} `json:"list"`
					NextPageCursor string `json:"nextPageCursor"`
				} `json:"result"`
			}
			if err := json.Unmarshal(data, &resp); err != nil {
				return nil, err
			}
			if resp.RetCode != 0 {
				return nil, fmt.Errorf("instruments-info retCode=%d msg=%s", resp.RetCode, resp.RetMsg)
			}
			for _, s := range resp.Result.List {
				switch s.SymbolType {
				case "stock", "ETF", "commodity", "forex":
					set[s.Symbol] = true
				}
			}
			if resp.Result.NextPageCursor == "" {
				break
			}
			cursor = resp.Result.NextPageCursor
		}
	}
	return set, nil
}

// ClosePosition 포지션 청산
// 1000x 토큰: GetPosition에서 /factor된 수량을 다시 *factor하여 선물 수량으로 복원
func (a *Adapter) ClosePosition(symbol string, side exchange.PositionSide) error {
	ctx := context.Background()

	pos, err := a.GetPosition(ctx, symbol)
	if err != nil {
		return err
	}

	if pos == nil || pos.Size == 0 {
		return nil
	}

	orderSide := "Sell"
	if pos.Side == "short" {
		orderSide = "Buy"
	}

	// 1000x 보정: GetPosition에서 /factor된 수량을 선물 수량으로 복원
	closeSize := pos.Size
	factor := exchange.GetScaleFactor("bybit", symbol)
	if factor > 1 {
		closeSize *= factor
		logger.Infof("[1000x] bybit ClosePosition %s: qty=%.8f (factor=%.0f)", symbol, closeSize, factor)
	}

	futSymbol := ResolveFuturesBase(symbol) + "USDT"
	qtyStr := a.formatQty(futSymbol, "linear", closeSize)
	if parsed, _ := strconv.ParseFloat(qtyStr, 64); parsed <= 0 && closeSize > 0 {
		// reduce-only 청산: 잔여가 LOT_SIZE 미만 → stepSize 올림
		cacheKey := futSymbol + ":linear"
		if v, ok := a.qtyStepCache.Load(cacheKey); ok {
			if step := v.(float64); step > 0 {
				decimals := stepToDecimals(step)
				qtyStr = strconv.FormatFloat(step, 'f', decimals, 64)
			}
		}
		if parsed2, _ := strconv.ParseFloat(qtyStr, 64); parsed2 <= 0 {
			if step := a.fetchQtyStep(futSymbol, "linear"); step > 0 {
				a.qtyStepCache.Store(cacheKey, step)
				decimals := stepToDecimals(step)
				qtyStr = strconv.FormatFloat(step, 'f', decimals, 64)
			}
		}
	}

	bybitReq := &OrderRequest{
		Category:    "linear",
		Symbol:      futSymbol,
		Side:        orderSide,
		OrderType:   "Market",
		Qty:         qtyStr,
		ReduceOnly:  true,
		PositionIdx: 0,
	}

	_, err = a.client.PlaceOrder(bybitReq)
	if err != nil && strings.Contains(err.Error(), "position idx not match position mode") {
		return fmt.Errorf("Bybit account in HEDGE mode — please switch to one-way in Bybit UI (Futures > Settings > Position Mode): %w", err)
	}
	return err
}

// ========== LOT_SIZE (qtyStep) 자동 보정 ==========

// truncateQty 수량을 거래소 qtyStep에 맞게 truncate
func (a *Adapter) truncateQty(symbol, category string, qty float64) float64 {
	cacheKey := symbol + ":" + category
	if v, ok := a.qtyStepCache.Load(cacheKey); ok {
		step := v.(float64)
		if step > 0 {
			return math.Floor(qty/step) * step
		}
	}

	step := a.fetchQtyStep(symbol, category)
	if step > 0 {
		a.qtyStepCache.Store(cacheKey, step)
		return math.Floor(qty/step) * step
	}

	return qty
}

// formatQty 수량을 거래소 qtyStep에 맞게 truncate + 소수점 자릿수까지 정확하게 포맷
func (a *Adapter) formatQty(symbol, category string, qty float64) string {
	cacheKey := symbol + ":" + category
	var step float64
	if v, ok := a.qtyStepCache.Load(cacheKey); ok {
		step = v.(float64)
	} else {
		step = a.fetchQtyStep(symbol, category)
		if step > 0 {
			a.qtyStepCache.Store(cacheKey, step)
		}
	}
	if step <= 0 {
		return strconv.FormatFloat(qty, 'f', -1, 64)
	}
	truncated := math.Floor(qty/step) * step
	decimals := stepToDecimals(step)
	return strconv.FormatFloat(truncated, 'f', decimals, 64)
}

// stepToDecimals qtyStep에서 소수점 자릿수 계산
func stepToDecimals(step float64) int {
	s := strconv.FormatFloat(step, 'f', -1, 64)
	if i := strings.Index(s, "."); i >= 0 {
		return len(s) - i - 1
	}
	return 0
}

// fetchQtyStep Bybit V5 instruments-info에서 qtyStep 조회
func (a *Adapter) fetchQtyStep(symbol, category string) float64 {
	data, err := a.client.publicRequest("GET", "/v5/market/instruments-info", map[string]string{
		"category": category,
		"symbol":   symbol,
	})
	if err != nil {
		return 0
	}

	var resp struct {
		RetCode int             `json:"retCode"`
		Result  json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(data, &resp); err != nil || resp.RetCode != 0 {
		return 0
	}

	var result struct {
		List []struct {
			LotSizeFilter struct {
				QtyStep       string `json:"qtyStep"`
				BasePrecision string `json:"basePrecision"`
			} `json:"lotSizeFilter"`
		} `json:"list"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil || len(result.List) == 0 {
		return 0
	}

	raw := result.List[0].LotSizeFilter.QtyStep
	if raw == "" {
		raw = result.List[0].LotSizeFilter.BasePrecision
	}
	step, _ := strconv.ParseFloat(raw, 64)
	return step
}

// GetFundingRate 선물 심볼의 현재 펀딩비 조회 (FundingRateProvider 구현)
// symbol: 코인명 (예: "BTC"), 내부적으로 BTCUSDT로 변환
func (a *Adapter) GetFundingRate(ctx context.Context, symbol string) (float64, error) {
	futSymbol := ResolveFuturesBase(symbol) + "USDT"
	return a.client.GetFundingRate(ctx, futSymbol)
}

// IsUnifiedAccount Bybit UTA(Unified Trading Account)는 현물+선물 통합
func (a *Adapter) IsUnifiedAccount() bool { return true }

// StartPrivateWS Bybit V5 private WS 시작 (비블로킹)
// wallet + position 이벤트 수신 시 onUpdate(), ADL·강제청산 체결(execution) 수신 시 onForced() 호출
func (a *Adapter) StartPrivateWS(ctx context.Context, onUpdate func(), onForced func(symbol, side, kind string, at time.Time)) {
	stream := NewPrivateWS(a.client, onUpdate, onForced)
	stream.Start(ctx)
}

// GetAdditionalBalances 추가 지갑 잔고 조회 (funding, loan 차감)
func (a *Adapter) GetAdditionalBalances(ctx context.Context) (map[string]float64, error) {
	result := make(map[string]float64)

	// Funding 지갑
	fundingUSD, err := a.client.GetFundingWalletBalance()
	if err != nil {
		logger.Warnf("[Bybit] Funding 잔고 조회 실패: %v", err)
	} else if fundingUSD > 0.01 {
		result["funding"] = fundingUSD
	}

	// Loan 부채 (마이너스 처리)
	loanUSD, err := a.client.GetLoanBalance()
	if err != nil {
		logger.Warnf("[Bybit] Loan 잔고 조회 실패: %v", err)
	} else if loanUSD > 0.01 {
		result["loan"] = -loanUSD
	}

	return result, nil
}
