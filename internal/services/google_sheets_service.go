// Package services - GoogleSheetsService: Google Sheets 연동 서비스
package services

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/londonpotato1/position-monitor/internal/config"

	"github.com/rs/zerolog"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

// GoogleSheetsService Google Sheets 연동 서비스
type GoogleSheetsService struct {
	enabled       bool
	credFile      string
	spreadsheetID string
	logger        zerolog.Logger
}

// NewGoogleSheetsService 새 GoogleSheetsService 생성
func NewGoogleSheetsService(cfg config.GoogleSheetsConfig, logger zerolog.Logger) *GoogleSheetsService {
	return &GoogleSheetsService{
		enabled:       cfg.Enabled,
		credFile:      cfg.CredentialsFile,
		spreadsheetID: cfg.SpreadsheetID,
		logger:        logger.With().Str("component", "google_sheets_service").Logger(),
	}
}

// IsEnabled Google Sheets 연동 활성화 여부
func (s *GoogleSheetsService) IsEnabled() bool {
	return s.enabled && s.credFile != "" && s.spreadsheetID != ""
}

// newSheetsClient 서비스 계정 인증으로 Sheets 클라이언트 생성
func (s *GoogleSheetsService) newSheetsClient(ctx context.Context) (*sheets.Service, error) {
	svc, err := sheets.NewService(ctx,
		option.WithCredentialsFile(s.credFile),
		option.WithScopes(sheets.SpreadsheetsScope),
	)
	if err != nil {
		return nil, fmt.Errorf("Sheets 클라이언트 생성 실패: %w", err)
	}
	return svc, nil
}

// AppendRow 스프레드시트에 행 추가
func (s *GoogleSheetsService) AppendRow(data []interface{}) error {
	if !s.IsEnabled() {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	svc, err := s.newSheetsClient(ctx)
	if err != nil {
		return err
	}

	rowValues := make([]interface{}, len(data))
	copy(rowValues, data)

	valueRange := &sheets.ValueRange{
		Values: [][]interface{}{rowValues},
	}

	_, err = svc.Spreadsheets.Values.
		Append(s.spreadsheetID, "Sheet1!A1", valueRange).
		ValueInputOption("USER_ENTERED").
		InsertDataOption("INSERT_ROWS").
		Context(ctx).
		Do()
	if err != nil {
		return fmt.Errorf("Google Sheets 행 추가 실패: %w", err)
	}

	s.logger.Info().Msg("Google Sheets 행 추가 완료")
	return nil
}

// SyncSnapshot 포트폴리오 요약을 Google Sheets에 행으로 추가
func (s *GoogleSheetsService) SyncSnapshot(summary *PortfolioSummary) error {
	if !s.IsEnabled() {
		return nil
	}
	if summary == nil {
		return nil
	}

	now := time.Now()
	dateStr := now.Format("2006-01-02")
	timeStr := now.Format("15:04:05")

	// 거래소별 총합 컬럼 구성
	exchTotals := make(map[string]float64)
	for _, es := range summary.Exchanges {
		exchTotals[strings.ToLower(es.Exchange)] = es.TotalUSD
	}

	row := []interface{}{
		dateStr,
		timeStr,
		summary.TotalAssetsUSD,
		summary.TotalSpotUSD,
		summary.TotalFuturesUSD,
		summary.TotalUnrealizedPnL,
		summary.MatchRate,
		summary.HedgedPairCount,
		summary.UnmatchedCount,
	}

	// 주요 거래소 순서대로 추가
	for _, name := range []string{"binance", "bybit", "okx", "upbit", "bithumb", "gate", "bitget", "htx", "mexc", "kucoin"} {
		row = append(row, exchTotals[name])
	}

	return s.AppendRow(row)
}
