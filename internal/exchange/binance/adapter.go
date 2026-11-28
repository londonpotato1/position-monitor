// Package binance provides Binance exchange adapter.
// 바이낸스 인터페이스 어댑터 - OverseasExchange 구현
package binance

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/londonpotato1/position-monitor/internal/exchange"
	"github.com/londonpotato1/position-monitor/pkg/logger"
)

// minNotionalEntry TTL 캐시 엔트리 — minNotional은 거래소 정책 변동(특히 신규상장/리스팅 변경) 가능성이 있어
// qtyStep 과 달리 주기적 리프레시가 필요하다.
type minNotionalEntry struct {
	value     float64
	fetchedAt time.Time
}

const minNotionalTTL = 6 * time.Hour

// Adapter 바이낸스 어댑터 (OverseasExchange 인터페이스 구현)
type Adapter struct {
	client *Client

	// qtyStep 캐시: key="PHAUSDT:spot" -> stepSize (e.g. 1.0)
	qtyStepCache sync.Map

	// minNotional 캐시: key="BTCUSDT:futures" -> minNotional ($)
	minNotionalCache sync.Map

	// TradFi 선물 심볼 캐시 — GetAllPositions 가 Position.TradFi 설정 (주식 선물을 같은 티커 코인과 짝짓지 않게)
	tradFi exchange.TradFiSet
}

// NewAdapter 새 어댑터 생성
func NewAdapter(apiKey, apiSecret string) *Adapter {
	return &Adapter{
		client: NewClient(apiKey, apiSecret),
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
// 1000x 토큰: 선물 가격을 현물 기준으로 보정 (price /= factor)
func (a *Adapter) GetFuturesTicker(ctx context.Context, symbol string) (*exchange.Ticker, error) {
	ticker, err := a.client.GetFuturesTicker(ctx, ResolveFuturesBase(symbol)+"USDT")
	if err != nil {
		return nil, err
	}

	// 1000x 보정: 선물 가격 -> 현물 기준
	factor := exchange.GetScaleFactor("binance", symbol)
	if factor > 1 {
		logger.Infof("[1000x] binance GetFuturesTicker %s: price=%.8f (raw=%.8f, factor=%.0f)", symbol, ticker.Price/factor, ticker.Price, factor)
		ticker.Price /= factor
		ticker.Bid /= factor
		ticker.Ask /= factor
	}
	return ticker, nil
}

// GetFuturesOrderbook 선물 오더북 조회
// 1000x 토큰: 선물 가격을 현물 기준으로 보정 (price /= factor)
func (a *Adapter) GetFuturesOrderbook(ctx context.Context, symbol string) (*exchange.Orderbook, error) {
	ob, err := a.client.GetFuturesOrderbook(ctx, ResolveFuturesBase(symbol)+"USDT")
	if err != nil {
		return nil, err
	}

	// 1000x 보정: 선물 가격 -> 현물 기준
	factor := exchange.GetScaleFactor("binance", symbol)
	if factor > 1 {
		for i := range ob.Bids {
			ob.Bids[i].Price /= factor
		}
		for i := range ob.Asks {
			ob.Asks[i].Price /= factor
		}
	}
	return ob, nil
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

// GetAllBalances Spot + Flexible Earn + Cross Margin netAsset 통합 반환 (헷지 담보 후보)
func (a *Adapter) GetAllBalances(ctx context.Context) (map[string]*exchange.Balance, error) {
	result, err := a.client.GetAllBalances(ctx)
	if err != nil {
		return nil, err
	}

	// Flexible Earn 코인별 잔고 병합
	earnCoins, err := a.client.GetEarnCoins(ctx)
	if err != nil {
		logger.Warnf("[Binance] Flexible Earn 코인 조회 실패 (Spot만 반환): %v", err)
	} else {
		for coin, eb := range earnCoins {
			if existing, ok := result[coin]; ok {
				existing.Total += eb.Total
				existing.Free += eb.Free
				existing.Used += eb.Used
			} else {
				result[coin] = eb
			}
		}
	}

	// Cross Margin netAsset 병합
	marginCoins, err := a.client.GetMarginCoins(ctx)
	if err != nil {
		logger.Warnf("[Binance] Cross Margin 코인 조회 실패 (Spot+Earn만 반환): %v", err)
	} else {
		for coin, mb := range marginCoins {
			if existing, ok := result[coin]; ok {
				existing.Total += mb.Total
				existing.Free += mb.Free
				existing.Used += mb.Used
			} else {
				result[coin] = mb
			}
		}
	}

	return result, nil
}

// ========== 현물 주문 ==========

// PlaceSpotOrder 현물 주문 (REST, qtyStep 자동 보정)
func (a *Adapter) PlaceSpotOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	symbol := req.Symbol + "USDT"
	amount := a.truncateQty(symbol, "spot", req.Amount)
	if amount <= 0 {
		return &exchange.OrderResult{Success: false, Message: "LOT_SIZE 보정 후 수량 0"}, nil
	}
	clientReq := &exchange.OrderRequest{
		Symbol:      symbol,
		Side:        req.Side,
		OrderType:   req.OrderType,
		Amount:      amount,
		Price:       req.Price,
		TimeInForce: req.TimeInForce,
	}
	return a.client.PlaceSpotOrder(ctx, clientReq)
}

// ========== 선물 주문 ==========

// PlaceFuturesOrder 선물 주문 (REST, qtyStep 자동 보정)
// 1000x 토큰: 현물 기준 수량을 선물 기준으로 변환 (amount /= factor)
func (a *Adapter) PlaceFuturesOrder(ctx context.Context, req *exchange.OrderRequest) (*exchange.OrderResult, error) {
	symbol := ResolveFuturesBase(req.Symbol) + "USDT"

	// 1000x 보정: 현물 기준 수량 -> 선물 기준 수량
	orderAmount := req.Amount
	factor := exchange.GetScaleFactor("binance", req.Symbol)
	if factor > 1 {
		orderAmount /= factor
		logger.Infof("[1000x] binance PlaceFuturesOrder %s: qty=%.8f (raw=%.8f, factor=%.0f)", req.Symbol, orderAmount, req.Amount, factor)
	}

	amount := a.truncateQty(symbol, "futures", orderAmount)
	if amount <= 0 && req.ReduceOnly && orderAmount > 0 {
		// reduce-only: 잔여가 LOT_SIZE 미만 → stepSize 올림 (거래소가 포지션만큼만 체결)
		cacheKey := symbol + ":futures"
		if v, ok := a.qtyStepCache.Load(cacheKey); ok {
			if step := v.(float64); step > 0 {
				amount = step
			}
		}
		if amount <= 0 {
			if step := a.fetchQtyStep(symbol, "futures"); step > 0 {
				a.qtyStepCache.Store(cacheKey, step)
				amount = step
			}
		}
	}
	if amount <= 0 {
		return &exchange.OrderResult{Success: false, Message: "LOT_SIZE 보정 후 수량 0"}, nil
	}
	clientReq := &exchange.OrderRequest{
		Symbol:      symbol,
		Side:        req.Side,
		OrderType:   req.OrderType,
		Amount:      amount,
		Price:       req.Price,
		ReduceOnly:  req.ReduceOnly,
		TimeInForce: req.TimeInForce,
	}
	res, err := a.client.PlaceFuturesOrder(ctx, clientReq)
	// 1000x 보정: 결과를 요청 (현물) 단위로 복원 — 수량 *= factor, 가격 /= factor
	if factor > 1 && res != nil {
		res.Amount *= factor
		res.Filled *= factor
		res.Price /= factor
		res.AvgPrice /= factor
	}
	return res, err
}

// ========== 포지션 ==========

// GetAllPositions 전체 선물 포지션 조회 (TradFi 선물 표시 포함)
func (a *Adapter) GetAllPositions(ctx context.Context) ([]*exchange.Position, error) {
	positions, err := a.client.GetAllPositions(ctx)
	if err != nil {
		return nil, err
	}
	a.tradFi.Mark("binance", positions, a.loadTradFi)
	return positions, nil
}

// loadTradFi USDⓈ-M 전체 exchangeInfo 에서 contractType=TRADIFI_PERPETUAL 심볼 수집
func (a *Adapter) loadTradFi() (map[string]bool, error) {
	data, err := a.client.publicRequest(FuturesBaseURL, "/fapi/v1/exchangeInfo")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Symbols []struct {
			Symbol       string `json:"symbol"`
			ContractType string `json:"contractType"`
		} `json:"symbols"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, s := range resp.Symbols {
		if s.ContractType == "TRADIFI_PERPETUAL" {
			set[s.Symbol] = true
		}
	}
	return set, nil
}

// GetPosition 포지션 조회
// 1000x 토큰: 선물 기준 -> 현물 기준으로 변환 (size *= factor, entryPrice /= factor)
func (a *Adapter) GetPosition(ctx context.Context, symbol string) (*exchange.Position, error) {
	pos, err := a.client.GetPosition(ctx, ResolveFuturesBase(symbol)+"USDT")
	if err != nil {
		return nil, err
	}
	if pos == nil || pos.Size == 0 {
		return pos, nil
	}

	// 1000x 보정: 선물 기준 -> 현물 기준
	factor := exchange.GetScaleFactor("binance", symbol)
	if factor > 1 {
		logger.Infof("[1000x] binance GetPosition %s: size=%.8f (raw=%.8f), entryPrice=%.8f (raw=%.8f), factor=%.0f",
			symbol, pos.Size/factor, pos.Size, pos.EntryPrice/factor, pos.EntryPrice, factor)
		pos.Size /= factor
		pos.EntryPrice /= factor
		pos.MarkPrice /= factor
	}
	return pos, nil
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

	orderSide := "sell"
	if pos.Side == "short" {
		orderSide = "buy"
	}

	futSymbol := ResolveFuturesBase(symbol) + "USDT"

	// 1000x 보정: GetPosition에서 /factor된 수량을 선물 수량으로 복원
	closeSize := pos.Size
	factor := exchange.GetScaleFactor("binance", symbol)
	if factor > 1 {
		closeSize *= factor
		logger.Infof("[1000x] binance ClosePosition %s: qty=%.8f (factor=%.0f)", symbol, closeSize, factor)
	}

	closeAmount := a.truncateQty(futSymbol, "futures", closeSize)
	if closeAmount <= 0 && closeSize > 0 {
		// reduce-only 청산: 잔여가 LOT_SIZE 미만 → stepSize 올림
		cacheKey := futSymbol + ":futures"
		if v, ok := a.qtyStepCache.Load(cacheKey); ok {
			if step := v.(float64); step > 0 {
				closeAmount = step
			}
		}
		if closeAmount <= 0 {
			if step := a.fetchQtyStep(futSymbol, "futures"); step > 0 {
				a.qtyStepCache.Store(cacheKey, step)
				closeAmount = step
			}
		}
	}
	if closeAmount <= 0 {
		return nil
	}

	// minNotional 보호: 잔여 포지션이 거래소 최소 주문 명목가 미만이면 거부된다.
	// 이 경로는 "전체 청산 시도"이므로 분할 병합이 불가능 → 명시적으로 에러 반환 (수동 청산 필요).
	// pos.MarkPrice 는 GetPosition 에서 /factor 보정 후 값 (현물 기준), closeAmount 는 *factor 후 값 (선물 수량).
	// 선물 notional($) = (선물수량) * (현물가 * factor) — factor=1 이면 그대로 곱.
	if mn, _ := a.GetFuturesMinNotional(ctx, symbol); mn > 0 && pos.MarkPrice > 0 {
		futPrice := pos.MarkPrice
		if factor > 1 {
			futPrice = pos.MarkPrice * factor
		}
		notional := closeAmount * futPrice
		if notional < mn {
			return fmt.Errorf("Binance %s 잔여 포지션 명목가 $%.2f < minNotional $%.2f, 수동 청산 필요", futSymbol, notional, mn)
		}
	}

	req := &exchange.OrderRequest{
		Symbol:     futSymbol,
		Side:       orderSide,
		OrderType:  exchange.OrderTypeMarket,
		Amount:     closeAmount,
		ReduceOnly: true,
	}

	_, err = a.client.PlaceFuturesOrder(ctx, req)
	return err
}

// ========== LOT_SIZE (qtyStep) 자동 보정 ==========

// truncateQty 수량을 거래소 stepSize에 맞게 truncate
func (a *Adapter) truncateQty(symbol, category string, qty float64) float64 {
	cacheKey := symbol + ":" + category
	if v, ok := a.qtyStepCache.Load(cacheKey); ok {
		step := v.(float64)
		if step > 0 {
			return floorToStep(qty, step)
		}
	}

	step := a.fetchQtyStep(symbol, category)
	if step > 0 {
		a.qtyStepCache.Store(cacheKey, step)
		return floorToStep(qty, step)
	}

	// 폴백: exchangeInfo 실패 시 4자리 소수 보존 (BTC/ETH 등 고가 코인 floor→0 방지).
	return math.Floor(qty*10000) / 10000
}

// floorToStep 부동소수점 오류 없이 stepSize 단위로 내림
func floorToStep(qty, step float64) float64 {
	decimals := stepToDecimals(step)
	truncated := math.Floor(qty/step) * step
	factor := math.Pow10(decimals)
	return math.Round(truncated*factor) / factor
}

// fetchQtyStep Binance exchangeInfo에서 LOT_SIZE stepSize 조회
func (a *Adapter) fetchQtyStep(symbol, category string) float64 {
	var baseURL, endpoint string
	escaped := url.QueryEscape(symbol)
	if category == "futures" {
		baseURL = FuturesBaseURL
		endpoint = "/fapi/v1/exchangeInfo?symbol=" + escaped
	} else {
		baseURL = SpotBaseURL
		endpoint = "/api/v3/exchangeInfo?symbol=" + escaped
	}

	data, err := a.client.publicRequest(baseURL, endpoint)
	if err != nil {
		return 0
	}

	var resp struct {
		Symbols []struct {
			Symbol            string `json:"symbol"`
			QuantityPrecision int    `json:"quantityPrecision"`
			Filters           []struct {
				FilterType string `json:"filterType"`
				StepSize   string `json:"stepSize"`
			} `json:"filters"`
		} `json:"symbols"`
	}
	if err := json.Unmarshal(data, &resp); err != nil || len(resp.Symbols) == 0 {
		return 0
	}

	upperSymbol := strings.ToUpper(symbol)
	symIdx := -1
	for i, s := range resp.Symbols {
		if strings.ToUpper(s.Symbol) == upperSymbol {
			symIdx = i
			break
		}
	}
	if symIdx < 0 {
		return 0
	}

	sym := resp.Symbols[symIdx]
	var lotStep, marketLotStep float64
	for _, f := range sym.Filters {
		if f.FilterType == "LOT_SIZE" {
			lotStep, _ = strconv.ParseFloat(f.StepSize, 64)
		}
		if f.FilterType == "MARKET_LOT_SIZE" {
			marketLotStep, _ = strconv.ParseFloat(f.StepSize, 64)
		}
	}
	step := lotStep
	if marketLotStep > step {
		step = marketLotStep
	}
	// Spot exchangeInfo 응답에는 quantityPrecision 필드가 없음 → 기본값 0 이면 무시.
	// futures (/fapi/v1/exchangeInfo) 에만 존재. 가드 없으면 qpStep=1 이 LOT_SIZE 를 덮어써서
	// ETH 0.0375 같은 소수 수량이 floor 되어 0 이 됨.
	if sym.QuantityPrecision > 0 {
		qpStep := math.Pow10(-sym.QuantityPrecision)
		if qpStep > step {
			step = qpStep
		}
	}
	return step
}

// ========== MIN_NOTIONAL 자동 보정 (MinNotionalProvider) ==========

// GetFuturesMinNotional 선물 심볼의 minNotional ($) 조회 (TTL 캐시 — 6시간)
// 0 반환 시 caller는 "알 수 없음 → 가드 스킵"으로 처리.
func (a *Adapter) GetFuturesMinNotional(ctx context.Context, coin string) (float64, error) {
	symbol := ResolveFuturesBase(coin) + "USDT"
	cacheKey := symbol + ":futures"
	if v, ok := a.minNotionalCache.Load(cacheKey); ok {
		if e, ok := v.(minNotionalEntry); ok && time.Since(e.fetchedAt) < minNotionalTTL && e.value > 0 {
			return e.value, nil
		}
	}
	mn := a.fetchMinNotional(symbol, "futures")
	if mn > 0 {
		a.minNotionalCache.Store(cacheKey, minNotionalEntry{value: mn, fetchedAt: time.Now()})
	}
	return mn, nil
}

// GetFuturesQtyStep MinNotionalProvider 구현 — 캐시된 LOT_SIZE.stepSize 반환.
// close_service 가 minNotional 만족용 chunk bump 후 stepSize 단위로 ceil 정렬할 때 사용한다.
// (어댑터의 truncateQty 는 floor 정렬이라, ceil 정렬 없으면 bump 가 다시 minNotional 이하로 내려간다.)
func (a *Adapter) GetFuturesQtyStep(ctx context.Context, coin string) (float64, error) {
	symbol := ResolveFuturesBase(coin) + "USDT"
	cacheKey := symbol + ":futures"
	if v, ok := a.qtyStepCache.Load(cacheKey); ok {
		if step, ok := v.(float64); ok && step > 0 {
			return step, nil
		}
	}
	step := a.fetchQtyStep(symbol, "futures")
	if step > 0 {
		a.qtyStepCache.Store(cacheKey, step)
	}
	return step, nil
}

// fetchMinNotional Binance exchangeInfo에서 MIN_NOTIONAL 필터 조회
// futures: filterType=MIN_NOTIONAL, field=notional
// spot:    filterType=MIN_NOTIONAL(minNotional) 또는 NOTIONAL(minNotional)
// 실패/부재 시 0 반환 (caller가 가드 스킵).
func (a *Adapter) fetchMinNotional(symbol, category string) float64 {
	var baseURL, endpoint string
	escaped := url.QueryEscape(symbol)
	if category == "futures" {
		baseURL = FuturesBaseURL
		endpoint = "/fapi/v1/exchangeInfo?symbol=" + escaped
	} else {
		baseURL = SpotBaseURL
		endpoint = "/api/v3/exchangeInfo?symbol=" + escaped
	}

	data, err := a.client.publicRequest(baseURL, endpoint)
	if err != nil {
		return 0
	}

	var resp struct {
		Symbols []struct {
			Symbol  string `json:"symbol"`
			Filters []struct {
				FilterType   string `json:"filterType"`
				Notional     string `json:"notional"`     // futures MIN_NOTIONAL
				MinNotional  string `json:"minNotional"`  // spot MIN_NOTIONAL / NOTIONAL
			} `json:"filters"`
		} `json:"symbols"`
	}
	if err := json.Unmarshal(data, &resp); err != nil || len(resp.Symbols) == 0 {
		return 0
	}

	upperSymbol := strings.ToUpper(symbol)
	symIdx := -1
	for i, s := range resp.Symbols {
		if strings.ToUpper(s.Symbol) == upperSymbol {
			symIdx = i
			break
		}
	}
	if symIdx < 0 {
		return 0
	}

	sym := resp.Symbols[symIdx]
	for _, f := range sym.Filters {
		if category == "futures" {
			if f.FilterType == "MIN_NOTIONAL" {
				if v, err := strconv.ParseFloat(f.Notional, 64); err == nil && v > 0 {
					return v
				}
			}
		} else {
			if f.FilterType == "MIN_NOTIONAL" || f.FilterType == "NOTIONAL" {
				if v, err := strconv.ParseFloat(f.MinNotional, 64); err == nil && v > 0 {
					return v
				}
			}
		}
	}
	return 0
}

// stepToDecimals stepSize에서 소수점 자릿수 계산 (0.01 -> 2, 0.1 -> 1, 1 -> 0)
func stepToDecimals(step float64) int {
	s := strconv.FormatFloat(step, 'f', -1, 64)
	if i := strings.Index(s, "."); i >= 0 {
		return len(s) - i - 1
	}
	return 0
}

// GetFundingRate 선물 심볼의 현재 펀딩비 조회 (FundingRateProvider 구현)
// symbol: 코인명 (예: "BTC"), 내부적으로 BTCUSDT로 변환
func (a *Adapter) GetFundingRate(ctx context.Context, symbol string) (float64, error) {
	futSymbol := ResolveFuturesBase(symbol) + "USDT"
	return a.client.GetFundingRate(ctx, futSymbol)
}

// StartUserStream Binance Futures User Data Stream 시작 (비블로킹)
// ADL·강제청산 주문 수신 시 onForced() 호출. ACCOUNT_UPDATE → onUpdate() 는 사용자 결정 전까지 보류 (user_stream.go handleMessage)
func (a *Adapter) StartUserStream(ctx context.Context, onUpdate func(), onForced func(symbol, side, kind string, at time.Time)) {
	stream := NewUserStream(a.client, onUpdate, onForced)
	stream.Start(ctx)
}

// IsUnifiedAccount 이 거래소는 통합 계정이 아님
func (a *Adapter) IsUnifiedAccount() bool { return false }

// GetAdditionalBalances 추가 지갑 잔고 조회 (earn, margin, funding)
func (a *Adapter) GetAdditionalBalances(ctx context.Context) (map[string]float64, error) {
	result := make(map[string]float64)

	// Earn (Flexible + Locked)
	earnUSD, err := a.client.GetEarnBalance()
	if err != nil {
		logger.Warnf("[Binance] Earn 잔고 조회 실패: %v", err)
	} else if earnUSD > 0.01 {
		result["earn"] = earnUSD
	}

	// Cross Margin
	marginUSD, err := a.client.GetMarginBalance()
	if err != nil {
		logger.Warnf("[Binance] Margin 잔고 조회 실패: %v", err)
	} else if marginUSD > 0.01 {
		result["margin"] = marginUSD
	}

	// Funding
	fundingUSD, err := a.client.GetFundingBalance()
	if err != nil {
		logger.Warnf("[Binance] Funding 잔고 조회 실패: %v", err)
	} else if fundingUSD > 0.01 {
		result["funding"] = fundingUSD
	}

	return result, nil
}
