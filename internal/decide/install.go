// Package decide runs a small decision model on this computer. It answers
// multiple-choice questions about a document with a probability for every option
// and generates no text, so it cannot invent a value.
package decide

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
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"paperless/internal/config"
)

const (
	ModelName      = "d1-2B"
	runtimeVersion = "b13539"
	modelRevision  = "929bede74eacc1f46df9785207e979717818c639"
	modelFile      = "d1-2B-Q8_0.gguf"
	modelSHA256    = "21ae6d9eb6cbb9f5817786b95f3b08f9ea307abef91acc7726ce852c4d7fa687"
	modelBytes     = 1_846_242_048
	runtimeURL     = "https://github.com/ggml-org/llama.cpp/releases/download/" + runtimeVersion + "/"
	modelURL       = "https://huggingface.co/LiquidAI/d1-2B-GGUF/resolve/" + modelRevision + "/" + modelFile
)

// Official llama.cpp builds, pinned by platform. There is none for Intel Macs.
var runtimes = map[string]struct{ name, sha256 string }{
	"darwin/arm64": {"llama-b13539-bin-macos-arm64.tar.gz", "c740a4bcd97b1a20062ded702324369ec2b155a497dca9f2da6ba5e182b8f333"},
	"linux/amd64":  {"llama-b13539-bin-ubuntu-x64.tar.gz", "e95e5ddcdd83d053965c035885bb1ff9cc65584c38be1d58e4c8cd6415779fbf"},
	"linux/arm64":  {"llama-b13539-bin-ubuntu-arm64.tar.gz", "16b9391cb18abf8b13c7b59e310aae5842896f1bf5e764889973f2c08414bc99"},
}

func parent(cfg config.Config) string { return filepath.Join(cfg.Paths.StateDir, "decide") }
func runtimeDir(cfg config.Config) string {
	return filepath.Join(parent(cfg), "llama-"+runtimeVersion)
}
func binary(cfg config.Config) string { return filepath.Join(runtimeDir(cfg), "llama-server") }
func model(cfg config.Config) string {
	return filepath.Join(parent(cfg), modelRevision[:12]+"-"+modelFile)
}

// Supported reports whether this computer has a pinned build.
func Supported() bool {
	_, ok := runtimes[runtime.GOOS+"/"+runtime.GOARCH]
	return ok
}

// Available reports whether block labels can come from the decision model.
func Available(cfg config.Config) error {
	if cfg.Labels.Engine != config.LabelsD1 {
		return errors.New("labels.engine does not use the decision model")
	}
	if cfg.Labels.Endpoint != "" {
		return nil
	}
	return Installed(cfg)
}

func Installed(cfg config.Config) error {
	info, err := os.Stat(binary(cfg))
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return errors.New(ModelName + " is not installed; install it in Settings or run `paperless labels install`")
	}
	// Files are checked against their checksums before they get this name.
	if info, err = os.Stat(model(cfg)); err != nil || info.Size() != modelBytes {
		return errors.New(ModelName + "'s model file is missing; install it again in Settings or run `paperless labels install`")
	}
	return nil
}

// Install downloads the pinned program and model. An interrupted model download
// resumes on the next attempt.
func Install(ctx context.Context, cfg config.Config, report func(string)) error {
	if report == nil {
		report = func(string) {}
	}
	if Installed(cfg) == nil {
		report(ModelName + " is ready.")
		return nil
	}
	archive, ok := runtimes[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return fmt.Errorf("%s has no build for %s/%s; blocks keep their previous labels", ModelName, runtime.GOOS, runtime.GOARCH)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	if err := os.MkdirAll(parent(cfg), 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(binary(cfg)); err != nil {
		report("Downloading llama.cpp " + runtimeVersion + " (about 20 MB)…")
		if err := installRuntime(ctx, cfg, runtimeURL+archive.name, archive.sha256); err != nil {
			return err
		}
	}
	if info, err := os.Stat(model(cfg)); err != nil || info.Size() != modelBytes {
		if err := fetch(ctx, modelURL, modelSHA256, model(cfg), modelBytes, report); err != nil {
			return err
		}
	}
	report(ModelName + " is ready.")
	return nil
}

func installRuntime(ctx context.Context, cfg config.Config, url, want string) error {
	dir, err := os.MkdirTemp(parent(cfg), ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "runtime.tar.gz")
	if err := fetch(ctx, url, want, file, 0, func(string) {}); err != nil {
		return err
	}
	out := filepath.Join(dir, "runtime")
	if err := extract(file, out); err != nil {
		return err
	}
	if err := os.RemoveAll(runtimeDir(cfg)); err != nil {
		return err
	}
	return os.Rename(out, runtimeDir(cfg))
}

// fetch downloads to a partial file, continues one left by an earlier attempt,
// and only gives it its final name when the checksum matches.
func fetch(ctx context.Context, url, want, path string, size int64, report func(string)) error {
	partial := path + ".partial"
	file, err := os.OpenFile(partial, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	done, err := io.Copy(hash, file)
	if err != nil {
		return err
	}
	if size == 0 || done < size {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		if done > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", done))
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return fmt.Errorf("download %s: %w", filepath.Base(path), err)
		}
		defer resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusOK:
			// The server sent the whole file, so start over.
			if err := file.Truncate(0); err != nil {
				return err
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			hash.Reset()
			done = 0
		case resp.StatusCode != http.StatusPartialContent || done == 0:
			return fmt.Errorf("download %s: HTTP %d", filepath.Base(path), resp.StatusCode)
		}
		meter := &progressMeter{done: done, size: size, report: report}
		if _, err := io.Copy(io.MultiWriter(file, hash, meter), io.LimitReader(resp.Body, 4<<30)); err != nil {
			return fmt.Errorf("download %s: %w; try again to continue", filepath.Base(path), err)
		}
	}
	if hex.EncodeToString(hash.Sum(nil)) != want {
		_ = os.Remove(partial)
		return fmt.Errorf("%s does not match its published checksum; try the installation again", filepath.Base(path))
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(partial, path)
}

type progressMeter struct {
	done, size int64
	last       int64
	report     func(string)
}

func (p *progressMeter) Write(data []byte) (int, error) {
	p.done += int64(len(data))
	if p.size > 0 {
		if percent := p.done * 100 / p.size; percent >= p.last+2 || p.last == 0 {
			p.last = max(percent, 1)
			p.report(fmt.Sprintf("Downloading %s (1.9 GB)… %d%%", ModelName, percent))
		}
	}
	return len(data), nil
}

// extract keeps the server, its libraries and license in one flat folder,
// whatever paths the archive names.
func extract(archive, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	zip, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("open llama.cpp archive: %w", err)
	}
	found := false
	for reader := tar.NewReader(zip); ; {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read llama.cpp archive: %w", err)
		}
		name := filepath.Base(header.Name)
		if name != "llama-server" && name != "LICENSE" && !strings.HasPrefix(name, "lib") {
			continue
		}
		switch header.Typeflag {
		case tar.TypeSymlink:
			// Library aliases point to a neighbour. Refuse any other target.
			if filepath.Base(header.Linkname) != header.Linkname {
				return fmt.Errorf("unexpected link in llama.cpp archive: %s", name)
			}
			if err := os.Symlink(header.Linkname, filepath.Join(dir, name)); err != nil {
				return err
			}
		case tar.TypeReg:
			out, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o700)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, io.LimitReader(reader, 500<<20))
			if err := errors.Join(copyErr, out.Close()); err != nil {
				return err
			}
			found = found || name == "llama-server"
		}
	}
	if !found {
		return errors.New("llama.cpp archive does not contain its server")
	}
	return nil
}
