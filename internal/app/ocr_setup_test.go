package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"paperless/internal/config"
)

func TestOCREngineRequiresInstallationAndKeepsOtherSettings(t *testing.T) {
	cfg := config.Default()
	cfg.Paths.StateDir = t.TempDir()
	cfg.OCR.Workers = 3
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := config.Write(path, cfg); err != nil {
		t.Fatal(err)
	}
	p := &Processor{configPath: path, restart: make(chan struct{}, 1)}
	for body, want := range map[string]int{
		`{"engine":"ocria"}`:     http.StatusBadRequest,
		`{"engine":"other"}`:     http.StatusBadRequest,
		`{"engine":"tesseract"}`: http.StatusAccepted,
	} {
		w := httptest.NewRecorder()
		p.handleOCREngineAPI(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != want {
			t.Errorf("%s: got %d, want %d: %s", body, w.Code, want, w.Body)
		}
	}
	saved, err := config.Load(path)
	if err != nil || saved.OCR.Engine != config.EngineTesseract || saved.OCR.Workers != 3 {
		t.Fatal(saved.OCR, err)
	}
}

func TestOCRInstallStreamsProgressAndErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := config.Write(path, config.Default()); err != nil {
		t.Fatal(err)
	}
	p := &Processor{configPath: path}
	p.ocrInstaller = func(_ context.Context, _ config.Config, report func(string)) error {
		report("Downloading")
		return errors.New("offline")
	}
	request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"install":true}`))
	w := httptest.NewRecorder()
	p.handleOCRInstallAPI(w, request)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatal("accepted a form request", w.Code)
	}
	request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"install":true}`))
	request.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	p.handleOCRInstallAPI(w, request)
	if body := w.Body.String(); !strings.Contains(body, "Downloading") || !strings.Contains(body, "offline") || strings.Contains(body, "done") || p.ocrInstallBusy.Load() {
		t.Fatal(body)
	}
}
