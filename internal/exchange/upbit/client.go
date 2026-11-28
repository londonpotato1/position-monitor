// Package upbit provides Upbit exchange REST API client.
// 업비트 REST 클라이언트 - KRW 마켓 거래 전용
package upbit

import (
	"bytes"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/londonpotato1/position-monitor/internal/exchange"
)

const (
	BaseURL = "https://api.upbit.com/v1"
)

// Client 업비트 REST 클라이언트
type Client struct {
	accessKey string
	secretKey string
	client    *http.Client
}

// NewClient 새 클라이언트 생성
func NewClient(accessKey, secretKey string) *Client {
	return &Client{
		accessKey: accessKey,
		secretKey: secretKey,
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// generateToken JWT 토큰 생성
func (c *Client) generateToken(queryHash string) (string, error) {
	claims := jwt.MapClaims{
		"access_key": c.accessKey,
		"nonce":      uuid.New().String(),
	}

	if queryHash != "" {
		claims["query_hash"] = queryHash
		claims["query_hash_alg"] = "SHA512"
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(c.secretKey))
}

// hashQuery 쿼리 해시 생성
func hashQuery(query string) string {
	hash := sha512.Sum512([]byte(query))
	return hex.EncodeToString(hash[:])
}

// request HTTP 요청
func (c *Client) request(method, endpoint string, params map[string]string, body interface{}) ([]byte, error) {
	reqURL := BaseURL + endpoint

	var queryString string
	if len(params) > 0 {
		values := url.Values{}
		for k, v := range params {
			values.Add(k, v)
		}
		queryString = values.Encode()
		if method == "GET" {
			reqURL += "?" + queryString
		}
	}

	var reqBody io.Reader
	if body != nil {
		jsonBody, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reqBody = bytes.NewBuffer(jsonBody)
		queryString = string(jsonBody)
	}

	req, err := http.NewRequest(method, reqURL, reqBody)
	if err != nil {
		return nil, err
	}

	// JWT 토큰 생성
	var token string
	if queryString != "" {
		token, err = c.generateToken(hashQuery(queryString))
	} else {
		token, err = c.generateToken("")
	}
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("API 오류 (%d): %s", resp.StatusCode, string(respBody))
	}

	return respBody, nil
}

// AccountResponse 계좌 정보 응답
type AccountResponse struct {
	Currency            string `json:"currency"`
	Balance             string `json:"balance"`
	Locked              string `json:"locked"`
	AvgBuyPrice         string `json:"avg_buy_price"`
	AvgBuyPriceModified bool   `json:"avg_buy_price_modified"`
	UnitCurrency        string `json:"unit_currency"`
}

// GetAccounts 계좌 조회
func (c *Client) GetAccounts() ([]AccountResponse, error) {
	data, err := c.request("GET", "/accounts", nil, nil)
	if err != nil {
		return nil, err
	}

	var accounts []AccountResponse
	if err := json.Unmarshal(data, &accounts); err != nil {
		return nil, err
	}

	return accounts, nil
}

// OrderRequest 주문 요청
type OrderRequest struct {
	Market  string `json:"market"`
	Side    string `json:"side"`     // bid (매수) or ask (매도)
	Volume  string `json:"volume"`   // 수량
	Price   string `json:"price"`    // 가격 (limit만)
	OrdType string `json:"ord_type"` // limit, price, market
}

// Trade 개별 체결 내역
type Trade struct {
	Price  string `json:"price"`
	Volume string `json:"volume"`
	Funds  string `json:"funds"`
	Side   string `json:"side"`
}

// OrderResponse 주문 응답
type OrderResponse struct {
	UUID            string  `json:"uuid"`
	Side            string  `json:"side"`
	OrdType         string  `json:"ord_type"`
	Price           string  `json:"price"`
	AvgPrice        string  `json:"avg_price"`
	State           string  `json:"state"`
	Market          string  `json:"market"`
	CreatedAt       string  `json:"created_at"`
	Volume          string  `json:"volume"`
	RemainingVolume string  `json:"remaining_volume"`
	ExecutedVolume  string  `json:"executed_volume"`
	PaidFee         string  `json:"paid_fee"`
	TradesCount     int     `json:"trades_count"`
	Trades          []Trade `json:"trades"`
}

// PlaceOrder 주문
func (c *Client) PlaceOrder(market, side, volume, price, ordType string) (*OrderResponse, error) {
	params := map[string]string{
		"market":   market,
		"side":     side,
		"ord_type": ordType,
	}

	switch ordType {
	case "limit":
		params["volume"] = volume
		params["price"] = price
	case "price":
		// 시장가 매수: price만 전송 (KRW 금액)
		params["price"] = price
	case "market":
		// 시장가 매도: volume만 전송
		params["volume"] = volume
	}

	// 쿼리스트링 생성
	values := url.Values{}
	for k, v := range params {
		values.Add(k, v)
	}
	queryString := values.Encode()

	// JWT 생성
	token, err := c.generateToken(hashQuery(queryString))
	if err != nil {
		return nil, err
	}

	// 요청
	reqURL := BaseURL + "/orders?" + queryString
	req, err := http.NewRequest("POST", reqURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("주문 오류 (%d): %s", resp.StatusCode, string(body))
	}

	var order OrderResponse
	if err := json.Unmarshal(body, &order); err != nil {
		return nil, err
	}

	return &order, nil
}

// GetOrder 주문 조회
func (c *Client) GetOrder(uuid string) (*OrderResponse, error) {
	params := map[string]string{"uuid": uuid}
	data, err := c.request("GET", "/order", params, nil)
	if err != nil {
		return nil, err
	}

	var order OrderResponse
	if err := json.Unmarshal(data, &order); err != nil {
		return nil, err
	}

	return &order, nil
}

// CancelOrder 주문 취소
func (c *Client) CancelOrder(orderUUID string) (*OrderResponse, error) {
	values := url.Values{}
	values.Add("uuid", orderUUID)
	queryString := values.Encode()

	token, err := c.generateToken(hashQuery(queryString))
	if err != nil {
		return nil, err
	}

	reqURL := BaseURL + "/order?" + queryString
	req, err := http.NewRequest("DELETE", reqURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("취소 오류 (%d): %s", resp.StatusCode, string(body))
	}

	var order OrderResponse
	if err := json.Unmarshal(body, &order); err != nil {
		return nil, err
	}

	return &order, nil
}

// TickerResponse 현재가 응답
type TickerResponse struct {
	Market            string  `json:"market"`
	TradePrice        float64 `json:"trade_price"`
	OpeningPrice      float64 `json:"opening_price"`
	HighPrice         float64 `json:"high_price"`
	LowPrice          float64 `json:"low_price"`
	PrevClosingPrice  float64 `json:"prev_closing_price"`
	Change            string  `json:"change"`
	ChangePrice       float64 `json:"change_price"`
	ChangeRate        float64 `json:"change_rate"`
	SignedChangePrice float64 `json:"signed_change_price"`
	SignedChangeRate  float64 `json:"signed_change_rate"`
	TradeVolume       float64 `json:"trade_volume"`
	AccTradePrice     float64 `json:"acc_trade_price"`
	AccTradePrice24h  float64 `json:"acc_trade_price_24h"`
	AccTradeVolume    float64 `json:"acc_trade_volume"`
	AccTradeVolume24h float64 `json:"acc_trade_volume_24h"`
	Timestamp         int64   `json:"timestamp"`
}

// GetTicker 현재가 조회
func (c *Client) GetTicker(markets string) ([]TickerResponse, error) {
	reqURL := BaseURL + "/ticker?markets=" + markets

	resp, err := c.client.Get(reqURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var tickers []TickerResponse
	if err := json.Unmarshal(body, &tickers); err != nil {
		return nil, err
	}

	return tickers, nil
}

// GetTickers 다중 심볼 현재가 조회
func (c *Client) GetTickers(symbols []string) ([]TickerResponse, error) {
	if len(symbols) == 0 {
		return []TickerResponse{}, nil
	}

	markets := ""
	for i, symbol := range symbols {
		if i > 0 {
			markets += ","
		}
		markets += "KRW-" + symbol
	}

	return c.GetTicker(markets)
}

// MarketResponse 마켓 정보 응답
type MarketResponse struct {
	Market      string `json:"market"`
	KoreanName  string `json:"korean_name"`
	EnglishName string `json:"english_name"`
}

// GetMarkets KRW 마켓 목록 조회
func (c *Client) GetMarkets() ([]MarketResponse, error) {
	reqURL := BaseURL + "/market/all"

	resp, err := c.client.Get(reqURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var allMarkets []MarketResponse
	if err := json.Unmarshal(body, &allMarkets); err != nil {
		return nil, err
	}

	// KRW 마켓만 필터링
	var krwMarkets []MarketResponse
	for _, m := range allMarkets {
		if len(m.Market) > 4 && m.Market[:4] == "KRW-" {
			krwMarkets = append(krwMarkets, m)
		}
	}

	return krwMarkets, nil
}

// GetOrdersChance 주문 가능 정보 조회
func (c *Client) GetOrdersChance(market string) (*exchange.MarketOrderSupport, error) {
	params := map[string]string{"market": market}
	data, err := c.request("GET", "/orders/chance", params, nil)
	if err != nil {
		return nil, err
	}

	var resp struct {
		Market struct {
			BidTypes []string `json:"bid_types"`
			AskTypes []string `json:"ask_types"`
		} `json:"market"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}

	result := &exchange.MarketOrderSupport{}
	for _, t := range resp.Market.BidTypes {
		if t == "price" {
			result.BidMarketOrder = true
		}
	}
	for _, t := range resp.Market.AskTypes {
		if t == "market" {
			result.AskMarketOrder = true
		}
	}
	return result, nil
}
