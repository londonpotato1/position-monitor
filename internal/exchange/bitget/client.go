// Package bitget provides Bitget exchange API client
package bitget

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

const (
	BaseURL = "https://api.bitget.com"
)

// Client Bitget REST API 클라이언트
type Client struct {
	apiKey     string
	apiSecret  string
	passphrase string
	client     *http.Client
	connected  bool
}

// NewClient 새 클라이언트 생성
func NewClient(apiKey, apiSecret, passphrase string) *Client {
	return &Client{
		apiKey:     apiKey,
		apiSecret:  apiSecret,
		passphrase: passphrase,
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// Connect 연결 테스트
func (c *Client) Connect(ctx context.Context) error {
	_, err := c.publicRequest("/api/v2/public/time")
	if err != nil {
		return fmt.Errorf("Bitget 연결 실패: %w", err)
	}
	c.connected = true
	return nil
}

// IsConnected 연결 상태 확인
func (c *Client) IsConnected() bool {
	return c.connected
}

// Disconnect 연결 해제
func (c *Client) Disconnect() {
	c.connected = false
}

// sign 서명 생성 (BASE64(HMAC_SHA256(timestamp + method + path + body)))
func (c *Client) sign(timestamp, method, path, body string) string {
	message := timestamp + method + path + body
	h := hmac.New(sha256.New, []byte(c.apiSecret))
	h.Write([]byte(message))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// publicRequest 공개 API 요청
func (c *Client) publicRequest(endpoint string) ([]byte, error) {
	resp, err := c.client.Get(BaseURL + endpoint)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// signedRequest 서명된 API 요청 (ctx 무시 — 발주 POST 등 기존 경로)
func (c *Client) signedRequest(method, endpoint string, body string) ([]byte, error) {
	return c.signedRequestCtx(context.Background(), method, endpoint, body)
}

// signedRequestCtx ctx 가 done 이면 client timeout 을 기다리지 않고 반환 (주문 상태조회 전용)
func (c *Client) signedRequestCtx(ctx context.Context, method, endpoint string, body string) ([]byte, error) {
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	signature := c.sign(timestamp, method, endpoint, body)

	var req *http.Request
	var err error

	if method == "GET" {
		req, err = http.NewRequestWithContext(ctx, method, BaseURL+endpoint, nil)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, BaseURL+endpoint, strings.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	if err != nil {
		return nil, err
	}

	req.Header.Set("ACCESS-KEY", c.apiKey)
	req.Header.Set("ACCESS-SIGN", signature)
	req.Header.Set("ACCESS-TIMESTAMP", timestamp)
	req.Header.Set("ACCESS-PASSPHRASE", c.passphrase)
	req.Header.Set("locale", "en-US")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	return data, nil
}

// APIResponse Bitget 공통 응답
type APIResponse struct {
	Code string          `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

func (r *APIResponse) IsSuccess() bool {
	return r.Code == "00000"
}

// limitForce limit 주문의 TimeInForce → Bitget force (G1: spot/mix 공통 gtc, ioc, fok).
// 미지원 값은 발주 전 에러.
func limitForce(tif string) (string, error) {
	switch tif {
	case "", exchange.TimeInForceGTC:
		return "gtc", nil
	case exchange.TimeInForceIOC:
		return "ioc", nil
	case exchange.TimeInForceFOK:
		return "fok", nil
	}
	return "", fmt.Errorf("unsupported TimeInForce: %q", tif)
}

// ========== 현물 API ==========

// GetSpotTicker 현물 티커 조회
func (c *Client) GetSpotTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	endpoint := "/api/v2/spot/market/tickers?symbol=" + symbol

	data, err := c.publicRequest(endpoint)
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	if !resp.IsSuccess() {
		return nil, fmt.Errorf("API 오류: %s", resp.Msg)
	}

	var tickers []struct {
		Symbol    string `json:"symbol"`
		LastPr    string `json:"lastPr"`
		BidPr     string `json:"bidPr"`
		AskPr     string `json:"askPr"`
		BaseVol   string `json:"baseVolume"`
		Change24h string `json:"change24h"`
	}
	if err := json.Unmarshal(resp.Data, &tickers); err != nil {
		return nil, err
	}

	if len(tickers) == 0 {
		return nil, fmt.Errorf("티커를 찾을 수 없음: %s", symbol)
	}

	t := tickers[0]
	price, _ := strconv.ParseFloat(t.LastPr, 64)
	bid, _ := strconv.ParseFloat(t.BidPr, 64)
	ask, _ := strconv.ParseFloat(t.AskPr, 64)
	volume, _ := strconv.ParseFloat(t.BaseVol, 64)
	change, _ := strconv.ParseFloat(t.Change24h, 64)

	return &exchange.Ticker{
		Symbol:    t.Symbol,
		Price:     price,
		Bid:       bid,
		Ask:       ask,
		Volume24h: volume,
		Change24h: change * 100,
		Timestamp: time.Now(),
	}, nil
}

// GetSpotOrderbook 현물 오더북 조회
func (c *Client) GetSpotOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	endpoint := "/api/v2/spot/market/orderbook?symbol=" + symbol + "&limit=20"

	data, err := c.publicRequest(endpoint)
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	if !resp.IsSuccess() {
		return nil, fmt.Errorf("API 오류: %s", resp.Msg)
	}

	var result struct {
		Bids [][]string `json:"bids"`
		Asks [][]string `json:"asks"`
	}
	if err := json.Unmarshal(resp.Data, &result); err != nil {
		return nil, err
	}

	ob := &exchange.Orderbook{
		Symbol:    symbol,
		Timestamp: time.Now(),
	}
	ob.UpdatedAt = time.Now()

	for _, bid := range result.Bids {
		if len(bid) >= 2 {
			price, _ := strconv.ParseFloat(bid[0], 64)
			qty, _ := strconv.ParseFloat(bid[1], 64)
			ob.Bids = append(ob.Bids, exchange.OrderbookEntry{Price: price, Quantity: qty})
		}
	}

	for _, ask := range result.Asks {
		if len(ask) >= 2 {
			price, _ := strconv.ParseFloat(ask[0], 64)
			qty, _ := strconv.ParseFloat(ask[1], 64)
			ob.Asks = append(ob.Asks, exchange.OrderbookEntry{Price: price, Quantity: qty})
		}
	}

	return ob, nil
}

// GetSpotBalance 현물 잔고 조회
func (c *Client) GetSpotBalance(ctx context.Context, currency string) (*exchange.Balance, error) {
	endpoint := "/api/v2/spot/account/assets"
	if currency != "" {
		endpoint += "?coin=" + currency
	}

	data, err := c.signedRequest("GET", endpoint, "")
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	if !resp.IsSuccess() {
		return nil, fmt.Errorf("API 오류: %s", resp.Msg)
	}

	var assets []struct {
		Coin      string `json:"coin"`
		Available string `json:"available"`
		Frozen    string `json:"frozen"`
	}
	if err := json.Unmarshal(resp.Data, &assets); err != nil {
		return nil, err
	}

	for _, a := range assets {
		if a.Coin == currency {
			free, _ := strconv.ParseFloat(a.Available, 64)
			frozen, _ := strconv.ParseFloat(a.Frozen, 64)
			return &exchange.Balance{
				Currency: a.Coin,
				Free:     free,
				Used:     frozen,
				Total:    free + frozen,
			}, nil
		}
	}

	return &exchange.Balance{Currency: currency}, nil
}

// PlaceSpotOrder 현물 주문
func (c *Client) PlaceSpotOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	orderType := "limit"
	if req.OrderType == exchange.OrderTypeMarket {
		orderType = "market"
	}

	orderSize := req.Amount
	if req.OrderType == exchange.OrderTypeMarket && strings.ToLower(req.Side) == "buy" {
		ticker, err := c.GetSpotTicker(ctx, req.Symbol)
		if err != nil {
			return &exchange.OrderResult{Success: false, Message: "시장가 매수 가격 조회 실패: " + err.Error()}, err
		}
		orderSize = req.Amount * ticker.Price * 1.02
		log.Printf("[Bitget] 시장가 매수 변환: 수량 %.6f -> USDT %.4f (가격 %.4f x 1.02)", req.Amount, orderSize, ticker.Price)
	}

	orderReq := map[string]interface{}{
		"symbol":    req.Symbol,
		"side":      strings.ToLower(req.Side),
		"orderType": orderType,
		"size":      strconv.FormatFloat(orderSize, 'f', -1, 64),
		"force":     "gtc", // G1: 필수 필드지만 market 에는 무효 — limit 만 아래에서 매핑
	}

	if req.OrderType == exchange.OrderTypeLimit {
		force, err := limitForce(req.TimeInForce)
		if err != nil {
			return &exchange.OrderResult{Success: false, Message: err.Error()}, err
		}
		orderReq["price"] = strconv.FormatFloat(req.Price, 'f', -1, 64)
		orderReq["force"] = force
	}

	body, _ := json.Marshal(orderReq)
	data, err := c.signedRequest("POST", "/api/v2/spot/trade/place-order", string(body))
	if err != nil {
		return &exchange.OrderResult{Success: false, Message: err.Error()}, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return &exchange.OrderResult{Success: false, Message: err.Error()}, err
	}

	if !resp.IsSuccess() {
		return &exchange.OrderResult{Success: false, Message: resp.Msg}, fmt.Errorf("%s", resp.Msg)
	}

	var result struct {
		OrderID   string `json:"orderId"`
		ClientOId string `json:"clientOid"`
	}
	if err := json.Unmarshal(resp.Data, &result); err != nil {
		return &exchange.OrderResult{Success: false, Message: err.Error()}, err
	}

	return &exchange.OrderResult{
		Success: true,
		OrderID: result.OrderID,
		Symbol:  req.Symbol,
		Side:    req.Side,
		Amount:  req.Amount,
		Price:   req.Price,
	}, nil
}

// getSpotOrderFill GET /api/v2/spot/trade/orderInfo (ctx-aware). data 는 배열 — 비어 있으면 status "" (not found).
// baseVolume = 체결 수량 (base coin), priceAvg = 체결 평균가.
func (c *Client) getSpotOrderFill(ctx context.Context, orderID string) (status string, filled, avgPrice float64, err error) {
	data, err := c.signedRequestCtx(ctx, "GET", "/api/v2/spot/trade/orderInfo?orderId="+orderID, "")
	if err != nil {
		return "", 0, 0, err
	}
	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", 0, 0, err
	}
	if !resp.IsSuccess() {
		return "", 0, 0, fmt.Errorf("API 오류: %s", resp.Msg)
	}
	var orders []struct {
		Status     string `json:"status"`
		PriceAvg   string `json:"priceAvg"`
		BaseVolume string `json:"baseVolume"`
	}
	if err := json.Unmarshal(resp.Data, &orders); err != nil || len(orders) == 0 {
		return "", 0, 0, err
	}
	o := orders[0]
	if filled, err = strconv.ParseFloat(o.BaseVolume, 64); err != nil {
		return "", 0, 0, fmt.Errorf("baseVolume 파싱 실패: %q", o.BaseVolume)
	}
	avgPrice, _ = strconv.ParseFloat(o.PriceAvg, 64)
	return o.Status, filled, avgPrice, nil
}

// ========== 선물 API ==========

// GetFuturesTicker 선물 티커 조회
func (c *Client) GetFuturesTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	endpoint := "/api/v2/mix/market/ticker?productType=USDT-FUTURES&symbol=" + symbol

	data, err := c.publicRequest(endpoint)
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	if !resp.IsSuccess() {
		return nil, fmt.Errorf("API 오류: %s", resp.Msg)
	}

	var tickers []struct {
		Symbol    string `json:"symbol"`
		LastPr    string `json:"lastPr"`
		BidPr     string `json:"bidPr"`
		AskPr     string `json:"askPr"`
		BaseVol   string `json:"baseVolume"`
		Change24h string `json:"change24h"`
	}
	if err := json.Unmarshal(resp.Data, &tickers); err != nil {
		return nil, err
	}

	if len(tickers) == 0 {
		return nil, fmt.Errorf("티커를 찾을 수 없음: %s", symbol)
	}

	t := tickers[0]
	price, _ := strconv.ParseFloat(t.LastPr, 64)
	bid, _ := strconv.ParseFloat(t.BidPr, 64)
	ask, _ := strconv.ParseFloat(t.AskPr, 64)
	volume, _ := strconv.ParseFloat(t.BaseVol, 64)
	change, _ := strconv.ParseFloat(t.Change24h, 64)

	return &exchange.Ticker{
		Symbol:    t.Symbol,
		Price:     price,
		Bid:       bid,
		Ask:       ask,
		Volume24h: volume,
		Change24h: change * 100,
		Timestamp: time.Now(),
	}, nil
}

// GetFuturesOrderbook 선물 오더북 조회
func (c *Client) GetFuturesOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	endpoint := "/api/v2/mix/market/depth?productType=USDT-FUTURES&symbol=" + symbol + "&limit=20"

	data, err := c.publicRequest(endpoint)
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	if !resp.IsSuccess() {
		return nil, fmt.Errorf("API 오류: %s", resp.Msg)
	}

	var result struct {
		Bids [][]string `json:"bids"`
		Asks [][]string `json:"asks"`
	}
	if err := json.Unmarshal(resp.Data, &result); err != nil {
		return nil, err
	}

	ob := &exchange.Orderbook{
		Symbol:    symbol,
		Timestamp: time.Now(),
	}
	ob.UpdatedAt = time.Now()

	for _, bid := range result.Bids {
		if len(bid) >= 2 {
			price, _ := strconv.ParseFloat(bid[0], 64)
			qty, _ := strconv.ParseFloat(bid[1], 64)
			ob.Bids = append(ob.Bids, exchange.OrderbookEntry{Price: price, Quantity: qty})
		}
	}

	for _, ask := range result.Asks {
		if len(ask) >= 2 {
			price, _ := strconv.ParseFloat(ask[0], 64)
			qty, _ := strconv.ParseFloat(ask[1], 64)
			ob.Asks = append(ob.Asks, exchange.OrderbookEntry{Price: price, Quantity: qty})
		}
	}

	return ob, nil
}

// GetFuturesBalance 선물 USDT 잔고 조회
func (c *Client) GetFuturesBalance(ctx context.Context) (*exchange.Balance, error) {
	endpoint := "/api/v2/mix/account/account?productType=USDT-FUTURES&marginCoin=USDT"

	data, err := c.signedRequest("GET", endpoint, "")
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	if !resp.IsSuccess() {
		return nil, fmt.Errorf("API 오류: %s", resp.Msg)
	}

	var result struct {
		MarginCoin string `json:"marginCoin"`
		Available  string `json:"available"`
		Frozen     string `json:"frozen"`
		Equity     string `json:"equity"`
	}
	if err := json.Unmarshal(resp.Data, &result); err != nil {
		return nil, err
	}

	free, _ := strconv.ParseFloat(result.Available, 64)
	frozen, _ := strconv.ParseFloat(result.Frozen, 64)
	total, _ := strconv.ParseFloat(result.Equity, 64)

	return &exchange.Balance{
		Currency: result.MarginCoin,
		Free:     free,
		Used:     frozen,
		Total:    total,
	}, nil
}

// PlaceFuturesOrder 선물 주문 (one-way mode 가정).
// V2 docs: tradeSide 는 hedge-mode 전용. one-way 에서는 reduceOnly: "YES" 로 청산 표기.
func (c *Client) PlaceFuturesOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	orderType := "limit"
	if req.OrderType == exchange.OrderTypeMarket {
		orderType = "market"
	}

	side := strings.ToLower(req.Side)

	orderReq := map[string]interface{}{
		"symbol":      req.Symbol,
		"productType": "USDT-FUTURES",
		"marginMode":  "crossed",
		"marginCoin":  "USDT",
		"side":        side,
		"orderType":   orderType,
		"size":        strconv.FormatFloat(req.Amount, 'f', -1, 64),
	}
	if req.ReduceOnly {
		orderReq["reduceOnly"] = "YES"
	}
	if req.ClientOrderID != "" {
		orderReq["clientOid"] = req.ClientOrderID
	}

	if req.OrderType == exchange.OrderTypeLimit {
		force, err := limitForce(req.TimeInForce)
		if err != nil {
			return &exchange.OrderResult{Success: false, Message: err.Error()}, err
		}
		orderReq["price"] = strconv.FormatFloat(req.Price, 'f', -1, 64)
		orderReq["force"] = force
	}

	body, _ := json.Marshal(orderReq)
	data, err := c.signedRequest("POST", "/api/v2/mix/order/place-order", string(body))
	if err != nil {
		return &exchange.OrderResult{Success: false, Message: err.Error()}, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return &exchange.OrderResult{Success: false, Message: err.Error()}, err
	}

	if !resp.IsSuccess() {
		return &exchange.OrderResult{Success: false, Message: resp.Msg}, fmt.Errorf("%s", resp.Msg)
	}

	var result struct {
		OrderID   string `json:"orderId"`
		ClientOId string `json:"clientOid"`
	}
	if err := json.Unmarshal(resp.Data, &result); err != nil {
		return &exchange.OrderResult{Success: false, Message: err.Error()}, err
	}

	return &exchange.OrderResult{
		Success: true,
		OrderID: result.OrderID,
		Symbol:  req.Symbol,
		Side:    req.Side,
		Amount:  req.Amount,
		Price:   req.Price,
	}, nil
}

// getFuturesOrderFill GET /api/v2/mix/order/detail (ctx-aware). data 는 객체 — 비어 있으면 state "" (not found).
// baseVolume = 체결 수량 (coin), priceAvg = 평균가.
func (c *Client) getFuturesOrderFill(ctx context.Context, symbol, orderID string) (state string, filled, avgPrice float64, err error) {
	endpoint := "/api/v2/mix/order/detail?symbol=" + symbol + "&productType=USDT-FUTURES&orderId=" + orderID
	data, err := c.signedRequestCtx(ctx, "GET", endpoint, "")
	if err != nil {
		return "", 0, 0, err
	}
	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", 0, 0, err
	}
	if !resp.IsSuccess() {
		return "", 0, 0, fmt.Errorf("API 오류: %s", resp.Msg)
	}
	var o struct {
		State      string `json:"state"`
		PriceAvg   string `json:"priceAvg"`
		BaseVolume string `json:"baseVolume"`
	}
	if err := json.Unmarshal(resp.Data, &o); err != nil || o.State == "" {
		return "", 0, 0, err
	}
	if filled, err = strconv.ParseFloat(o.BaseVolume, 64); err != nil {
		return "", 0, 0, fmt.Errorf("baseVolume 파싱 실패: %q", o.BaseVolume)
	}
	avgPrice, _ = strconv.ParseFloat(o.PriceAvg, 64)
	return o.State, filled, avgPrice, nil
}

// GetPosition 선물 포지션 조회
func (c *Client) GetPosition(ctx context.Context, symbol string) (*exchange.Position, error) {
	endpoint := "/api/v2/mix/position/single-position?productType=USDT-FUTURES&symbol=" + symbol

	data, err := c.signedRequest("GET", endpoint, "")
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	if !resp.IsSuccess() {
		return nil, fmt.Errorf("API 오류: %s", resp.Msg)
	}

	var positions []struct {
		Symbol       string `json:"symbol"`
		HoldSide     string `json:"holdSide"`
		Total        string `json:"total"`
		OpenPriceAvg string `json:"openPriceAvg"`
		MarkPrice    string `json:"markPrice"`
		UnrealisedPL string `json:"unrealisedPL"`
		Leverage     string `json:"leverage"`
	}
	if err := json.Unmarshal(resp.Data, &positions); err != nil {
		return nil, err
	}

	if len(positions) == 0 {
		return &exchange.Position{Symbol: symbol}, nil
	}

	p := positions[0]
	size, _ := strconv.ParseFloat(p.Total, 64)
	entryPrice, _ := strconv.ParseFloat(p.OpenPriceAvg, 64)
	markPrice, _ := strconv.ParseFloat(p.MarkPrice, 64)
	unrealizedPL, _ := strconv.ParseFloat(p.UnrealisedPL, 64)
	leverage, _ := strconv.Atoi(p.Leverage)

	return &exchange.Position{
		Symbol:       p.Symbol,
		Side:         p.HoldSide,
		Size:         size,
		EntryPrice:   entryPrice,
		MarkPrice:    markPrice,
		UnrealizedPL: unrealizedPL,
		Leverage:     leverage,
	}, nil
}

// GetAllPositions USDT-M 선물 전체 포지션 조회
func (c *Client) GetAllPositions(ctx context.Context) ([]*exchange.Position, error) {
	endpoint := "/api/v2/mix/position/all-position?productType=USDT-FUTURES&marginCoin=USDT"

	data, err := c.signedRequest("GET", endpoint, "")
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	if !resp.IsSuccess() {
		return nil, fmt.Errorf("포지션 조회 실패: %s", resp.Msg)
	}

	var items []struct {
		Symbol           string          `json:"symbol"`
		HoldSide         string          `json:"holdSide"`
		Total            string          `json:"total"`
		OpenPriceAvg     string          `json:"openPriceAvg"`
		MarkPrice        string          `json:"markPrice"`
		UnrealisedPL     string          `json:"unrealisedPL"`
		Leverage         string          `json:"leverage"`
		LiquidationPrice json.RawMessage `json:"liquidationPrice"`
	}
	if err := json.Unmarshal(resp.Data, &items); err != nil {
		return nil, err
	}

	var positions []*exchange.Position
	for _, item := range items {
		size, _ := strconv.ParseFloat(item.Total, 64)
		if size <= 0 {
			continue
		}
		entryPrice, _ := strconv.ParseFloat(item.OpenPriceAvg, 64)
		markPrice, _ := strconv.ParseFloat(item.MarkPrice, 64)
		unrealizedPL, _ := strconv.ParseFloat(item.UnrealisedPL, 64)
		leverage, _ := strconv.Atoi(item.Leverage)

		// docs: liquidationPrice <= 0 이면 청산가 없음 → nil
		var liquidationPrice *float64
		var rawLiquidation string
		if json.Unmarshal(item.LiquidationPrice, &rawLiquidation) == nil {
			if price, err := strconv.ParseFloat(rawLiquidation, 64); err == nil && price > 0 && !math.IsNaN(price) && !math.IsInf(price, 0) {
				liquidationPrice = &price
			}
		}

		positions = append(positions, &exchange.Position{
			Symbol:           item.Symbol,
			Side:             item.HoldSide,
			Size:             size,
			EntryPrice:       entryPrice,
			MarkPrice:        markPrice,
			UnrealizedPL:     unrealizedPL,
			Leverage:         leverage,
			LiquidationPrice: liquidationPrice,
		})
	}

	return positions, nil
}

// GetAllBalances 전체 잔고 조회
func (c *Client) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	result := make(map[string]*exchange.Balance)

	endpoint := "/api/v2/spot/account/assets"
	data, err := c.signedRequest("GET", endpoint, "")
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	if !resp.IsSuccess() {
		return nil, fmt.Errorf("잔고 조회 실패: %s", resp.Msg)
	}

	var assets []struct {
		Coin      string `json:"coin"`
		Available string `json:"available"`
		Frozen    string `json:"frozen"`
	}
	if err := json.Unmarshal(resp.Data, &assets); err != nil {
		return nil, err
	}

	for _, a := range assets {
		free, _ := strconv.ParseFloat(a.Available, 64)
		frozen, _ := strconv.ParseFloat(a.Frozen, 64)
		total := free + frozen

		if total > 0 {
			result[a.Coin] = &exchange.Balance{
				Currency: a.Coin,
				Free:     free,
				Used:     frozen,
				Total:    total,
			}
		}
	}

	return result, nil
}
