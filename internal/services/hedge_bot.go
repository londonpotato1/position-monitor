package services

import (
	"context"
	"fmt"
	"html"
	"sort"
	"strings"

	"github.com/londonpotato1/position-monitor/internal/notify"
)

const (
	hedgeCallbackPrefix = "h:"
	hedgeCallbackList   = "h:list"
	botCallbackHelp     = "help"
)

// botMenuButtons 는 도움말/목록 답장 아래에 붙는 공통 메뉴 버튼.
func botMenuButtons() [][]notify.BotButton {
	return [][]notify.BotButton{{
		{Text: "📋 헷지 포지션", Data: hedgeCallbackList},
		{Text: "📊 차익 현황", Data: arbCallbackRefresh},
		{Text: "❓ 도움말", Data: botCallbackHelp},
	}}
}

// BotCommandMenu 는 텔레그램 입력창의 "/" 메뉴에 등록할 명령 (명령, 설명).
var BotCommandMenu = [][2]string{
	{"hedge", "헷지 포지션 목록"},
	{"arb", "차익(현물-선물 갭) 현황"},
	{"help", "사용 가능한 명령 목록"},
}

// botHelpText 텔레그램 봇이 지원하는 명령 목록. 명령을 추가하면 여기에도 적는다.
const botHelpText = "<b>사용 가능한 명령</b>\n\n" +
	"<b>헷지 포지션</b>\n" +
	"/hedge — 헷지 포지션 목록 (코인별 상세 버튼)\n" +
	"/hedge BTC — 해당 코인 쌍 상세\n\n" +
	"<b>차익 (현물-선물 갭)</b>\n" +
	"/arb — 임계값 이상 갭 현황 (새로고침 버튼)\n" +
	"/arb BTC — 해당 코인 갭만\n\n" +
	"/help — 이 목록"

// NewHedgeBotHandler 는 텔레그램 명령을 헷지 포지션 조회로 연결한다.
//
//	/hedge, /list, /positions → 쌍 목록 (코인별 상세 버튼 포함)
//	/hedge BTC                → 해당 코인의 쌍 상세 전체
//	버튼(h:<pairId>)          → 해당 쌍 상세
func NewHedgeBotHandler(pc *PositionCache) notify.BotHandler {
	return func(input string) notify.BotReply {
		input = strings.TrimSpace(input)
		switch input {
		case botCallbackHelp:
			return notify.BotReply{HTML: botHelpText, Buttons: botMenuButtons()}
		case hedgeCallbackList:
			return hedgeListReply(pc.Get(context.Background()))
		}
		if strings.HasPrefix(input, hedgeCallbackPrefix) {
			return hedgeDetailReply(pc.Get(context.Background()), strings.TrimPrefix(input, hedgeCallbackPrefix), false)
		}
		fields := strings.Fields(input)
		if len(fields) == 0 {
			return notify.BotReply{}
		}
		cmd := strings.ToLower(fields[0])
		if i := strings.Index(cmd, "@"); i >= 0 { // /hedge@MyBot
			cmd = cmd[:i]
		}
		switch cmd {
		case "/start", "/help":
			return notify.BotReply{HTML: botHelpText, Buttons: botMenuButtons()}
		case "/hedge", "/list", "/positions":
			resp := pc.Get(context.Background())
			if len(fields) > 1 {
				return hedgeDetailReply(resp, strings.ToUpper(fields[1]), true)
			}
			return hedgeListReply(resp)
		}
		return notify.BotReply{}
	}
}

func hedgeListReply(resp HedgedPositionsResponse) notify.BotReply {
	if len(resp.Pairs) == 0 {
		return notify.BotReply{HTML: "헷지 포지션이 없습니다."}
	}
	pairs := sortedPairs(resp.Pairs)
	var sb strings.Builder
	var total float64
	var buttons [][]notify.BotButton
	var row []notify.BotButton
	var body strings.Builder
	for _, p := range pairs {
		pnl, _ := pairTotalPnL(p)
		total += pnl
		fmt.Fprintf(&body, "%s <b>%s</b>  %s\n    %s\n\n", pnlIcon(pnl), html.EscapeString(p.Coin), fmtUSD(pnl), pairVenue(p))
		row = append(row, notify.BotButton{Text: p.Coin, Data: hedgeCallbackPrefix + p.PairID})
		if len(row) == 3 {
			buttons, row = append(buttons, row), nil
		}
	}
	if len(row) > 0 {
		buttons = append(buttons, row)
	}
	fmt.Fprintf(&sb, "<b>헷지 포지션 %d건</b>  합계 %s %s\n\n", len(pairs), pnlIcon(total), fmtUSD(total))
	sb.WriteString(body.String())
	if len(resp.FailedExchanges) > 0 {
		sb.WriteString("⚠️ 조회 실패: ")
		for i, f := range resp.FailedExchanges {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(html.EscapeString(f.Exchange + "/" + f.Scope))
		}
		sb.WriteString("\n\n")
	}
	sb.WriteString("아래 버튼으로 코인별 상세를 확인하세요.")
	buttons = append(buttons, []notify.BotButton{{Text: "🔄 새로고침", Data: hedgeCallbackList}, {Text: "❓ 도움말", Data: botCallbackHelp}})
	return notify.BotReply{HTML: sb.String(), Buttons: buttons}
}

// hedgeDetailReply: byCoin=true 면 key 는 코인, 아니면 pairId. 한 코인에 여러 쌍이 있으면 모두 보여준다.
func hedgeDetailReply(resp HedgedPositionsResponse, key string, byCoin bool) notify.BotReply {
	var sb strings.Builder
	for _, p := range sortedPairs(resp.Pairs) {
		if (byCoin && p.Coin != key) || (!byCoin && p.PairID != key) {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\n━━━━━━━━━━\n\n")
		}
		pnl, known := pairTotalPnL(p)
		fmt.Fprintf(&sb, "<b>%s</b> · %s · 매칭 %s\n", html.EscapeString(p.Coin), pairTypeLabel(p), fmtQty(p.MatchedSize))
		fmt.Fprintf(&sb, "<b>총 PnL %s %s</b>", pnlIcon(pnl), fmtUSD(pnl))
		if !known {
			sb.WriteString(" (현물 PnL 미확인, 선물만 반영)")
		}
		sb.WriteString("\n")
		a, b := legOrNil(p.SpotLeg, p.LongLeg), legOrNil(p.FuturesLeg, p.ShortLeg)
		if a != nil {
			sb.WriteString("\n")
			sb.WriteString(formatLeg(a))
		}
		if b != nil {
			sb.WriteString("\n")
			sb.WriteString(formatLeg(b))
		}
	}
	if sb.Len() == 0 {
		return notify.BotReply{HTML: "해당 포지션을 찾을 수 없습니다 (이미 청산됐을 수 있음). /hedge 로 목록을 다시 확인하세요."}
	}
	return notify.BotReply{HTML: sb.String()}
}

// pairTotalPnL 은 쌍의 총 PnL (USD) = 선물 PnL + 현물 PnL. 현물 PnL 을 모르면 known=false (선물분만 합산).
func pairTotalPnL(p HedgedPositionPair) (pnl float64, known bool) {
	pnl, known = p.FuturesPnL, true
	if p.PairType != "futures_futures" && p.SpotLeg != nil {
		if p.SpotLeg.SpotPnlUSD != nil {
			pnl += *p.SpotLeg.SpotPnlUSD
		} else {
			known = false
		}
	}
	return pnl, known
}

func pnlIcon(v float64) string {
	if v < 0 {
		return "🔴"
	}
	return "🟢"
}

// legOrNil: spot_futures 는 SpotLeg/FuturesLeg, futures_futures 는 LongLeg/ShortLeg 를 쓴다.
func legOrNil(primary, alt *HedgedPositionLeg) *HedgedPositionLeg {
	if primary != nil {
		return primary
	}
	return alt
}

func formatLeg(l *HedgedPositionLeg) string {
	var sb strings.Builder
	ex := html.EscapeString(strings.ToUpper(l.Exchange))
	if l.MarketType == "spot" {
		fmt.Fprintf(&sb, "<b>[현물] %s</b>\n  수량 %s", ex, fmtQty(l.Size))
		if l.ValueUSD > 0 {
			fmt.Fprintf(&sb, " (≈$%.2f)", l.ValueUSD)
		}
		if l.SpotPnlUSD != nil {
			fmt.Fprintf(&sb, "\n  PnL %s", fmtUSD(*l.SpotPnlUSD))
		}
		sb.WriteString("\n")
		return sb.String()
	}
	side := html.EscapeString(strings.ToUpper(l.Side))
	fmt.Fprintf(&sb, "<b>[선물] %s</b> %s", ex, side)
	if l.Leverage > 0 {
		fmt.Fprintf(&sb, " %dx", l.Leverage)
	}
	fmt.Fprintf(&sb, "\n  수량 %s\n  진입 %s → 마크 %s", fmtQty(l.Size), fmtPrice(l.EntryPrice), fmtPrice(l.MarkPrice))
	if l.LiquidationPrice != nil && *l.LiquidationPrice > 0 {
		liq := *l.LiquidationPrice
		fmt.Fprintf(&sb, "\n  청산 %s", fmtPrice(liq))
		if l.MarkPrice > 0 {
			fmt.Fprintf(&sb, " (마크 대비 %+.1f%%)", (liq-l.MarkPrice)/l.MarkPrice*100)
		}
	}
	fmt.Fprintf(&sb, "\n  PnL %s\n", fmtUSD(l.PnL))
	return sb.String()
}

func sortedPairs(in []HedgedPositionPair) []HedgedPositionPair {
	out := append([]HedgedPositionPair(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Coin != out[j].Coin {
			return out[i].Coin < out[j].Coin
		}
		return out[i].PairID < out[j].PairID
	})
	return out
}

// pairVenue 는 어느 거래소의 어느 다리인지: "UPBIT 현물 ↔ BINANCE 선물(SHORT)".
func pairVenue(p HedgedPositionPair) string {
	a, b := legOrNil(p.SpotLeg, p.LongLeg), legOrNil(p.FuturesLeg, p.ShortLeg)
	if a == nil || b == nil {
		return ""
	}
	return legVenue(a) + " ↔ " + legVenue(b)
}

func legVenue(l *HedgedPositionLeg) string {
	ex := html.EscapeString(strings.ToUpper(l.Exchange))
	if l.MarketType == "spot" {
		return ex + " 현물"
	}
	return ex + " 선물(" + html.EscapeString(strings.ToUpper(l.Side)) + ")"
}

func pairTypeLabel(p HedgedPositionPair) string {
	if p.PairType == "futures_futures" {
		return "선물-선물"
	}
	return "현물-선물"
}

func fmtQty(v float64) string { return fmt.Sprintf("%.6g", v) }

func fmtUSD(v float64) string {
	if v < 0 {
		return fmt.Sprintf("-$%.2f", -v)
	}
	return fmt.Sprintf("+$%.2f", v)
}
