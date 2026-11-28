package logger

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
)

func TestInitCreatesLogDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "app.log")
	if err := Init("info", path); err != nil {
		t.Fatalf("Init: %v", err)
	}
	Info("hello")
	if st, err := os.Stat(path); err != nil || st.Size() == 0 {
		t.Fatalf("log file not written: %v", err)
	}
}

// 파일을 못 열어도 콘솔·UI 로거는 살아 있어야 한다 (F1)
func TestInitFileErrorKeepsConsoleAndUI(t *testing.T) {
	log, uiHandler = zerolog.Logger{}, nil
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Init("info", filepath.Join(blocker, "app.log")); err == nil {
		t.Fatal("Init: want error, got nil")
	}
	if GetUIHandler() == nil || ZeroLogger().GetLevel() != zerolog.InfoLevel {
		t.Fatalf("logger not initialised: ui=%v level=%v", GetUIHandler(), ZeroLogger().GetLevel())
	}
}
