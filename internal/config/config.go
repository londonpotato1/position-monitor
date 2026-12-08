package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"
)

// SupportedExchanges 지원 거래소 목록
var SupportedExchanges = []string{
	"binance", "bybit", "okx", "gate", "bitget",
	"mexc", "kucoin", "htx", "hyperliquid", "lighter",
	"upbit", "bithumb",
}

// DomesticExchanges 국내 거래소 (현물만 지원)
var DomesticExchanges = []string{"upbit", "bithumb"}

// UpbitConfig 업비트 설정
type UpbitConfig struct {
	APIKey    string `mapstructure:"api_key" yaml:"api_key"`
	APISecret string `mapstructure:"api_secret" yaml:"api_secret"`
	Enabled   bool   `mapstructure:"enabled" yaml:"enabled"`
}

// BithumbConfig 빗썸 설정
type BithumbConfig struct {
	APIKey    string `mapstructure:"api_key" yaml:"api_key"`
	APISecret string `mapstructure:"api_secret" yaml:"api_secret"`
	Enabled   bool   `mapstructure:"enabled" yaml:"enabled"`
}

// ExchangeConfig 해외 거래소 설정
type ExchangeConfig struct {
	Name              string `mapstructure:"name" yaml:"name"`
	APIKey            string `mapstructure:"api_key" yaml:"api_key"`
	APISecret         string `mapstructure:"api_secret" yaml:"api_secret"`
	Passphrase        string `mapstructure:"passphrase" yaml:"passphrase"`
	Ed25519PrivateKey string `mapstructure:"ed25519_private_key" yaml:"ed25519_private_key"` // base64 Ed25519 private key seed
	WSAPIKey          string `mapstructure:"ws_api_key" yaml:"ws_api_key"`                   // WS 주문용 API key (Binance Ed25519 전용)
	Enabled           bool   `mapstructure:"enabled" yaml:"enabled"`
}

// TelegramConfig 텔레그램 설정 (기본 비활성).
// 토큰/채팅 ID 는 TELEGRAM_BOT_TOKEN / TELEGRAM_CHAT_ID 환경변수로 주입, SaveConfig 는 저장하지 않음.
type TelegramConfig struct {
	Enabled          bool   `mapstructure:"enabled" yaml:"enabled"`
	BotToken         string `mapstructure:"bot_token" yaml:"bot_token"`
	ChatID           string `mapstructure:"chat_id" yaml:"chat_id"`
	OnClose          bool   `mapstructure:"on_close" yaml:"on_close"`
	OnRuleTrigger    bool   `mapstructure:"on_rule_trigger" yaml:"on_rule_trigger"`
	OnUnmatchedAlert bool   `mapstructure:"on_unmatched_alert" yaml:"on_unmatched_alert"`
	DailySummary     bool   `mapstructure:"daily_summary" yaml:"daily_summary"`
}

// PositionConfig 포지션 관리 설정
type PositionConfig struct {
	RefreshInterval    int     `mapstructure:"refresh_interval" yaml:"refresh_interval"`
	HideSmallThreshold float64 `mapstructure:"hide_small_threshold" yaml:"hide_small_threshold"`
}

// LoggingConfig 로깅 설정
type LoggingConfig struct {
	Level string `mapstructure:"level" yaml:"level"`
	File  string `mapstructure:"file" yaml:"file"`
}

// GoogleSheetsConfig Google Sheets 연동 설정
type GoogleSheetsConfig struct {
	Enabled         bool   `mapstructure:"enabled" yaml:"enabled" json:"enabled"`
	CredentialsFile string `mapstructure:"credentials_file" yaml:"credentials_file" json:"credentialsFile"`
	SpreadsheetID   string `mapstructure:"spreadsheet_id" yaml:"spreadsheet_id" json:"spreadsheetId"`
}

// CloseWalk close_walk 청산 호가창 walk 설정.
type CloseWalk struct {
	Enabled                 bool    `mapstructure:"enabled" yaml:"enabled"`
	AbsorptionRate          float64 `mapstructure:"absorption_rate" yaml:"absorption_rate"`
	ImmediateSlippageCapPct float64 `mapstructure:"immediate_slippage_cap_pct" yaml:"immediate_slippage_cap_pct"`
	StaleThresholdMs        int     `mapstructure:"stale_threshold_ms" yaml:"stale_threshold_ms"`
}

// ArbitrageConfig 현물-선물 갭 감지(arbitrage scanner) 설정.
// 바이낸스 선물 24h 거래대금 상위 코인을 대상으로, 연결된 모든 현물×선물 거래소 조합의 갭을 감시한다.
// 구독 수가 늘어나므로 기본 off (opt-in).
type ArbitrageConfig struct {
	Enabled            bool    `mapstructure:"enabled" yaml:"enabled"`
	TopN               int     `mapstructure:"top_n" yaml:"top_n"`                               // 바이낸스 거래대금 상위 N 코인
	MinGapPct          float64 `mapstructure:"min_gap_pct" yaml:"min_gap_pct"`                   // 알림 임계 갭 (%)
	MinNotionalUSDT    float64 `mapstructure:"min_notional_usdt" yaml:"min_notional_usdt"`       // 최우선 호가 체결 가능 규모 하한 (USDT). 0 = 검사 안 함
	ScanIntervalSec    int     `mapstructure:"scan_interval_sec" yaml:"scan_interval_sec"`       // 스캔 주기
	ConfirmScans       int     `mapstructure:"confirm_scans" yaml:"confirm_scans"`               // 임계 이상이 연속 N회 관측돼야 알림 (WS 순간 튐 방지)
	CooldownMin        int     `mapstructure:"cooldown_min" yaml:"cooldown_min"`                 // 같은 조합 재알림 최소 간격
	UniverseRefreshMin int     `mapstructure:"universe_refresh_min" yaml:"universe_refresh_min"` // 상위 코인 목록 갱신 주기
	NotifyTelegram     bool    `mapstructure:"notify_telegram" yaml:"notify_telegram"`
}

// Config 전체 설정
type Config struct {
	// 국내 거래소 설정
	Upbit   UpbitConfig   `mapstructure:"upbit" yaml:"upbit"`
	Bithumb BithumbConfig `mapstructure:"bithumb" yaml:"bithumb"`

	// 해외 거래소 설정 (이름 -> ExchangeConfig)
	Exchanges map[string]ExchangeConfig `mapstructure:"exchanges" yaml:"exchanges"`

	// 텔레그램 설정
	Telegram TelegramConfig `mapstructure:"telegram" yaml:"telegram"`

	// 포지션 관리 설정
	Position PositionConfig `mapstructure:"position" yaml:"position"`

	// 로깅 설정
	Logging LoggingConfig `mapstructure:"logging" yaml:"logging"`

	// Google Sheets 설정
	GoogleSheets GoogleSheetsConfig `mapstructure:"google_sheets" yaml:"google_sheets"`

	// close_walk 청산 호가창 walk 설정 (기본 enabled=false 안전 배포)
	CloseWalk CloseWalk `mapstructure:"close_walk" yaml:"close_walk"`

	// 현물-선물 갭 감지 (기본 enabled=false)
	Arbitrage ArbitrageConfig `mapstructure:"arbitrage" yaml:"arbitrage"`

	// 병렬 청산(해외-해외) 동작 제어. 한쪽 실패 시 재시도 롤백.
	ParallelMarketOrder  bool `mapstructure:"parallel_market_order" yaml:"parallel_market_order"`     // default true
	MarketOrderTimeoutMs int  `mapstructure:"market_order_timeout_ms" yaml:"market_order_timeout_ms"` // default 5000
	RollbackRetries      int  `mapstructure:"rollback_retries" yaml:"rollback_retries"`               // default 2

	// 미매칭 청산 슬리피지 허용 범위 (%). 오더북 소화 평균가 vs best price 차이가 이 값 초과 시 주문 차단.
	// 기본 0.3 — 변동성 높을 때 0.3% 이내 기준 적용.
	MaxSlippagePct float64 `mapstructure:"maxSlippagePct" yaml:"maxSlippagePct"` // default 0.3
}

// DefaultConfig 기본 설정 반환
func DefaultConfig() *Config {
	exchanges := make(map[string]ExchangeConfig)
	for _, name := range SupportedExchanges {
		if name == "upbit" || name == "bithumb" {
			continue
		}
		exchanges[name] = ExchangeConfig{Name: name}
	}

	return &Config{
		Exchanges: exchanges,
		Position: PositionConfig{
			RefreshInterval:    5,
			HideSmallThreshold: 1.0,
		},
		Logging: LoggingConfig{
			Level: "info",
			File:  "logs/position_manager.log",
		},
		CloseWalk: CloseWalk{
			Enabled:                 false,
			AbsorptionRate:          40.0,
			ImmediateSlippageCapPct: 0.5,
			StaleThresholdMs:        2000,
		},
		Arbitrage:            defaultArbitrage(),
		ParallelMarketOrder:  true,
		MarketOrderTimeoutMs: 5000,
		RollbackRetries:      2,
		MaxSlippagePct:       0.3,
	}
}

// defaultArbitrage 갭 감지 기본값. enabled 는 false (구독 수 증가 때문에 opt-in).
func defaultArbitrage() ArbitrageConfig {
	return ArbitrageConfig{
		Enabled:            false,
		TopN:               30,
		MinGapPct:          1.0,
		MinNotionalUSDT:    300,
		ScanIntervalSec:    5,
		ConfirmScans:       2,
		CooldownMin:        10,
		UniverseRefreshMin: 30,
		NotifyTelegram:     true,
	}
}

// resolveConfigPath config.yaml 경로 탐색 (실행파일 기준 -> 현재 디렉토리 순)
func resolveConfigPath(path string) string {
	// 1) 절대경로거나 현재 디렉토리에 존재하면 그대로 사용
	if filepath.IsAbs(path) {
		return path
	}
	if _, err := os.Stat(path); err == nil {
		return path
	}
	// 2) 실행 파일과 같은 디렉토리
	if exe, err := exec.LookPath(os.Args[0]); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), path)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	// 3) .app 번들: Contents/MacOS/ -> Contents/Resources 또는 번들 외부 bin/
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		// .app/Contents/MacOS/ -> Contents/Resources/
		candidate := filepath.Join(exeDir, "..", "Resources", path)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		// .app/Contents/MacOS/ -> 번들 루트(../../) 옆 bin/
		candidate = filepath.Join(exeDir, "..", "..", "..", path)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		// 실행파일 위치 기준 상위 디렉토리
		candidate = filepath.Join(exeDir, "..", path)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return path
}

// validateNoPlaintextKeys config.yaml에 평문 API 키가 있으면 에러 반환.
// viper.BindEnv/AutomaticEnv 적용 전 raw yaml 파싱 결과에 대해서만 호출할 것.
func validateNoPlaintextKeys(cfg *Config) error {
	if cfg.Upbit.APIKey != "" || cfg.Upbit.APISecret != "" {
		return fmt.Errorf("Upbit API key/secret must not be in config.yaml (use .env)")
	}
	if cfg.Bithumb.APIKey != "" || cfg.Bithumb.APISecret != "" {
		return fmt.Errorf("Bithumb API key/secret must not be in config.yaml (use .env)")
	}
	for name, ex := range cfg.Exchanges {
		if ex.APIKey != "" || ex.APISecret != "" || ex.Passphrase != "" ||
			ex.Ed25519PrivateKey != "" || ex.WSAPIKey != "" {
			return fmt.Errorf("exchange %q: API key/secret must not be in config.yaml (use .env)", name)
		}
	}
	return nil
}

// LoadConfig 설정 파일 로드 (YAML)
func LoadConfig(path string) (*Config, error) {
	// .env에서 API 키 로드 -> 환경변수로 설정
	if err := LoadDotenv(""); err != nil {
		fmt.Fprintf(os.Stderr, "WARNING: .env load failed: %v\n", err)
	}

	path = resolveConfigPath(path)
	v := viper.New()
	v.SetConfigFile(path)
	v.SetConfigType("yaml")
	v.AutomaticEnv()
	v.SetDefault("close_walk.enabled", false)
	v.SetDefault("close_walk.absorption_rate", 40.0)
	v.SetDefault("close_walk.immediate_slippage_cap_pct", 0.5)
	v.SetDefault("close_walk.stale_threshold_ms", 2000)
	ad := defaultArbitrage()
	v.SetDefault("arbitrage.enabled", ad.Enabled)
	v.SetDefault("arbitrage.top_n", ad.TopN)
	v.SetDefault("arbitrage.min_gap_pct", ad.MinGapPct)
	v.SetDefault("arbitrage.min_notional_usdt", ad.MinNotionalUSDT)
	v.SetDefault("arbitrage.scan_interval_sec", ad.ScanIntervalSec)
	v.SetDefault("arbitrage.confirm_scans", ad.ConfirmScans)
	v.SetDefault("arbitrage.cooldown_min", ad.CooldownMin)
	v.SetDefault("arbitrage.universe_refresh_min", ad.UniverseRefreshMin)
	v.SetDefault("arbitrage.notify_telegram", ad.NotifyTelegram)

	// 환경변수 바인딩
	v.BindEnv("upbit.api_key", "UPBIT_API_KEY")
	v.BindEnv("upbit.api_secret", "UPBIT_API_SECRET")
	v.BindEnv("telegram.bot_token", "TELEGRAM_BOT_TOKEN")
	v.BindEnv("telegram.chat_id", "TELEGRAM_CHAT_ID")

	if err := v.ReadInConfig(); err != nil {
		// 파일이 없으면 기본값 사용
		if _, ok := err.(viper.ConfigFileNotFoundError); ok || errors.Is(err, fs.ErrNotExist) { // SetConfigFile 로 지정한 파일이 없으면 PathError 로 온다
			return DefaultConfig(), nil
		}
		return nil, fmt.Errorf("설정 파일 읽기 실패: %w", err)
	}

	// 보안: viper BindEnv/AutomaticEnv 적용 전 yaml 원본을 별도 파싱하여 평문 키 검증.
	// v.Unmarshal 후에는 env 값이 이미 섞여 false-positive 위험이 있어 raw yaml 사용.
	rawData, readErr := os.ReadFile(path)
	if readErr != nil {
		return nil, fmt.Errorf("설정 파일 읽기(검증용) 실패: %w", readErr)
	}
	var rawCfg Config
	if parseErr := yaml.Unmarshal(rawData, &rawCfg); parseErr != nil {
		return nil, fmt.Errorf("설정 파일 yaml 파싱(검증용) 실패: %w", parseErr)
	}
	if err := validateNoPlaintextKeys(&rawCfg); err != nil {
		return nil, fmt.Errorf("config security violation: %w", err)
	}

	cfg := DefaultConfig()
	if err := v.Unmarshal(cfg); err != nil {
		return nil, fmt.Errorf("설정 파싱 실패: %w", err)
	}

	// 환경변수 우선 적용
	mergeEnvConfig(cfg)

	return cfg, nil
}

// mergeEnvConfig 환경변수에서 API 키 로드 (설정 파일보다 우선)
func mergeEnvConfig(cfg *Config) {
	// Upbit
	if key := os.Getenv("UPBIT_API_KEY"); key != "" {
		cfg.Upbit.APIKey = key
	}
	if key := os.Getenv("UPBIT_API_SECRET"); key != "" {
		cfg.Upbit.APISecret = key
	}
	if cfg.Upbit.APIKey != "" && cfg.Upbit.APISecret != "" {
		cfg.Upbit.Enabled = true
	}

	// Bithumb (환경변수에서 로드)
	if key := os.Getenv("BITHUMB_API_KEY"); key != "" {
		cfg.Bithumb.APIKey = key
	}
	if key := os.Getenv("BITHUMB_API_SECRET"); key != "" {
		cfg.Bithumb.APISecret = key
	}
	if cfg.Bithumb.APIKey != "" && cfg.Bithumb.APISecret != "" {
		cfg.Bithumb.Enabled = true
	}

	// 해외 거래소
	envMapping := map[string][3]string{
		"binance":     {"BINANCE_API_KEY", "BINANCE_API_SECRET", ""},
		"bybit":       {"BYBIT_API_KEY", "BYBIT_API_SECRET", ""},
		"okx":         {"OKX_API_KEY", "OKX_API_SECRET", "OKX_PASSPHRASE"},
		"gate":        {"GATE_API_KEY", "GATE_API_SECRET", ""},
		"bitget":      {"BITGET_API_KEY", "BITGET_API_SECRET", "BITGET_PASSPHRASE"},
		"mexc":        {"MEXC_API_KEY", "MEXC_API_SECRET", ""},
		"kucoin":      {"KUCOIN_API_KEY", "KUCOIN_API_SECRET", "KUCOIN_PASSPHRASE"},
		"htx":         {"HTX_API_KEY", "HTX_API_SECRET", ""},
		"hyperliquid": {"HYPERLIQUID_WALLET_ADDRESS", "HYPERLIQUID_PRIVATE_KEY", ""},
		"lighter":     {"LIGHTER_ACCOUNT_INDEX", "LIGHTER_PRIVATE_KEY", "LIGHTER_API_KEY_INDEX"},
	}

	for name, envKeys := range envMapping {
		apiKey := os.Getenv(envKeys[0])
		apiSecret := os.Getenv(envKeys[1])
		passphrase := ""
		if envKeys[2] != "" {
			passphrase = os.Getenv(envKeys[2])
		}

		if apiKey != "" && apiSecret != "" {
			ec := cfg.Exchanges[name]
			if ec.APIKey == "" {
				ec.Name = name
				ec.APIKey = apiKey
				ec.APISecret = apiSecret
				ec.Passphrase = passphrase
				ec.Enabled = true
				cfg.Exchanges[name] = ec
			}
		}
	}
}

// GetEnabledExchanges 활성화된 거래소 이름 목록 반환
func (c *Config) GetEnabledExchanges() []string {
	var enabled []string
	for name, ex := range c.Exchanges {
		if ex.Enabled && ex.APIKey != "" {
			enabled = append(enabled, name)
		}
	}
	if c.Upbit.Enabled && c.Upbit.APIKey != "" {
		enabled = append(enabled, "upbit")
	}
	if c.Bithumb.Enabled && c.Bithumb.APIKey != "" {
		enabled = append(enabled, "bithumb")
	}
	return enabled
}

// IsAPIConfigured 특정 거래소 API 설정 여부
func (c *Config) IsAPIConfigured(exchange string) bool {
	if exchange == "upbit" {
		return c.Upbit.APIKey != "" && c.Upbit.APISecret != ""
	}
	if exchange == "bithumb" {
		return c.Bithumb.APIKey != "" && c.Bithumb.APISecret != ""
	}
	if ec, ok := c.Exchanges[exchange]; ok {
		return ec.APIKey != "" && ec.APISecret != ""
	}
	return false
}

// GetAPIStatus 모든 거래소 API 설정 상태 반환
func (c *Config) GetAPIStatus() map[string]bool {
	status := make(map[string]bool)
	for _, name := range SupportedExchanges {
		status[name] = c.IsAPIConfigured(name)
	}
	return status
}

// SaveConfig config.yaml에 현재 설정 저장.
// 보안: API 키/시크릿/토큰 등 민감 정보는 제거 후 저장.
//
// #S2 fix: atomic write (tmp + fsync + rename) — 중간 panic/SIGKILL 시 빈 파일 잔존 방지.
// 부모 디렉토리 0700 + 절대경로 + YAML encoder Close() 누락 보정.
func SaveConfig(path string, cfg *Config) error {
	path = resolveConfigPath(path)

	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("설정 경로 절대화 실패: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0700); err != nil {
		return fmt.Errorf("설정 디렉토리 생성 실패: %w", err)
	}

	// 민감 필드를 제거한 사본 생성
	safeCfg := *cfg
	safeCfg.Upbit.APIKey = ""
	safeCfg.Upbit.APISecret = ""
	safeCfg.Bithumb.APIKey = ""
	safeCfg.Bithumb.APISecret = ""
	safeCfg.Telegram.BotToken = ""
	safeCfg.Telegram.ChatID = ""

	safeExchanges := make(map[string]ExchangeConfig, len(cfg.Exchanges))
	for name, ec := range cfg.Exchanges {
		safeExchanges[name] = ExchangeConfig{
			Name:    ec.Name,
			Enabled: ec.Enabled,
		}
	}
	safeCfg.Exchanges = safeExchanges

	tmp := absPath + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("설정 임시 파일 생성 실패: %w", err)
	}

	cleanup := true
	defer func() {
		if cleanup {
			os.Remove(tmp)
		}
	}()

	enc := yaml.NewEncoder(f)
	enc.SetIndent(2)
	if err := enc.Encode(&safeCfg); err != nil {
		f.Close()
		return fmt.Errorf("설정 YAML 인코딩 실패: %w", err)
	}
	if err := enc.Close(); err != nil {
		f.Close()
		return fmt.Errorf("YAML encoder close 실패: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("설정 파일 fsync 실패: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("설정 파일 close 실패: %w", err)
	}

	if err := os.Rename(tmp, absPath); err != nil {
		return fmt.Errorf("설정 파일 atomic rename 실패: %w", err)
	}
	cleanup = false
	return nil
}
