// Package binance - Futures User Data Stream (ACCOUNT_UPDATE · ORDER_TRADE_UPDATE 실시간 수신)
package binance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/londonpotato1/position-monitor/pkg/logger"

	"github.com/gorilla/websocket"
)

const (
	futuresStreamBase = "wss://fstream.binance.com/ws/"
	keepaliveInterval = 30 * time.Minute
)

// UserStream Binance Futures User Data Stream
// ADL·강제청산 주문(ORDER_TRADE_UPDATE) 수신 시 onForced() 호출. ACCOUNT_UPDATE → onUpdate() 는 보류 (handleMessage)
type UserStream struct {
	client   *Client
	onUpdate func()
	onForced func(symbol, side, kind string, at time.Time)
	running  atomic.Bool
}

// NewUserStream UserStream 생성
func NewUserStream(client *Client, onUpdate func(), onForced func(symbol, side, kind string, at time.Time)) *UserStream {
	return &UserStream{client: client, onUpdate: onUpdate, onForced: onForced}
}

// Start 비블로킹으로 스트림 루프 시작
func (s *UserStream) Start(ctx context.Context) {
	if s.running.Swap(true) {
		return // 이미 실행 중
	}
	go s.runLoop(ctx)
}

// runLoop 재연결 루프 (context 취소까지 반복)
func (s *UserStream) runLoop(ctx context.Context) {
	defer s.running.Store(false)
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if err := s.session(ctx); err != nil {
			logger.Warnf("[Binance UserStream] session ended: %v — reconnect in %v", err, backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
	}
}

// session 단일 WebSocket 세션: listenKey 발급 → 연결 → keepalive → 읽기 루프
func (s *UserStream) session(ctx context.Context) error {
	// 1. listenKey 발급
	listenKey, err := s.client.StartUserDataStream(ctx)
	if err != nil {
		return fmt.Errorf("listenKey 발급 실패: %w", err)
	}
	logger.Debugf("[Binance UserStream] listenKey 발급 완료")

	// 2. WebSocket 연결
	wsURL := futuresStreamBase + listenKey
	dialer := websocket.DefaultDialer
	conn, _, err := dialer.DialContext(ctx, wsURL, http.Header{})
	if err != nil {
		return fmt.Errorf("WebSocket 연결 실패: %w", err)
	}
	defer conn.Close()
	logger.Infof("[Binance UserStream] 연결됨: %s<listenKey>", futuresStreamBase) // listenKey 는 계정 private 스트림 접근 키 — 로그 금지

	// 3. keepalive goroutine (30분마다 PUT /fapi/v1/listenKey)
	keepCtx, keepCancel := context.WithCancel(ctx)
	defer keepCancel()
	go func() {
		ticker := time.NewTicker(keepaliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-keepCtx.Done():
				return
			case <-ticker.C:
				if err := s.client.KeepAliveUserDataStream(keepCtx); err != nil {
					logger.Warnf("[Binance UserStream] keepalive 실패: %v", err)
					// keepalive 실패 → 연결 종료 유도 (재연결 루프가 새 listenKey 발급)
					conn.Close()
					return
				}
				logger.Debugf("[Binance UserStream] keepalive OK")
			}
		}
	}()

	// 4. 메시지 읽기 루프
	for {
		// context 취소 확인
		if ctx.Err() != nil {
			return ctx.Err()
		}

		_, msg, err := conn.ReadMessage()
		if err != nil {
			return fmt.Errorf("read error: %w", err)
		}
		if err := s.handleMessage(msg); err != nil {
			return err
		}
	}
}

// firstOrderLog 첫 ORDER_TRADE_UPDATE 1회 Info — 실제 필드 이름이 docs 와 맞는지 운영 로그로 확인
var firstOrderLog sync.Once

// handleMessage 메시지 1건 처리. 에러 반환 = 세션 종료 후 재연결 (listenKey 만료)
func (s *UserStream) handleMessage(msg []byte) error {
	var event struct {
		EventType string      `json:"e"`
		EventTime json.Number `json:"E"` // 이 필드가 없으면 encoding/json 이 "E" 를 대소문자 무시로 e 에 넣어 모든 이벤트 파싱이 실패한다
		Order     struct {
			Symbol   string `json:"s"`
			ClientID string `json:"c"`
			Side     string `json:"S"`
			Status   string `json:"X"`
			ExecType string `json:"x"` // 로그에만 씀 — 없으면 "x" 가 대소문자 무시로 Status 를 덮는다
		} `json:"o"`
	}
	if err := json.Unmarshal(msg, &event); err != nil {
		logger.Debugf("[Binance UserStream] JSON 파싱 실패: %v", err)
		return nil
	}

	switch event.EventType {
	case "ACCOUNT_UPDATE":
		// 캐시 갱신 트리거(s.onUpdate) 보류 — 사용자 결정 대기 (2026-11-28, 그 전엔 파싱 실패로 한 번도 불리지 않았다)
		logger.Debugf("[Binance UserStream] ACCOUNT_UPDATE 수신 (캐시 갱신 트리거 보류)")
	case "ORDER_TRADE_UPDATE":
		o := event.Order
		firstOrderLog.Do(func() {
			logger.Infof("[Binance UserStream] 첫 ORDER_TRADE_UPDATE: symbol=%s c=%s X=%s", o.Symbol, o.ClientID, o.Status)
		})
		// docs: 강제청산 c="autoclose-XXX", ADL c="adl_autoclose", 둘 다 X="NEW" 일 때 1회
		kind := ""
		switch {
		case o.ClientID == "adl_autoclose":
			kind = "adl"
		case strings.HasPrefix(o.ClientID, "autoclose-"):
			kind = "liq"
		}
		if kind == "" {
			return nil
		}
		if o.Status != "NEW" { // 알림은 NEW 에서 1회 — 실제 사건에서 NEW 가 오는지 운영 로그로 확인할 수 있게 남긴다
			logger.Infof("[Binance UserStream] %s 주문 후속 이벤트: symbol=%s c=%s x=%s X=%s", kind, o.Symbol, o.ClientID, o.ExecType, o.Status)
			return nil
		}
		side := ""
		switch o.Side { // 청산 주문 방향의 반대가 포지션 방향
		case "BUY":
			side = "short"
		case "SELL":
			side = "long"
		default:
			logger.Warnf("[Binance UserStream] %s %s 주문 방향 알 수 없음: %q", o.Symbol, kind, o.Side)
			return nil
		}
		var at time.Time // E 가 없거나 깨지면 zero — 로컬 시각으로 대신하지 않는다
		if ms, err := event.EventTime.Int64(); err == nil {
			at = time.UnixMilli(ms)
		}
		s.onForced(o.Symbol, side, kind, at)
	case "MARGIN_CALL", "ACCOUNT_CONFIG_UPDATE", "TRADE_LITE", "listenKeyExpired":
		if event.EventType == "listenKeyExpired" {
			// listenKey 만료 → 즉시 재연결
			return fmt.Errorf("listenKey 만료 — 재연결 필요")
		}
		logger.Debugf("[Binance UserStream] 이벤트 무시: %s", event.EventType)
	default:
		logger.Debugf("[Binance UserStream] 알 수 없는 이벤트: %s", event.EventType)
	}
	return nil
}

// min returns the smaller of two durations (Go 1.21+ has built-in min, but keep compatible)
func min(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
