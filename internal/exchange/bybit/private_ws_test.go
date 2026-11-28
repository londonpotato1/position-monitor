package bybit

import (
	"strings"
	"testing"
	"time"
)

type forcedCall struct {
	symbol, side, kind string
	at                 time.Time
}

func newTestPrivateWS() (*PrivateWS, *int, *[]forcedCall) {
	updates := 0
	var calls []forcedCall
	s := NewPrivateWS(nil, func() { updates++ }, func(symbol, side, kind string, at time.Time) {
		calls = append(calls, forcedCall{symbol, side, kind, at})
	})
	return s, &updates, &calls
}

// execElem execution topic data 원소 1개 (docs 예시 필드, id 값만 자리표시)
func execElem(category, symbol, side, execType, createType string) string {
	r := strings.NewReplacer("{cat}", category, "{s}", symbol, "{side}", side, "{et}", execType, "{ct}", createType)
	return r.Replace(`{"category":"{cat}","symbol":"{s}","execFee":"0.005061","execId":"exec-1","execPrice":"0.3374","execQty":"25","execType":"{et}","execValue":"8.435","isMaker":false,"feeRate":"0.0006","tradeIv":"","markIv":"","blockTradeId":"","markPrice":"0.3391","indexPrice":"","underlyingPrice":"","leavesQty":"0","orderId":"order-1","orderLinkId":"","orderPrice":"0.3207","orderQty":"25","orderType":"Market","stopOrderType":"UNKNOWN","side":"{side}","execTime":"1672364174443","isLeverage":"0","closedSize":"25","seq":4688002127,"createType":"{ct}"}`)
}

func execMsg(elems ...string) []byte {
	return []byte(`{"id":"msg-1","topic":"execution","creationTime":1672364174455,"data":[` + strings.Join(elems, ",") + `]}`)
}

func TestHandleMessageForcedExecutions(t *testing.T) {
	wantAt := time.UnixMilli(1672364174443)
	cases := []struct {
		name string
		msg  []byte
		want []forcedCall
	}{
		{"AdlTrade", execMsg(execElem("linear", "WLFIUSDT", "Buy", "AdlTrade", "CreateByAdl_PassThrough")), []forcedCall{{"WLFIUSDT", "short", "adl", wantAt}}},
		{"BustTrade", execMsg(execElem("linear", "BTCUSDT", "Sell", "BustTrade", "CreateByTakeOver_PassThrough")), []forcedCall{{"BTCUSDT", "long", "liq", wantAt}}},
		{"Trade+CreateByLiq", execMsg(execElem("linear", "BTCUSDT", "Sell", "Trade", "CreateByLiq")), []forcedCall{{"BTCUSDT", "long", "liq", wantAt}}},
		{"Trade+CreateByAdl_PassThrough", execMsg(execElem("linear", "WLFIUSDT", "Buy", "Trade", "CreateByAdl_PassThrough")), []forcedCall{{"WLFIUSDT", "short", "adl", wantAt}}},
		{"Trade+CreateByTakeOver_PassThrough", execMsg(execElem("linear", "BTCUSDT", "Buy", "Trade", "CreateByTakeOver_PassThrough")), []forcedCall{{"BTCUSDT", "short", "liq", wantAt}}},
		{"Trade+CreateByUser", execMsg(execElem("linear", "BTCUSDT", "Sell", "Trade", "CreateByUser")), nil},
		{"spot AdlTrade-looking", execMsg(execElem("spot", "WLFIUSDT", "Buy", "AdlTrade", "")), nil},
		{"two elements, one adl", execMsg(execElem("linear", "BTCUSDT", "Sell", "Trade", "CreateByUser"), execElem("linear", "WLFIUSDT", "Buy", "AdlTrade", "CreateByAdl_PassThrough")), []forcedCall{{"WLFIUSDT", "short", "adl", wantAt}}},
		{"unknown side", execMsg(execElem("linear", "WLFIUSDT", "", "AdlTrade", "CreateByAdl_PassThrough")), nil},
		// execTime 이 깨지면 zero time — 로컬 시각으로 채우지 않는다
		{"bad execTime", execMsg(strings.Replace(execElem("linear", "WLFIUSDT", "Buy", "AdlTrade", ""), "1672364174443", "x", 1)), []forcedCall{{"WLFIUSDT", "short", "adl", time.Time{}}}},
		{"malformed", []byte(`{"topic":"execution","data":[{"category":`), nil},
		{"malformed data", []byte(`{"topic":"execution","data":"AdlTrade"}`), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, updates, calls := newTestPrivateWS()
			s.handleMessage(tc.msg)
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
				t.Fatalf("onUpdate called %d times for execution", *updates)
			}
		})
	}
}

func TestHandleMessagePositionStillTriggersUpdate(t *testing.T) {
	s, updates, calls := newTestPrivateWS()
	s.handleMessage([]byte(`{"id":"msg-2","topic":"position","creationTime":1697682317044,"data":[{"positionIdx":0,"tradeMode":0,"riskId":1,"riskLimitValue":"2000000","symbol":"BTCUSDT","side":"","size":"0","entryPrice":"0","leverage":"10","positionValue":"0","markPrice":"28184.5","positionStatus":"Normal","category":"linear","seq":8172810295}]}`))
	if *updates != 1 || len(*calls) != 0 {
		t.Fatalf("position: updates=%d forced=%+v, want 1 and none", *updates, *calls)
	}
	// 같은 스트림에서 ADL 체결은 콜백만 (onUpdate 는 늘지 않음) — 위 판정이 미구현으로 통과하지 않게 짝 지음
	s.handleMessage(execMsg(execElem("linear", "WLFIUSDT", "Buy", "AdlTrade", "CreateByAdl_PassThrough")))
	if *updates != 1 || len(*calls) != 1 {
		t.Fatalf("after ADL: updates=%d forced=%+v, want 1 and one call", *updates, *calls)
	}
}
