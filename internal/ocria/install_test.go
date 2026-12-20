package ocria

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"paperless/internal/config"
)

func TestInstallRejectsChangedDownloadAndLeavesNothingBehind(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("changed")) }))
	defer server.Close()
	cfg := config.Default()
	cfg.Paths.StateDir = t.TempDir()
	if err := install(t.Context(), cfg, server.URL+"/", nil); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(filepath.Join(cfg.Paths.StateDir, "ocria"))
	if len(left) != 0 || Available(cfg) == nil {
		t.Fatal("incomplete installation kept", left)
	}
}

func TestExtractKeepsExpectedFilesInsideFolder(t *testing.T) {
	dir := t.TempDir()
	var archive bytes.Buffer
	zip := gzip.NewWriter(&archive)
	out := tar.NewWriter(zip)
	for _, name := range []string{"../../lit", "x/libpdfium.dylib", "x/other"} {
		if err := out.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: 1, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = out.Write([]byte("x"))
	}
	out.Close()
	zip.Close()
	path := filepath.Join(dir, "lit.tar.gz")
	if err := os.WriteFile(path, archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "a", "b")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extract(path, target); err != nil {
		t.Fatal(err)
	}
	files, _ := os.ReadDir(target)
	if len(files) != 2 {
		t.Fatal(files)
	}
	if _, err := os.Stat(filepath.Join(dir, "lit")); err == nil {
		t.Fatal("archive path escaped its folder")
	}
}

func TestEnvironmentSharesProcessorBetweenDocuments(t *testing.T) {
	cfg := config.Default()
	cfg.Paths.StateDir = "/state"
	cfg.OCR.Workers = 1000
	env := strings.Join(Environment(cfg), "\n")
	if !strings.Contains(env, "ORT_INTRA_OP_NUM_THREADS=1") || !strings.Contains(env, "LITEPARSE_MODEL_DIR=/state/ocria/") {
		t.Fatal(env)
	}
}
