// Package services - ExportService: 엑셀 내보내기 서비스
package services

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"github.com/xuri/excelize/v2"
)

// ExportService 엑셀 내보내기 서비스
type ExportService struct {
	portfolioSvc *PortfolioService
	snapshotSvc  *SnapshotService
	logger       zerolog.Logger
}

// NewExportService 새 ExportService 생성
func NewExportService(portfolioSvc *PortfolioService, snapshotSvc *SnapshotService, logger zerolog.Logger) *ExportService {
	return &ExportService{
		portfolioSvc: portfolioSvc,
		snapshotSvc:  snapshotSvc,
		logger:       logger.With().Str("component", "export_service").Logger(),
	}
}

// headerStyle 헤더 셀 스타일
func headerStyle(f *excelize.File) int {
	style, _ := f.NewStyle(&excelize.Style{
		Font: &excelize.Font{
			Bold:  true,
			Color: "#FFFFFF",
			Size:  11,
		},
		Fill: excelize.Fill{
			Type:    "pattern",
			Color:   []string{"#4472C4"},
			Pattern: 1,
		},
		Alignment: &excelize.Alignment{
			Horizontal: "center",
		},
	})
	return style
}

// ExportToExcel 현재 포트폴리오 데이터를 xlsx 바이트로 반환
func (s *ExportService) ExportToExcel(ctx context.Context) ([]byte, error) {
	// 포트폴리오 요약 조회
	summary, err := s.portfolioSvc.GetSummary(ctx)
	if err != nil {
		return nil, fmt.Errorf("포트폴리오 요약 조회 실패: %w", err)
	}

	// 자산 분배 조회
	var assets []AssetDistributionItem
	if s.snapshotSvc != nil {
		assets, err = s.snapshotSvc.GetLatestAssetDistribution()
		if err != nil {
			s.logger.Warn().Err(err).Msg("자산 분배 조회 실패, 스킵")
			assets = []AssetDistributionItem{}
		}
	}

	f := excelize.NewFile()
	defer f.Close()

	hdr := headerStyle(f)

	// ========== Sheet 1: 요약 ==========
	summarySheet := "요약"
	f.SetSheetName("Sheet1", summarySheet)

	// 헤더
	f.SetCellValue(summarySheet, "A1", "항목")
	f.SetCellValue(summarySheet, "B1", "값")
	f.SetCellStyle(summarySheet, "A1", "B1", hdr)

	now := time.Now().Format("2006-01-02 15:04:05")
	rows := [][]interface{}{
		{"타임스탬프", now},
		{"총 자산 (USD)", fmt.Sprintf("$%.2f", summary.TotalAssetsUSD)},
		{"현물 (USD)", fmt.Sprintf("$%.2f", summary.TotalSpotUSD)},
		{"선물 마진 (USD)", fmt.Sprintf("$%.2f", summary.TotalFuturesUSD)},
		{"미실현 PnL (USD)", fmt.Sprintf("$%.2f", summary.TotalUnrealizedPnL)},
		{"매칭률 (%)", fmt.Sprintf("%.1f%%", summary.MatchRate)},
		{"헷지 쌍 수", summary.HedgedPairCount},
		{"미매칭 수", summary.UnmatchedCount},
	}
	for i, row := range rows {
		cellA := fmt.Sprintf("A%d", i+2)
		cellB := fmt.Sprintf("B%d", i+2)
		f.SetCellValue(summarySheet, cellA, row[0])
		f.SetCellValue(summarySheet, cellB, row[1])
	}
	f.SetColWidth(summarySheet, "A", "A", 22)
	f.SetColWidth(summarySheet, "B", "B", 20)

	// ========== Sheet 2: 거래소별 ==========
	exchSheet := "거래소별"
	f.NewSheet(exchSheet)

	exchHeaders := []string{"거래소", "현물 (USD)", "선물마진 (USD)", "미실현PnL (USD)", "총합 (USD)", "비율 (%)"}
	for i, h := range exchHeaders {
		cell, _ := excelize.CoordinatesToCellName(i+1, 1)
		f.SetCellValue(exchSheet, cell, h)
	}
	f.SetCellStyle(exchSheet, "A1", colName(len(exchHeaders))+"1", hdr)

	totalUSD := summary.TotalAssetsUSD
	for rowIdx, es := range summary.Exchanges {
		row := rowIdx + 2
		pct := 0.0
		if totalUSD > 0 {
			pct = es.TotalUSD / totalUSD * 100.0
		}
		f.SetCellValue(exchSheet, fmt.Sprintf("A%d", row), strings.ToUpper(es.Exchange))
		f.SetCellValue(exchSheet, fmt.Sprintf("B%d", row), es.SpotValueUSD)
		f.SetCellValue(exchSheet, fmt.Sprintf("C%d", row), es.FuturesMargin)
		f.SetCellValue(exchSheet, fmt.Sprintf("D%d", row), es.UnrealizedPnL)
		f.SetCellValue(exchSheet, fmt.Sprintf("E%d", row), es.TotalUSD)
		f.SetCellValue(exchSheet, fmt.Sprintf("F%d", row), pct)
	}
	f.SetColWidth(exchSheet, "A", "A", 14)
	f.SetColWidth(exchSheet, "B", "F", 18)

	// ========== Sheet 3: 자산별 ==========
	assetSheet := "자산별"
	f.NewSheet(assetSheet)

	assetHeaders := []string{"자산명", "수량", "USD 가치", "비율 (%)"}
	for i, h := range assetHeaders {
		cell, _ := excelize.CoordinatesToCellName(i+1, 1)
		f.SetCellValue(assetSheet, cell, h)
	}
	f.SetCellStyle(assetSheet, "A1", colName(len(assetHeaders))+"1", hdr)

	for rowIdx, item := range assets {
		row := rowIdx + 2
		f.SetCellValue(assetSheet, fmt.Sprintf("A%d", row), item.Asset)
		f.SetCellValue(assetSheet, fmt.Sprintf("B%d", row), item.Amount)
		f.SetCellValue(assetSheet, fmt.Sprintf("C%d", row), item.USDValue)
		f.SetCellValue(assetSheet, fmt.Sprintf("D%d", row), item.Pct)
	}
	f.SetColWidth(assetSheet, "A", "A", 14)
	f.SetColWidth(assetSheet, "B", "D", 18)

	// 바이트로 변환
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, fmt.Errorf("엑셀 파일 생성 실패: %w", err)
	}

	s.logger.Info().
		Int("exchanges", len(summary.Exchanges)).
		Int("assets", len(assets)).
		Msg("엑셀 내보내기 완료")

	return buf.Bytes(), nil
}

// colName 1-based 컬럼 인덱스를 알파벳으로 변환 (1→A, 2→B, ...)
func colName(n int) string {
	name, _ := excelize.ColumnNumberToName(n)
	return name
}
