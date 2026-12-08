package services

import (
	"fmt"
	"html"
	"strings"

	"github.com/londonpotato1/position-monitor/internal/gap"
	"github.com/londonpotato1/position-monitor/internal/notify"
)

const (
	arbCallbackRefresh = "a:refresh"
	arbBotMaxRows      = 15
)

// NewArbitrageBotHandler 는 텔레그램 /arb 명령을 현물-선물 갭 현황 조회로 연결한다.
//
//	/arb, /gap, /arbitrage → 현재 임계값 이상 갭 상위 목록 (새로고침 버튼 포함)
//	/arb BTC              → 해당 코인의 갭만
//	버튼(a:refresh)        → 목록 새로고침
//
// 스캐너는 앱 시작 후 늦게 만들어지거나 꺼져 있을 수 있어 getter 로 받는다. 처리할 입력이 아니면 빈 답장을 돌려준다.
func NewArbitrageBotHandler(get func() *ArbitrageScanner) notify.BotHandler {
	return func(input string) notify.BotReply {
		input = strings.TrimSpace(input)
		if input == arbCallbackRefresh {
			return arbReply(get, "")
		}
		fields := strings.Fields(input)
		if len(fields) == 0 {
			return notify.BotReply{}
		}
		cmd := strings.ToLower(fields[0])
		if i := strings.Index(cmd, "@"); i >= 0 {
			cmd = cmd[:i]
		}
		switch cmd {
		case "/arb", "/gap", "/arbitrage":
			coin := ""
			if len(fields) > 1 {
				coin = strings.ToUpper(fields[1])
			}
			return arbReply(get, coin)
		}
		return notify.BotReply{}
	}
}

func arbReply(get func() *ArbitrageScanner, coin string) notify.BotReply {
	s := get()
	if s == nil {
		return notify.BotReply{HTML: "차익 스캐너가 꺼져 있습니다. config.yaml 의 arbitrage.enabled 를 확인하세요."}
	}
	opps := s.Opportunities()
	if coin != "" {
		var f []gap.Opportunity
		for _, o := range opps {
			if o.Coin == coin {
				f = append(f, o)
			}
		}
		opps = f
	}
	buttons := [][]notify.BotButton{{{Text: "🔄 새로고침", Data: arbCallbackRefresh}, {Text: "📋 헷지 포지션", Data: hedgeCallbackList}, {Text: "❓ 도움말", Data: botCallbackHelp}}}
	if len(opps) == 0 {
		msg := "임계값 이상의 갭이 없습니다."
		if coin != "" {
			msg = html.EscapeString(coin) + " 갭이 없습니다."
		}
		return notify.BotReply{HTML: msg, Buttons: buttons}
	}

	var sb strings.Builder
	coins := map[string]bool{}
	for _, o := range opps {
		coins[o.Coin] = true
	}
	fmt.Fprintf(&sb, "<b>차익 현황 %d건</b> (%d코인)\n\n", len(opps), len(coins))
	for i, o := range opps {
		if i >= arbBotMaxRows {
			fmt.Fprintf(&sb, "… 외 %d건 (/arb 코인명 으로 개별 조회)", len(opps)-arbBotMaxRows)
			break
		}
		stale := ""
		if o.Stale {
			stale = " ⏳" // 임계값 아래로 내려갔지만 유지 시간 안
		}
		fmt.Fprintf(&sb, "<b>%s</b> %+.2f%%%s · %s\n    %s → %s · %s",
			html.EscapeString(o.Coin), o.GapPct, stale, arbTypeLabel(o),
			html.EscapeString(o.SpotEx), html.EscapeString(o.FutEx), arbActionLabel(o))
		if o.L1USDT > 0 {
			fmt.Fprintf(&sb, " · $%.0f", o.L1USDT)
		}
		sb.WriteString("\n\n")
	}
	return notify.BotReply{HTML: strings.TrimRight(sb.String(), "\n"), Buttons: buttons}
}

func arbTypeLabel(o gap.Opportunity) string {
	switch {
	case o.Direction == gap.DirSpotRich && o.Kimchi:
		return "김프"
	case o.Kimchi:
		return "역프"
	case o.Direction == gap.DirSpotRich:
		return "현물 고평가"
	}
	return "선물 고평가"
}

func arbActionLabel(o gap.Opportunity) string {
	if o.Direction == gap.DirSpotRich {
		return "현물 매도+선물 매수"
	}
	return "현물 매수+선물 매도"
}
