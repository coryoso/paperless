package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"

	"paperless/internal/config"
	"paperless/internal/decide"
	"paperless/internal/ocria"
)

// handleOCREngineAPI saves which engine reads scans. Choosing OCRia needs its
// download first, so saving can never silently leave Tesseract in use.
func (p *Processor) handleOCREngineAPI(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Engine string `json:"engine"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		writeAPIError(w, err, http.StatusBadRequest)
		return
	}
	if input.Engine != config.EngineOCRia && input.Engine != config.EngineTesseract {
		writeAPIError(w, errors.New("engine must be ocria or tesseract"), http.StatusBadRequest)
		return
	}
	cfg, err := config.Load(p.configPath)
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	if input.Engine == config.EngineOCRia {
		if err := ocria.Available(cfg); err != nil {
			writeAPIError(w, err, http.StatusBadRequest)
			return
		}
	}
	cfg.OCR.Engine = input.Engine
	if _, err := config.Write(p.configPath, cfg); err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"engine": input.Engine, "restarting": true})
	p.requestRestart()
}

// handleOCRInstallAPI streams progress while the engine downloads. Documents
// keep using Tesseract until it is complete; no restart is needed.
func (p *Processor) handleOCRInstallAPI(w http.ResponseWriter, r *http.Request) {
	install := p.ocrInstaller
	if install == nil {
		install = ocria.Install
	}
	p.streamInstall(w, r, "OCRia", &p.ocrInstallBusy, install)
}

// handleLabelsInstallAPI downloads the model that labels text blocks. The next
// document uses it without a restart.
func (p *Processor) handleLabelsInstallAPI(w http.ResponseWriter, r *http.Request) {
	install := p.labelsInstaller
	if install == nil {
		install = decide.Install
	}
	p.streamInstall(w, r, decide.ModelName, &p.labelsInstallBusy, install)
}

func (p *Processor) streamInstall(w http.ResponseWriter, r *http.Request, name string, busy *atomic.Bool, install func(context.Context, config.Config, func(string)) error) {
	// Require JSON so a cross-origin HTML form cannot trigger software installs.
	if r.Header.Get("Content-Type") != "application/json" {
		writeAPIError(w, errors.New("installation requires application/json"), http.StatusUnsupportedMediaType)
		return
	}
	var input struct {
		Install bool `json:"install"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || !input.Install {
		writeAPIError(w, errors.New("installation requires install: true"), http.StatusBadRequest)
		return
	}
	if !busy.CompareAndSwap(false, true) {
		writeAPIError(w, errors.New(name+" installation is already running"), http.StatusConflict)
		return
	}
	defer busy.Store(false)
	cfg, err := config.Load(p.configPath)
	if err != nil {
		writeAPIError(w, err, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	encoder := json.NewEncoder(w)
	send := func(value map[string]any) {
		_ = encoder.Encode(value)
		_ = http.NewResponseController(w).Flush()
	}
	if err := install(r.Context(), cfg, func(message string) { send(map[string]any{"message": message}) }); err != nil {
		send(map[string]any{"error": err.Error()})
		return
	}
	send(map[string]any{"done": true})
}
