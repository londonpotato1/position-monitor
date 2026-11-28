package binance

import (
	"strings"
	"testing"
	"time"
)

type forcedCall struct {
	symbol, side, kind string
	at                 time.Time
}

func newTestUserStream() (*UserStream, *int, *[]forcedCall) {
	updates := 0
	var calls []forcedCall
	s := NewUserStream(nil, func() { updates++ }, func(symbol, side, kind string, at time.Time) {
		calls = append(calls, forcedCall{symbol, side, kind, at})
	})
	return s, &updates, &calls
}

// orderUpdate ORDER_TRADE_UPDATE payload (docs 예시 필드 순서: x 다음 X)
func orderUpdate(symbol, clientID, side, execType, status string) []byte {
	r := strings.NewReplacer("{s}", symbol, "{c}", clientID, "{S}", side, "{x}", execType, "{X}", status)
	return []byte(r.Replace(`{"e":"ORDER_TRADE_UPDATE","E":1568879465651,"T":1568879465650,"o":{"s":"{s}","c":"{c}","S":"{S}","o":"MARKET","f":"GTC","q":"0.001","p":"0","ap":"0","sp":"0","x":"{x}","X":"{X}","i":8886774,"l":"0","z":"0","L":"0","N":"USDT","n":"0","T":1568879465650,"t":0,"b":"0","a":"0","m":false,"R":true,"wt":"CONTRACT_PRICE","ot":"MARKET","ps":"BOTH","cp":false,"rp":"0","pP":false,"si":0,"ss":0,"V":"NONE","pm":"NONE","gtd":0}}`))
}

func TestHandleMessageForcedOrders(t *testing.T) {
	wantAt := time.UnixMilli(1568879465651)
	cases := []struct {
		name string
		msg  []byte
		want []forcedCall
	}{
		{"adl", orderUpdate("WLFIUSDT", "adl_autoclose", "BUY", "NEW", "NEW"), []forcedCall{{"WLFIUSDT", "short", "adl", wantAt}}},
		{"liq", orderUpdate("BTCUSDT", "autoclose-123", "SELL", "NEW", "NEW"), []forcedCall{{"BTCUSDT", "long", "liq", wantAt}}},
		{"adl filled", orderUpdate("WLFIUSDT", "adl_autoclose", "BUY", "TRADE", "FILLED"), nil},
		{"liq filled", orderUpdate("BTCUSDT", "autoclose-123", "SELL", "TRADE", "FILLED"), nil},
		// encoding/json 은 키를 대소문자 무시로도 맞춤 — X 뒤에 오는 x 가 상태를 덮으면 안 된다
		{"liq filled, x after X", []byte(`{"e":"ORDER_TRADE_UPDATE","E":1568879465651,"o":{"s":"BTCUSDT","c":"autoclose-123","S":"SELL","X":"FILLED","x":"NEW"}}`), nil},
		{"ordinary order", orderUpdate("BTCUSDT", "web_abc123", "SELL", "NEW", "NEW"), nil},
		{"settlement", orderUpdate("BTCUSDT", "settlement_autoclose-1", "SELL", "NEW", "NEW"), nil},
		{"malformed", []byte(`{"e":"ORDER_TRADE_UPDATE","E":1568879465651,"o":{"s":`), nil},
		{"malformed order object", []byte(`{"e":"ORDER_TRADE_UPDATE","E":1568879465651,"o":"adl_autoclose"}`), nil},
		{"unknown side", orderUpdate("WLFIUSDT", "adl_autoclose", "XX", "NEW", "NEW"), nil},
		// E 가 없으면 zero time — 로컬 시각으로 채우지 않는다
		{"adl without E", []byte(`{"e":"ORDER_TRADE_UPDATE","o":{"s":"WLFIUSDT","c":"adl_autoclose","S":"BUY","x":"NEW","X":"NEW"}}`), []forcedCall{{"WLFIUSDT", "short", "adl", time.Time{}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, updates, calls := newTestUserStream()
			if err := s.handleMessage(tc.msg); err != nil {
				t.Fatalf("handleMessage error: %v", err)
			}
			if len(*calls) != len(tc.want) {
				t.Fatalf("forced calls = %+v, want %+v", *calls, tc.want)
			}
			for i, c := range *calls {
				w := tc.want[i]
				if c.symbol != w.symbol || c.side != w.side || c.kind != w.kind || !c.at.Equal(w.at) {
					t.Fatalf("forced call %d = %+v, want %+v", i, c, w)
				}
			}
			if *updates != 0 {
				t.Fatalf("onUpdate called %d times for ORDER_TRADE_UPDATE", *updates)
			}
		})
	}
}

// ACCOUNT_UPDATE → onUpdate 는 사용자 결정 전까지 보류 (운영 동작 유지), listenKeyExpired 는 재연결
func TestHandleMessageAccountUpdateHeld(t *testing.T) {
	s, updates, calls := newTestUserStream()
	msg := []byte(`{"e":"ACCOUNT_UPDATE","E":1564745798939,"T":1564745798938,"a":{"m":"ORDER","B":[],"P":[{"s":"BTCUSDT","pa":"0","ep":"0","cr":"0","up":"0","mt":"cross","iw":"0","ps":"BOTH"}]}}`)
	if err := s.handleMessage(msg); err != nil {
		t.Fatalf("handleMessage error: %v", err)
	}
	if *updates != 0 || len(*calls) != 0 {
		t.Fatalf("ACCOUNT_UPDATE: updates=%d forced=%+v, want no onUpdate and no forced callback", *updates, *calls)
	}
	// 같은 스트림에서 ADL 주문은 콜백 — 위 부정 판정이 미구현으로 통과하지 않게 짝 지음
	if err := s.handleMessage(orderUpdate("WLFIUSDT", "adl_autoclose", "BUY", "NEW", "NEW")); err != nil {
		t.Fatalf("handleMessage error: %v", err)
	}
	if *updates != 0 || len(*calls) != 1 {
		t.Fatalf("after ADL: updates=%d forced=%+v, want 0 and one call", *updates, *calls)
	}
	// listenKey 만료 (docs 예시는 E 가 문자열) → 세션 종료(에러) 로 재연결
	if err := s.handleMessage([]byte(`{"e":"listenKeyExpired","E":"1736996475556","listenKey":"k"}`)); err == nil {
		t.Fatal("listenKeyExpired: want error (reconnect), got nil")
	}
}
