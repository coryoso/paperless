package decide

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"paperless/internal/config"
)

func TestQuestionKeepsOptionOrder(t *testing.T) {
	data, err := json.Marshal(Question{Instructions: `Say "hi"`, Options: []Option{{"z", "last"}, {"a", "first"}}})
	if err != nil || string(data) != `{"type":"choice","instructions":"Say \"hi\"","criteria":{"z":"last","a":"first"}}` {
		t.Fatal(string(data), err)
	}
}

func TestAskReturnsAnswersInOrderAndRejectsUnknownOnes(t *testing.T) {
	reply := `{"answers":{"q01":{"choice":"b","probabilities":{"b":1}},"q00":{"choice":"a","probabilities":{"a":1}}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" {
			t.Error(r.URL.Path)
		}
		_, _ = w.Write([]byte(reply))
	}))
	defer server.Close()
	cfg := config.Default()
	cfg.Labels.Endpoint = server.URL
	options := []Option{{"a", ""}, {"b", ""}}
	questions := []Question{{"one", options}, {"two", options}}
	answers, err := Ask(t.Context(), cfg, "text", questions)
	if err != nil || answers[0].Choice != "a" || answers[1].Choice != "b" {
		t.Fatal(answers, err)
	}
	reply = `{"answers":{"q00":{"choice":"a"},"q01":{"choice":"invented"}}}`
	if _, err := Ask(t.Context(), cfg, "text", questions); err == nil {
		t.Fatal("accepted an answer that was not offered")
	}
}

func TestMissingModelIsNotAvailable(t *testing.T) {
	cfg := config.Default()
	cfg.Paths.StateDir = t.TempDir()
	if Available(cfg) == nil {
		t.Fatal("available without files")
	}
	cfg.Labels.Engine = config.LabelsBonsai
	cfg.Labels.Endpoint = "http://127.0.0.1:1"
	if Available(cfg) == nil {
		t.Fatal("ignored labels.engine")
	}
}

func TestFetchResumesAndRejectsChangedFiles(t *testing.T) {
	content := []byte("the complete model file")
	sum := sha256.Sum256(content)
	want := hex.EncodeToString(sum[:])
	ranges := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		start := 0
		if value := r.Header.Get("Range"); value != "" {
			_, _ = fmt.Sscanf(value, "bytes=%d-", &start)
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write(content[start:])
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "model")
	if err := os.WriteFile(path+".partial", content[:7], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fetch(t.Context(), server.URL, want, path, int64(len(content)), func(string) {}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); !bytes.Equal(data, content) || ranges[0] != "bytes=7-" {
		t.Fatal(string(data), ranges)
	}
	other := filepath.Join(t.TempDir(), "model")
	if err := fetch(t.Context(), server.URL, strings.Repeat("0", 64), other, int64(len(content)), func(string) {}); err == nil {
		t.Fatal("accepted a wrong checksum")
	}
	if files, _ := filepath.Glob(filepath.Join(filepath.Dir(other), "*")); len(files) != 0 {
		t.Fatal("left a bad download behind", files)
	}
}

func TestExtractRefusesLinksOutsideItsFolder(t *testing.T) {
	archive := func(link string) string {
		var data bytes.Buffer
		zip := gzip.NewWriter(&data)
		out := tar.NewWriter(zip)
		_ = out.WriteHeader(&tar.Header{Name: "x/llama-server", Typeflag: tar.TypeReg, Mode: 0o755, Size: 2})
		_, _ = out.Write([]byte("ok"))
		_ = out.WriteHeader(&tar.Header{Name: "x/libggml.dylib", Typeflag: tar.TypeSymlink, Linkname: link})
		out.Close()
		zip.Close()
		path := filepath.Join(t.TempDir(), "a.tar.gz")
		if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if err := extract(archive("libggml.1.dylib"), filepath.Join(t.TempDir(), "out")); err != nil {
		t.Fatal(err)
	}
	if err := extract(archive("../../secret"), filepath.Join(t.TempDir(), "out")); err == nil {
		t.Fatal("followed a link outside the folder")
	}
}
