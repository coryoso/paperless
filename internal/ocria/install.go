// Package ocria installs and locates LiteParse with its optional OCRia-nano
// models, the default OCR engine for scans. It runs locally as a child process.
package ocria

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"paperless/internal/config"
)

const (
	Version      = "2.26.0"
	ModelVersion = "1.5.2"
	modelName    = "ocria-nano"
	releaseURL   = "https://github.com/run-llama/liteparse/releases/download/crates-v" + Version + "/"
)

// Official release archives, pinned by platform.
var archives = map[string]struct{ name, sha256 string }{
	"darwin/arm64": {"lit-darwin-arm64", "f9f4751b91f2b7277ebef5ebef7cc861b1d3e534dd54dbc478993e131b4a3847"},
	"darwin/amd64": {"lit-darwin-x64", "37fcb64dfce98e50c93b85b8d5d91575e715e4cb6ca46e80be4528c481a078f5"},
	"linux/arm64":  {"lit-linux-arm64", "b188b8d7a3b4a0257972302da10ed58c7a645a8adf8629c64eaa4d2b4eb23929"},
	"linux/amd64":  {"lit-linux-x64", "f60039f38b92f0887d88d596a964c344148d9ea9f172baf91d38d185887a28b3"},
}

func root(cfg config.Config) string {
	return filepath.Join(cfg.Paths.StateDir, "ocria", Version+"-"+ModelVersion)
}

// Binary is the pinned LiteParse command. It is never looked up on PATH, so a
// different version cannot silently change how documents are read.
func Binary(cfg config.Config) string { return filepath.Join(root(cfg), "lit") }

func models(cfg config.Config) string { return filepath.Join(root(cfg), "models") }

// Environment points LiteParse at Paperless's own model folder and shares the
// processor between documents that are recognized at the same time.
func Environment(cfg config.Config) []string {
	threads := max(1, runtime.NumCPU()/max(1, cfg.OCR.Workers))
	return append(os.Environ(), "LITEPARSE_MODEL_DIR="+models(cfg), "ORT_INTRA_OP_NUM_THREADS="+strconv.Itoa(threads))
}

func Available(cfg config.Config) error {
	info, err := os.Stat(Binary(cfg))
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return errors.New("OCRia is not installed; install it in Settings or run `paperless ocr install`")
	}
	if found, _ := filepath.Glob(filepath.Join(models(cfg), modelName, "*.onnx")); len(found) == 0 {
		return errors.New("OCRia's models are missing; install it again in Settings or run `paperless ocr install`")
	}
	return nil
}

// Install downloads the pinned program and models into a new folder and moves it
// into place only when complete, so an interrupted download is never used.
func Install(ctx context.Context, cfg config.Config, report func(string)) error {
	return install(ctx, cfg, releaseURL, report)
}

func install(ctx context.Context, cfg config.Config, baseURL string, report func(string)) error {
	if report == nil {
		report = func(string) {}
	}
	if Available(cfg) == nil {
		report("OCRia is ready.")
		return nil
	}
	archive, ok := archives[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return fmt.Errorf("OCRia has no build for %s/%s; set ocr.engine to tesseract", runtime.GOOS, runtime.GOARCH)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	parent := filepath.Dir(root(cfg))
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(parent, ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	report("Downloading LiteParse " + Version + " (13 MB)…")
	file := filepath.Join(dir, "lit.tar.gz")
	if err := download(ctx, baseURL+archive.name+".tar.gz", archive.sha256, file); err != nil {
		return err
	}
	if err := extract(file, dir); err != nil {
		return err
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	report("Downloading the OCRia-nano " + ModelVersion + " models (about 100 MB)…")
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "lit"), "models", "pull", modelName+"@"+ModelVersion, "--quiet")
	cmd.Env = append(os.Environ(), "LITEPARSE_MODEL_DIR="+filepath.Join(dir, "models"))
	if output, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("OCRia model download failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	if err := verifyModels(filepath.Join(dir, "models", modelName)); err != nil {
		return err
	}
	// Replace an incomplete folder, but keep one that another installer finished.
	if Available(cfg) != nil {
		if err := os.RemoveAll(root(cfg)); err != nil {
			return err
		}
		if err := os.Rename(dir, root(cfg)); err != nil && Available(cfg) != nil {
			return err
		}
	}
	report("OCRia is ready.")
	return nil
}

func download(ctx context.Context, url, want, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download LiteParse: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download LiteParse: HTTP %d", resp.StatusCode)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(resp.Body, 200<<20)); err != nil {
		return fmt.Errorf("download LiteParse: %w", err)
	}
	if hex.EncodeToString(hash.Sum(nil)) != want {
		return errors.New("LiteParse download does not match its published checksum; retry the installation")
	}
	return file.Close()
}

// extract keeps only the two expected files, whatever paths the archive names.
func extract(archive, dir string) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	zip, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("open LiteParse archive: %w", err)
	}
	found := []string{}
	for reader := tar.NewReader(zip); ; {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read LiteParse archive: %w", err)
		}
		name := filepath.Base(header.Name)
		if header.Typeflag != tar.TypeReg || (name != "lit" && !strings.HasPrefix(name, "libpdfium.")) {
			continue
		}
		out, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, io.LimitReader(reader, 200<<20))
		if err := errors.Join(copyErr, out.Close()); err != nil {
			return err
		}
		found = append(found, name)
	}
	if !slices.Contains(found, "lit") {
		return errors.New("LiteParse archive does not contain its program")
	}
	return nil
}

func verifyModels(dir string) error {
	for name, want := range modelSHA256 {
		file, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("OCRia model is missing: %w", err)
		}
		hash := sha256.New()
		_, err = io.Copy(hash, file)
		file.Close()
		if err != nil {
			return err
		}
		if hex.EncodeToString(hash.Sum(nil)) != want {
			return fmt.Errorf("OCRia model %s does not match its expected checksum; retry the installation", name)
		}
	}
	return nil
}
