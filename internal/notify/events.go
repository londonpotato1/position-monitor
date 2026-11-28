package notify

import (
	"fmt"
	"strings"
)

// FormatCloseNotification 청산 완료 알림 메시지 포맷
func FormatCloseNotification(coin, spotExchange, futuresExchange string, size, pnl float64, status string) string {
	sign := "+"
	if pnl < 0 {
		sign = ""
	}
	emoji := "✅"
	if pnl < 0 {
		emoji = "📉"
	}

	return fmt.Sprintf(
		"[포지션매니저] %s 청산 완료\n"+
			"• 코인: <b>%s</b>\n"+
			"• 현물: %s / 선물: %s\n"+
			"• 수량: %.4f\n"+
			"• PnL: <b>%s%.2f USDT</b>\n"+
			"• 상태: %s",
		emoji, coin, spotExchange, futuresExchange, size, sign, pnl, status,
	)
}

// FormatRuleTriggerNotification 자동 규칙 트리거 알림 메시지 포맷
func FormatRuleTriggerNotification(ruleName, coin string, currentValue, threshold float64, action string) string {
	return fmt.Sprintf(
		"[포지션매니저] ⚡ 자동 규칙 실행\n"+
			"• 규칙: <b>%s</b>\n"+
			"• 코인: %s\n"+
			"• 현재값: %.4f\n"+
			"• 임계값: %.4f\n"+
			"• 조치: %s",
		ruleName, coin, currentValue, threshold, action,
	)
}

// FormatUnmatchedAlert 대규모 미매칭 감지 알림 메시지 포맷
func FormatUnmatchedAlert(exchange, symbol string, size, valueUSD float64) string {
	return fmt.Sprintf(
		"[포지션매니저] ⚠️ 미매칭 포지션 감지\n"+
			"• 거래소: %s\n"+
			"• 심볼: <b>%s</b>\n"+
			"• 수량: %.4f\n"+
			"• 평가금액: $%.2f",
		exchange, symbol, size, valueUSD,
	)
}

// FormatDailySummary 일일 포트폴리오 요약 알림 메시지 포맷
func FormatDailySummary(totalAssets float64, totalPnL float64, matchRate float64, unmatchedCount int) string {
	pnlSign := "+"
	if totalPnL < 0 {
		pnlSign = ""
	}
	return fmt.Sprintf(
		"[포지션매니저] 📊 일일 요약\n"+
			"• 총 자산: $%.2f\n"+
			"• 총 PnL: <b>%s%.2f USDT</b>\n"+
			"• 매칭률: %.1f%%\n"+
			"• 미매칭: %d개",
		totalAssets, pnlSign, totalPnL, matchRate, unmatchedCount,
	)
}

// ExchangeReportItem 거래소별 리포트 항목
type ExchangeReportItem struct {
	Name     string
	TotalUSD float64
	Pct      float64
}

// PositionReportItem 선물 포지션 리포트 항목
type PositionReportItem struct {
	Symbol   string
	Side     string
	PnL      float64
	Exchange string
}

// FormatEnhancedDailyReport 강화된 일일 포트폴리오 리포트 메시지 포맷 (HTML)
func FormatEnhancedDailyReport(
	totalAssets float64,
	change24h float64,
	changePct float64,
	exchanges []ExchangeReportItem,
	topPositions []PositionReportItem,
	matchRate float64,
	cumulativeReturn float64,
) string {
	var sb strings.Builder

	// 헤더
	sb.WriteString("<b>📊 일일 포트폴리오 리포트</b>\n")
	sb.WriteString("━━━━━━━━━━━━━━━\n")

	// 총 자산
	sb.WriteString(fmt.Sprintf("<b>총 자산:</b> $%.2f\n", totalAssets))

	// 24h 변동
	changeEmoji := "🟢"
	changeSign := "+"
	if change24h < 0 {
		changeEmoji = "🔴"
		changeSign = ""
	}
	sb.WriteString(fmt.Sprintf("<b>24h 변동:</b> %s %s$%.2f (%s%.2f%%)\n",
		changeEmoji, changeSign, change24h, changeSign, changePct))

	// 누적 수익률
	cumulSign := "+"
	if cumulativeReturn < 0 {
		cumulSign = ""
	}
	sb.WriteString(fmt.Sprintf("<b>누적 수익률:</b> %s%.1f%%\n", cumulSign, cumulativeReturn))

	// 거래소별 현황
	if len(exchanges) > 0 {
		sb.WriteString("\n<b>거래소별 현황:</b>\n")
		for i, ex := range exchanges {
			prefix := "├"
			if i == len(exchanges)-1 {
				prefix = "└"
			}
			sb.WriteString(fmt.Sprintf("%s %s: $%.0f (%.1f%%)\n",
				prefix, ex.Name, ex.TotalUSD, ex.Pct))
		}
	}

	// Top 선물 포지션
	if len(topPositions) > 0 {
		sb.WriteString("\n<b>Top 선물 포지션:</b>\n")
		for i, pos := range topPositions {
			prefix := "├"
			if i == len(topPositions)-1 {
				prefix = "└"
			}
			pnlSign := "+"
			if pos.PnL < 0 {
				pnlSign = ""
			}
			sb.WriteString(fmt.Sprintf("%s %s %s %s$%.1f (%s)\n",
				prefix, pos.Symbol, pos.Side, pnlSign, pos.PnL, pos.Exchange))
		}
	}

	// 매칭률
	sb.WriteString(fmt.Sprintf("\n<b>매칭률:</b> %.1f%%", matchRate))

	return sb.String()
}
