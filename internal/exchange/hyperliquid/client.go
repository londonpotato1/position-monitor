// Package hyperliquid provides Hyperliquid DEX API client
// Hyperliquid는 Arbitrum 기반의 탈중앙화 선물 거래소 (현물 없음)
package hyperliquid

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"log"
	stdmath "math"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"

	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
)

const (
	MainnetURL = "https://api.hyperliquid.xyz"
	TestnetURL = "https://api.hyperliquid-testnet.xyz"
)

// Client Hyperliquid REST API 클라이언트
type Client struct {
	privateKey *ecdsa.PrivateKey
	address    string // wallet address (from privateKey or explicitly set)
	baseURL    string
	client     *http.Client
	connected  atomic.Bool
	metaCache  map[string]AssetMeta // coin -> meta
	isTestnet  bool
}

// AssetMeta 자산 메타 정보
type AssetMeta struct {
	Name         string
	Index        int // universe 배열에서의 인덱스 (asset index)
	SzDecimals   int
	MaxLeverage  int
	OnlyIsolated bool   // 프리마켓 여부 (또는 HIP-3)
	IsHIP3       bool   // HIP-3 (builder-deployed perp) 마켓 여부
	DeployerCoin string // 원본 "deployer:COIN" 형식 (HIP-3만)
	TokenIndex   int    // spotMeta의 token index (HIP-3만, asset = 10000 + TokenIndex)
}

// NewClient 새 클라이언트 생성
// walletAddress: 지갑 주소 (선택, 빈 문자열이면 privateKey에서 추출)
// privateKey: 이더리움 개인키 (0x 접두사 포함 또는 미포함)
// testnet: true면 테스트넷 사용
func NewClient(walletAddress string, privateKey string, testnet bool) (*Client, error) {
	// 0x 접두사 제거
	privateKey = strings.TrimPrefix(privateKey, "0x")

	// 개인키 파싱
	privKey, err := crypto.HexToECDSA(privateKey)
	if err != nil {
		return nil, fmt.Errorf("개인키 파싱 실패: %w", err)
	}

	// 지갑 주소: 명시적으로 주어지면 사용, 아니면 privateKey에서 추출.
	// .env 값은 "주소1,주소2" 형태일 수 있고 조회 API 는 주소 하나만 받으므로 첫 주소만 쓴다.
	address, _, _ := strings.Cut(walletAddress, ",")
	address = strings.TrimSpace(address)
	if address == "" {
		address = crypto.PubkeyToAddress(privKey.PublicKey).Hex()
	}

	baseURL := MainnetURL
	if testnet {
		baseURL = TestnetURL
	}

	return &Client{
		privateKey: privKey,
		address:    address,
		baseURL:    baseURL,
		isTestnet:  testnet,
		client: &http.Client{
			Timeout: 15 * time.Second,
		},
		metaCache: make(map[string]AssetMeta),
	}, nil
}

// Connect 연결 및 메타 정보 로드
func (c *Client) Connect(ctx context.Context) error {
	// 메타 정보 로드
	if err := c.loadMeta(); err != nil {
		return fmt.Errorf("Hyperliquid 연결 실패: %w", err)
	}
	c.connected.Store(true)
	return nil
}

// IsConnected 연결 상태 확인
func (c *Client) IsConnected() bool {
	return c.connected.Load()
}

// loadMeta 메타 정보 로드 (네이티브 perps + HIP-3 builder-deployed perps)
func (c *Client) loadMeta() error {
	// 1. 네이티브 perps 메타 로드
	resp, err := c.infoRequest(map[string]interface{}{
		"type": "meta",
	})
	if err != nil {
		return err
	}

	var meta struct {
		Universe []struct {
			Name         string `json:"name"`
			SzDecimals   int    `json:"szDecimals"`
			MaxLeverage  int    `json:"maxLeverage"`
			OnlyIsolated bool   `json:"onlyIsolated"`
		} `json:"universe"`
	}
	if err := json.Unmarshal(resp, &meta); err != nil {
		return err
	}

	// universe 배열 순서가 곧 asset index
	for i, asset := range meta.Universe {
		c.metaCache[asset.Name] = AssetMeta{
			Name:         asset.Name,
			Index:        i,
			SzDecimals:   asset.SzDecimals,
			MaxLeverage:  asset.MaxLeverage,
			OnlyIsolated: asset.OnlyIsolated,
		}
	}

	// 2. HIP-3 (builder-deployed perps) 로드 — 실패해도 네이티브 마켓은 정상 작동.
	// #C3 fix: 기존 `_ = err`는 silent drop. HIP-3 메타 로드 실패는 해당 perp 심볼 청산 시
	// 잘못된 marketIndex 사용 위험 → 최소 Warn 로그로 visible 처리.
	if err := c.loadHIP3Meta(); err != nil {
		log.Printf("[WARN] Hyperliquid HIP3 메타 로드 실패 — 네이티브 마켓만 사용, HIP-3 perp 청산 시 잘못된 인덱스 위험: %v", err)
	}

	return nil
}

// loadHIP3Meta HIP-3 builder-deployed perps 메타 정보 로드
func (c *Client) loadHIP3Meta() error {
	// 1. allMids 조회하여 HIP-3 마켓 인덱스 수집 ("@숫자" 형식)
	midsResp, err := c.infoRequest(map[string]interface{}{
		"type": "allMids",
	})
	if err != nil {
		return fmt.Errorf("allMids 조회 실패: %w", err)
	}

	var allMids map[string]string
	if err := json.Unmarshal(midsResp, &allMids); err != nil {
		return fmt.Errorf("allMids 파싱 실패: %w", err)
	}

	// "@숫자" 형식 키 수집 = HIP-3 마켓
	hip3Indices := make(map[int]string) // spotTokenIndex -> midPrice
	for coin, price := range allMids {
		if strings.HasPrefix(coin, "@") {
			idxStr := coin[1:]
			idx, err := strconv.Atoi(idxStr)
			if err == nil {
				hip3Indices[idx] = price
			}
		}
	}

	if len(hip3Indices) == 0 {
		return nil
	}

	// 2. spotMeta 조회하여 토큰 정보 매핑
	spotResp, err := c.infoRequest(map[string]interface{}{
		"type": "spotMeta",
	})
	if err != nil {
		return fmt.Errorf("spotMeta 조회 실패: %w", err)
	}

	var spotMeta struct {
		Tokens []struct {
			Name       string `json:"name"`
			SzDecimals int    `json:"szDecimals"`
			Index      int    `json:"index"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(spotResp, &spotMeta); err != nil {
		return fmt.Errorf("spotMeta 파싱 실패: %w", err)
	}

	type spotTokenInfo struct {
		Name       string
		SzDecimals int
		Index      int
	}
	indexMap := make(map[int]spotTokenInfo)
	for _, token := range spotMeta.Tokens {
		indexMap[token.Index] = spotTokenInfo{
			Name:       token.Name,
			SzDecimals: token.SzDecimals,
			Index:      token.Index,
		}
	}

	// 3. HIP-3 마켓을 metaCache에 추가
	for idx := range hip3Indices {
		tokenInfo, ok := indexMap[idx]
		if !ok {
			continue
		}

		knownDeployers := []string{"xyz"}
		deployerCoin := ""
		for _, deployer := range knownDeployers {
			candidate := deployer + ":" + tokenInfo.Name
			deployerCoin = candidate
			break
		}

		if deployerCoin == "" {
			deployerCoin = tokenInfo.Name
		}

		c.metaCache[deployerCoin] = AssetMeta{
			Name:         tokenInfo.Name,
			Index:        10000 + idx,
			SzDecimals:   tokenInfo.SzDecimals,
			MaxLeverage:  20,
			OnlyIsolated: true,
			IsHIP3:       true,
			DeployerCoin: deployerCoin,
			TokenIndex:   idx,
		}
	}

	return nil
}

// infoRequest Info API 요청 (서명 불필요)
func (c *Client) infoRequest(payload map[string]interface{}) ([]byte, error) {
	body, _ := json.Marshal(payload)

	req, err := http.NewRequest("POST", c.baseURL+"/info", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err = io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("API error %d: %s", resp.StatusCode, string(body))
	}

	return body, nil
}

// ========== EIP-712 서명 ==========

// signAction EIP-712 Typed Data 서명
func (c *Client) signAction(action map[string]interface{}, nonce int64) (map[string]interface{}, error) {
	actionJSON, err := json.Marshal(action)
	if err != nil {
		return nil, fmt.Errorf("action JSON 직렬화 실패: %w", err)
	}

	// 체인 설정
	chainID := int64(42161) // Arbitrum mainnet
	chainName := "Mainnet"
	primaryType := "HyperliquidTransaction:Mainnet"
	if c.isTestnet {
		chainID = 421614
		chainName = "Testnet"
		primaryType = "HyperliquidTransaction:Testnet"
	}

	// EIP-712 TypedData 구성
	typedData := apitypes.TypedData{
		Types: apitypes.Types{
			"EIP712Domain": []apitypes.Type{
				{Name: "name", Type: "string"},
				{Name: "version", Type: "string"},
				{Name: "chainId", Type: "uint256"},
				{Name: "verifyingContract", Type: "address"},
			},
			primaryType: []apitypes.Type{
				{Name: "action", Type: "string"},
				{Name: "nonce", Type: "uint64"},
				{Name: "signatureChainId", Type: "uint64"},
				{Name: "hyperliquidChain", Type: "string"},
			},
		},
		PrimaryType: primaryType,
		Domain: apitypes.TypedDataDomain{
			Name:              "Exchange",
			Version:           "1",
			ChainId:           (*math.HexOrDecimal256)(big.NewInt(chainID)),
			VerifyingContract: "0x0000000000000000000000000000000000000000",
		},
		Message: apitypes.TypedDataMessage{
			"action":           string(actionJSON),
			"nonce":            fmt.Sprintf("%d", nonce),
			"signatureChainId": fmt.Sprintf("%d", chainID),
			"hyperliquidChain": chainName,
		},
	}

	// EIP-712 해시 생성
	domainSeparator, err := typedData.HashStruct("EIP712Domain", typedData.Domain.Map())
	if err != nil {
		return nil, fmt.Errorf("domain separator 해싱 실패: %w", err)
	}

	messageHash, err := typedData.HashStruct(typedData.PrimaryType, typedData.Message)
	if err != nil {
		return nil, fmt.Errorf("message 해싱 실패: %w", err)
	}

	// EIP-712 최종 해시: keccak256("\x19\x01" + domainSeparator + messageHash)
	rawData := []byte{0x19, 0x01}
	rawData = append(rawData, domainSeparator...)
	rawData = append(rawData, messageHash...)
	hash := crypto.Keccak256Hash(rawData)

	// 서명
	sig, err := crypto.Sign(hash.Bytes(), c.privateKey)
	if err != nil {
		return nil, fmt.Errorf("서명 실패: %w", err)
	}

	// v 값 조정 (27/28)
	v := int(sig[64]) + 27

	return map[string]interface{}{
		"r": fmt.Sprintf("0x%x", new(big.Int).SetBytes(sig[:32])),
		"s": fmt.Sprintf("0x%x", new(big.Int).SetBytes(sig[32:64])),
		"v": v,
	}, nil
}

// exchangeRequest Exchange API 요청 (EIP-712 서명 사용)
func (c *Client) exchangeRequest(action map[string]interface{}, nonce int64) ([]byte, error) {
	if nonce == 0 {
		nonce = time.Now().UnixMilli()
	}

	signature, err := c.signAction(action, nonce)
	if err != nil {
		return nil, fmt.Errorf("서명 생성 실패: %w", err)
	}

	payload := map[string]interface{}{
		"action":    action,
		"nonce":     nonce,
		"signature": signature,
	}

	body, _ := json.Marshal(payload)

	req, err := http.NewRequest("POST", c.baseURL+"/exchange", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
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
		return nil, fmt.Errorf("API error %d: %s", resp.StatusCode, string(respBody))
	}

	return respBody, nil
}

// ========== 선물 API ==========

// GetFuturesTicker 선물 티커 조회
func (c *Client) GetFuturesTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	coin := c.ResolveCoin(symbol)

	// 1. allMids에서 가격 조회 시도
	resp, err := c.infoRequest(map[string]interface{}{
		"type": "allMids",
	})

	var price float64
	if err == nil {
		var mids map[string]string
		if err := json.Unmarshal(resp, &mids); err == nil {
			if priceStr, ok := mids[coin]; ok {
				var parseErr error
				price, parseErr = strconv.ParseFloat(priceStr, 64)
				if parseErr != nil {
					log.Printf("[WARN] Hyperliquid ParseFloat failed for mid price %q (coin=%s): %v", priceStr, coin, parseErr)
				}
			}
		}
	}

	// 2. allMids에 없으면 l2Book에서 직접 가격 조회
	if price == 0 {
		ob, err := c.GetFuturesOrderbook(ctx, coin)
		if err != nil {
			return nil, fmt.Errorf("티커를 찾을 수 없음: %s (allMids 및 l2Book 모두 실패)", coin)
		}
		bid := ob.BestBid()
		ask := ob.BestAsk()
		if bid > 0 && ask > 0 {
			price = (bid + ask) / 2
		} else if bid > 0 {
			price = bid
		} else if ask > 0 {
			price = ask
		}
		return &exchange.Ticker{
			Symbol:    coin,
			Price:     price,
			Bid:       bid,
			Ask:       ask,
			Timestamp: time.Now(),
		}, nil
	}

	// 3. allMids에서 가격을 찾았으면, 오더북에서 bid/ask도 조회
	ob, err := c.GetFuturesOrderbook(ctx, coin)
	if err != nil {
		return &exchange.Ticker{
			Symbol:    coin,
			Price:     price,
			Timestamp: time.Now(),
		}, nil
	}

	return &exchange.Ticker{
		Symbol:    coin,
		Price:     price,
		Bid:       ob.BestBid(),
		Ask:       ob.BestAsk(),
		Timestamp: time.Now(),
	}, nil
}

// GetFuturesOrderbook 선물 오더북 조회
func (c *Client) GetFuturesOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	coin := c.ResolveCoin(symbol)

	resp, err := c.infoRequest(map[string]interface{}{
		"type": "l2Book",
		"coin": coin,
	})
	if err != nil {
		return nil, err
	}

	var book struct {
		Levels [][]struct {
			Px string `json:"px"`
			Sz string `json:"sz"`
			N  int    `json:"n"`
		} `json:"levels"`
	}
	if err := json.Unmarshal(resp, &book); err != nil {
		return nil, err
	}

	ob := &exchange.Orderbook{
		Symbol:    coin,
		Timestamp: time.Now(),
	}
	ob.UpdatedAt = time.Now()

	if len(book.Levels) >= 2 {
		for _, level := range book.Levels[0] {
			price, _ := strconv.ParseFloat(level.Px, 64)
			qty, _ := strconv.ParseFloat(level.Sz, 64)
			ob.Bids = append(ob.Bids, exchange.OrderbookEntry{Price: price, Quantity: qty})
		}
		for _, level := range book.Levels[1] {
			price, _ := strconv.ParseFloat(level.Px, 64)
			qty, _ := strconv.ParseFloat(level.Sz, 64)
			ob.Asks = append(ob.Asks, exchange.OrderbookEntry{Price: price, Quantity: qty})
		}
	}

	return ob, nil
}

// GetFuturesBalance 선물 잔고 조회 (USDC)
func (c *Client) GetFuturesBalance(ctx context.Context) (*exchange.Balance, error) {
	resp, err := c.infoRequest(map[string]interface{}{
		"type": "clearinghouseState",
		"user": c.address,
	})
	if err != nil {
		return nil, err
	}

	var state struct {
		MarginSummary struct {
			AccountValue    string `json:"accountValue"`
			TotalMarginUsed string `json:"totalMarginUsed"`
		} `json:"marginSummary"`
	}
	if err := json.Unmarshal(resp, &state); err != nil {
		return nil, err
	}

	total, err := strconv.ParseFloat(state.MarginSummary.AccountValue, 64)
	if err != nil {
		log.Printf("[WARN] Hyperliquid ParseFloat failed for accountValue %q: %v", state.MarginSummary.AccountValue, err)
	}
	used, err := strconv.ParseFloat(state.MarginSummary.TotalMarginUsed, 64)
	if err != nil {
		log.Printf("[WARN] Hyperliquid ParseFloat failed for totalMarginUsed %q: %v", state.MarginSummary.TotalMarginUsed, err)
	}

	return &exchange.Balance{
		Currency: "USDC",
		Free:     total - used,
		Used:     used,
		Total:    total,
	}, nil
}

// PlaceFuturesOrder 선물 주문
func (c *Client) PlaceFuturesOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	coin := formatCoin(req.Symbol)

	// 수량 정밀도 적용
	szDecimals := 0
	if meta, ok := c.metaCache[coin]; ok {
		szDecimals = meta.SzDecimals
	}

	isBuy := strings.ToLower(req.Side) == "buy"

	assetIdx, err := c.getAssetIndex(coin)
	if err != nil {
		return &exchange.OrderResult{Success: false, Message: err.Error()}, err
	}

	var orderAction map[string]interface{}

	if req.OrderType == exchange.OrderTypeMarket {
		// 시장가 주문: 슬리피지 0.5% 적용
		slippage := 0.005

		ticker, err := c.GetFuturesTicker(ctx, coin)
		if err != nil {
			return &exchange.OrderResult{Success: false, Message: err.Error()}, err
		}

		var limitPx float64
		if isBuy {
			limitPx = ticker.Price * (1 + slippage)
		} else {
			limitPx = ticker.Price * (1 - slippage)
		}

		orderAction = map[string]interface{}{
			"type": "order",
			"orders": []map[string]interface{}{
				{
					"a": assetIdx,
					"b": isBuy,
					"p": formatPrice(limitPx),
					"s": formatSize(req.Amount, szDecimals),
					"r": req.ReduceOnly,
					"t": map[string]interface{}{
						"limit": map[string]string{
							"tif": "Ioc",
						},
					},
				},
			},
			"grouping": "na",
		}
	} else {
		// 지정가 주문
		orderAction = map[string]interface{}{
			"type": "order",
			"orders": []map[string]interface{}{
				{
					"a": assetIdx,
					"b": isBuy,
					"p": formatPrice(req.Price),
					"s": formatSize(req.Amount, szDecimals),
					"r": req.ReduceOnly,
					"t": map[string]interface{}{
						"limit": map[string]string{
							"tif": "Gtc",
						},
					},
				},
			},
			"grouping": "na",
		}
	}

	resp, err := c.exchangeRequest(orderAction, 0)
	if err != nil {
		return &exchange.OrderResult{Success: false, Message: err.Error()}, err
	}

	var result struct {
		Status   string `json:"status"`
		Response struct {
			Data struct {
				Statuses []struct {
					Filled struct {
						TotalSz string `json:"totalSz"`
						AvgPx   string `json:"avgPx"`
						Oid     int64  `json:"oid"`
					} `json:"filled"`
					Resting struct {
						Oid int64 `json:"oid"`
					} `json:"resting"`
					Error string `json:"error"`
				} `json:"statuses"`
			} `json:"data"`
		} `json:"response"`
	}
	if err := json.Unmarshal(resp, &result); err != nil {
		return &exchange.OrderResult{Success: false, Message: err.Error()}, err
	}

	if result.Status != "ok" {
		return &exchange.OrderResult{
			Success: false,
			Message: fmt.Sprintf("주문 실패: %s", string(resp)),
		}, fmt.Errorf("주문 실패")
	}

	if len(result.Response.Data.Statuses) > 0 {
		status := result.Response.Data.Statuses[0]

		if status.Error != "" {
			return &exchange.OrderResult{
				Success: false,
				Message: status.Error,
			}, fmt.Errorf("%s", status.Error)
		}

		// 체결된 경우
		if status.Filled.TotalSz != "" {
			filled, parseErr := strconv.ParseFloat(status.Filled.TotalSz, 64)
			if parseErr != nil {
				log.Printf("[WARN] Hyperliquid ParseFloat failed for order filled totalSz %q: %v", status.Filled.TotalSz, parseErr)
			}
			avgPx, parseErr := strconv.ParseFloat(status.Filled.AvgPx, 64)
			if parseErr != nil {
				log.Printf("[WARN] Hyperliquid ParseFloat failed for order filled avgPx %q: %v", status.Filled.AvgPx, parseErr)
			}
			return &exchange.OrderResult{
				Success:  true,
				OrderID:  strconv.FormatInt(status.Filled.Oid, 10),
				Symbol:   coin,
				Side:     req.Side,
				Amount:   req.Amount,
				Filled:   filled,
				AvgPrice: avgPx,
				Status:   "filled",
			}, nil
		}

		// 미체결 대기
		if status.Resting.Oid != 0 {
			return &exchange.OrderResult{
				Success: true,
				OrderID: strconv.FormatInt(status.Resting.Oid, 10),
				Symbol:  coin,
				Side:    req.Side,
				Amount:  req.Amount,
				Price:   req.Price,
				Status:  "open",
			}, nil
		}
	}

	return &exchange.OrderResult{
		Success: true,
		Symbol:  coin,
		Side:    req.Side,
		Amount:  req.Amount,
		Status:  "submitted",
	}, nil
}

// CancelFuturesOrder 선물 주문 취소
func (c *Client) CancelFuturesOrder(ctx context.Context, orderID, symbol string) error {
	coin := formatCoin(symbol)
	oid, _ := strconv.ParseInt(orderID, 10, 64)

	assetIdx, err := c.getAssetIndex(coin)
	if err != nil {
		return err
	}

	action := map[string]interface{}{
		"type": "cancel",
		"cancels": []map[string]interface{}{
			{
				"a": assetIdx,
				"o": oid,
			},
		},
	}

	resp, err := c.exchangeRequest(action, 0)
	if err != nil {
		return err
	}

	var result struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(resp, &result); err != nil {
		return err
	}

	if result.Status != "ok" {
		return fmt.Errorf("주문 취소 실패: %s", string(resp))
	}

	return nil
}

// GetPosition 선물 포지션 조회
func (c *Client) GetPosition(ctx context.Context, symbol string) (*exchange.Position, error) {
	coin := formatCoin(symbol)

	resp, err := c.infoRequest(map[string]interface{}{
		"type": "clearinghouseState",
		"user": c.address,
	})
	if err != nil {
		return nil, err
	}

	var state struct {
		AssetPositions []struct {
			Position struct {
				Coin          string `json:"coin"`
				Szi           string `json:"szi"`
				EntryPx       string `json:"entryPx"`
				PositionValue string `json:"positionValue"`
				UnrealizedPnl string `json:"unrealizedPnl"`
				Leverage      struct {
					Type  string `json:"type"`
					Value int    `json:"value"`
				} `json:"leverage"`
				LiquidationPx string `json:"liquidationPx"`
			} `json:"position"`
		} `json:"assetPositions"`
	}
	if err := json.Unmarshal(resp, &state); err != nil {
		return nil, err
	}

	for _, ap := range state.AssetPositions {
		if ap.Position.Coin == coin {
			size, parseErr := strconv.ParseFloat(ap.Position.Szi, 64)
			if parseErr != nil {
				log.Printf("[WARN] Hyperliquid ParseFloat failed for position size %q (coin=%s): %v", ap.Position.Szi, coin, parseErr)
			}
			entryPrice, parseErr := strconv.ParseFloat(ap.Position.EntryPx, 64)
			if parseErr != nil {
				log.Printf("[WARN] Hyperliquid ParseFloat failed for entryPx %q (coin=%s): %v", ap.Position.EntryPx, coin, parseErr)
			}
			unrealizedPL, parseErr := strconv.ParseFloat(ap.Position.UnrealizedPnl, 64)
			if parseErr != nil {
				log.Printf("[WARN] Hyperliquid ParseFloat failed for unrealizedPnl %q (coin=%s): %v", ap.Position.UnrealizedPnl, coin, parseErr)
			}

			side := "long"
			if size < 0 {
				side = "short"
				size = -size
			}

			// 현재가 조회
			ticker, _ := c.GetFuturesTicker(ctx, coin)
			markPrice := entryPrice
			if ticker != nil {
				markPrice = ticker.Price
			}

			return &exchange.Position{
				Symbol:       coin,
				Side:         side,
				Size:         size,
				EntryPrice:   entryPrice,
				MarkPrice:    markPrice,
				UnrealizedPL: unrealizedPL,
				Leverage:     ap.Position.Leverage.Value,
			}, nil
		}
	}

	return &exchange.Position{Symbol: coin}, nil
}

// GetAllPositions 전체 선물 포지션 조회
func (c *Client) GetAllPositions(ctx context.Context) ([]*exchange.Position, error) {
	resp, err := c.infoRequest(map[string]interface{}{
		"type": "clearinghouseState",
		"user": c.address,
	})
	if err != nil {
		return nil, err
	}

	var state struct {
		AssetPositions []struct {
			Position struct {
				Coin          string `json:"coin"`
				Szi           string `json:"szi"`
				EntryPx       string `json:"entryPx"`
				PositionValue string `json:"positionValue"`
				UnrealizedPnl string `json:"unrealizedPnl"`
				Leverage      struct {
					Type  string `json:"type"`
					Value int    `json:"value"`
				} `json:"leverage"`
				LiquidationPx json.RawMessage `json:"liquidationPx"`
			} `json:"position"`
		} `json:"assetPositions"`
	}
	if err := json.Unmarshal(resp, &state); err != nil {
		return nil, err
	}

	var positions []*exchange.Position
	for _, ap := range state.AssetPositions {
		size, parseErr := strconv.ParseFloat(ap.Position.Szi, 64)
		if parseErr != nil {
			log.Printf("[WARN] Hyperliquid GetAllPositions ParseFloat failed for szi %q (coin=%s): %v", ap.Position.Szi, ap.Position.Coin, parseErr)
			continue
		}
		if size == 0 {
			continue
		}

		entryPrice, parseErr := strconv.ParseFloat(ap.Position.EntryPx, 64)
		if parseErr != nil {
			log.Printf("[WARN] Hyperliquid GetAllPositions ParseFloat failed for entryPx %q (coin=%s): %v", ap.Position.EntryPx, ap.Position.Coin, parseErr)
		}
		unrealizedPL, parseErr := strconv.ParseFloat(ap.Position.UnrealizedPnl, 64)
		if parseErr != nil {
			log.Printf("[WARN] Hyperliquid GetAllPositions ParseFloat failed for unrealizedPnl %q (coin=%s): %v", ap.Position.UnrealizedPnl, ap.Position.Coin, parseErr)
		}

		side := "long"
		if size < 0 {
			side = "short"
			size = -size
		}

		// mark = positionValue / abs(szi)
		markPrice := entryPrice
		posVal, parseErr := strconv.ParseFloat(ap.Position.PositionValue, 64)
		if parseErr == nil && size > 0 {
			markPrice = posVal / size
		}

		var liquidationPrice *float64
		var rawLiquidation string
		if json.Unmarshal(ap.Position.LiquidationPx, &rawLiquidation) == nil {
			if price, err := strconv.ParseFloat(rawLiquidation, 64); err == nil && price > 0 && !stdmath.IsNaN(price) && !stdmath.IsInf(price, 0) {
				liquidationPrice = &price
			}
		}

		positions = append(positions, &exchange.Position{
			Symbol:           ap.Position.Coin,
			Side:             side,
			Size:             size,
			EntryPrice:       entryPrice,
			MarkPrice:        markPrice,
			LiquidationPrice: liquidationPrice,
			UnrealizedPL:     unrealizedPL,
			Leverage:         ap.Position.Leverage.Value,
		})
	}

	if positions == nil {
		positions = []*exchange.Position{}
	}
	return positions, nil
}

// SetLeverage 레버리지 설정
func (c *Client) SetLeverage(ctx context.Context, symbol string, leverage int) error {
	coin := formatCoin(symbol)

	isCross := true
	if meta, ok := c.metaCache[coin]; ok && (meta.OnlyIsolated || meta.IsHIP3) {
		isCross = false
	}

	assetIdx, err := c.getAssetIndex(coin)
	if err != nil {
		return err
	}

	action := map[string]interface{}{
		"type":     "updateLeverage",
		"asset":    assetIdx,
		"isCross":  isCross,
		"leverage": leverage,
	}

	resp, err := c.exchangeRequest(action, 0)
	if err != nil {
		return err
	}

	var result struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(resp, &result); err != nil {
		return err
	}

	if result.Status != "ok" {
		return fmt.Errorf("레버리지 설정 실패: %s", string(resp))
	}

	return nil
}

// ClosePosition 포지션 전체 청산 (시장가)
func (c *Client) ClosePosition(ctx context.Context, symbol string) (*exchange.OrderResult, error) {
	coin := formatCoin(symbol)

	position, err := c.GetPosition(ctx, coin)
	if err != nil {
		return nil, fmt.Errorf("포지션 조회 실패: %w", err)
	}

	if position.Size == 0 {
		return &exchange.OrderResult{
			Success: true,
			Symbol:  coin,
			Status:  "no_position",
			Message: "청산할 포지션 없음",
		}, nil
	}

	isBuy := position.Side == "short"

	szDecimals := 0
	if meta, ok := c.metaCache[coin]; ok {
		szDecimals = meta.SzDecimals
	}

	assetIdx, err := c.getAssetIndex(coin)
	if err != nil {
		return &exchange.OrderResult{Success: false, Symbol: coin, Message: err.Error()}, err
	}

	slippage := 0.005
	var limitPx float64
	if isBuy {
		limitPx = position.MarkPrice * (1 + slippage)
	} else {
		limitPx = position.MarkPrice * (1 - slippage)
	}

	action := map[string]interface{}{
		"type": "order",
		"orders": []map[string]interface{}{
			{
				"a": assetIdx,
				"b": isBuy,
				"p": formatPrice(limitPx),
				"s": formatSize(position.Size, szDecimals),
				"r": true,
				"t": map[string]interface{}{
					"limit": map[string]string{
						"tif": "Ioc",
					},
				},
			},
		},
		"grouping": "na",
	}

	resp, err := c.exchangeRequest(action, 0)
	if err != nil {
		return &exchange.OrderResult{
			Success: false,
			Symbol:  coin,
			Message: err.Error(),
		}, err
	}

	var result struct {
		Status   string `json:"status"`
		Response struct {
			Data struct {
				Statuses []struct {
					Filled struct {
						TotalSz string `json:"totalSz"`
						AvgPx   string `json:"avgPx"`
						Oid     int64  `json:"oid"`
					} `json:"filled"`
					Error string `json:"error"`
				} `json:"statuses"`
			} `json:"data"`
		} `json:"response"`
	}
	if err := json.Unmarshal(resp, &result); err != nil {
		return &exchange.OrderResult{
			Success: false,
			Symbol:  coin,
			Message: err.Error(),
		}, err
	}

	if result.Status != "ok" {
		return &exchange.OrderResult{
			Success: false,
			Symbol:  coin,
			Message: fmt.Sprintf("청산 실패: %s", string(resp)),
		}, fmt.Errorf("청산 실패")
	}

	if len(result.Response.Data.Statuses) > 0 {
		status := result.Response.Data.Statuses[0]

		if status.Error != "" {
			return &exchange.OrderResult{
				Success: false,
				Symbol:  coin,
				Message: status.Error,
			}, fmt.Errorf("%s", status.Error)
		}

		if status.Filled.TotalSz != "" {
			filled, parseErr := strconv.ParseFloat(status.Filled.TotalSz, 64)
			if parseErr != nil {
				log.Printf("[WARN] Hyperliquid ParseFloat failed for close filled totalSz %q: %v", status.Filled.TotalSz, parseErr)
			}
			avgPx, parseErr := strconv.ParseFloat(status.Filled.AvgPx, 64)
			if parseErr != nil {
				log.Printf("[WARN] Hyperliquid ParseFloat failed for close filled avgPx %q: %v", status.Filled.AvgPx, parseErr)
			}

			return &exchange.OrderResult{
				Success:  true,
				OrderID:  strconv.FormatInt(status.Filled.Oid, 10),
				Symbol:   coin,
				Side:     "close",
				Amount:   position.Size,
				Filled:   filled,
				AvgPrice: avgPx,
				Status:   "filled",
				Message:  "포지션 청산 완료",
			}, nil
		}
	}

	return &exchange.OrderResult{
		Success: true,
		Symbol:  coin,
		Side:    "close",
		Status:  "submitted",
		Message: "청산 주문 제출됨",
	}, nil
}

// ========== 유틸리티 함수 ==========

// formatCoin 심볼을 Hyperliquid 코인 형식으로 변환 (BTCUSDT -> BTC)
func formatCoin(symbol string) string {
	if strings.Contains(symbol, ":") {
		return symbol
	}
	symbol = strings.ToUpper(symbol)
	symbol = strings.Replace(symbol, "USDT", "", -1)
	symbol = strings.Replace(symbol, "USDC", "", -1)
	symbol = strings.Replace(symbol, "/", "", -1)
	symbol = strings.Replace(symbol, ":USDT", "", -1)
	symbol = strings.Replace(symbol, "-PERP", "", -1)
	return symbol
}

// ResolveCoin 심볼을 metaCache에서 resolve (HIP-3 자동 매핑 포함)
func (c *Client) ResolveCoin(symbol string) string {
	coin := formatCoin(symbol)

	// 1. 정확히 매칭
	if _, ok := c.metaCache[coin]; ok {
		return coin
	}

	// 2. HIP-3 검색
	suffix := ":" + strings.ToUpper(coin)
	for key := range c.metaCache {
		if strings.HasSuffix(strings.ToUpper(key), suffix) {
			return key
		}
	}

	// 3. 알려진 deployer 패턴으로 l2Book 검증
	knownDeployers := []string{"xyz"}
	for _, deployer := range knownDeployers {
		candidate := deployer + ":" + coin
		resp, err := c.infoRequest(map[string]interface{}{
			"type": "l2Book",
			"coin": candidate,
		})
		if err != nil {
			continue
		}
		var book struct {
			Levels [][]json.RawMessage `json:"levels"`
		}
		if err := json.Unmarshal(resp, &book); err != nil {
			continue
		}
		if len(book.Levels) >= 2 && (len(book.Levels[0]) > 0 || len(book.Levels[1]) > 0) {
			c.metaCache[candidate] = AssetMeta{
				Name:         coin,
				Index:        10000,
				SzDecimals:   4,
				MaxLeverage:  20,
				OnlyIsolated: true,
				IsHIP3:       true,
				DeployerCoin: candidate,
			}
			return candidate
		}
	}

	return coin
}

// getAssetIndex 코인의 자산 인덱스 반환
func (c *Client) getAssetIndex(coin string) (int, error) {
	if meta, ok := c.metaCache[coin]; ok {
		if meta.IsHIP3 {
			return 10000 + meta.TokenIndex, nil
		}
		return meta.Index, nil
	}
	return 0, fmt.Errorf("hyperliquid: unknown coin %q (not in metaCache)", coin)
}

// formatPrice 가격 포맷 (문자열) — Hyperliquid maxSigFigs=5 규칙 적용
func formatPrice(price float64) string {
	if price <= 0 {
		return "0"
	}
	s := strconv.FormatFloat(price, 'g', 5, 64)
	// 'g' 포맷이 지수 표기법(1e+05)을 쓸 수 있으므로 일반 표기법으로 변환
	if strings.ContainsAny(s, "eE") {
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			s = strconv.FormatFloat(f, 'f', -1, 64)
		}
	}
	return s
}

// formatSize 수량 포맷 (szDecimals 적용)
func formatSize(size float64, szDecimals int) string {
	if szDecimals == 0 {
		return strconv.FormatFloat(size, 'f', 0, 64)
	}
	format := fmt.Sprintf("%%.%df", szDecimals)
	return fmt.Sprintf(format, size)
}

func pow10(n int) int64 {
	result := int64(1)
	for i := 0; i < n; i++ {
		result *= 10
	}
	return result
}
