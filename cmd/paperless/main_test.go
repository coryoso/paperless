package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"paperless/internal/buildinfo"
	"paperless/internal/config"
)

func TestVersion(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		args := []string{"version"}
		if asJSON {
			args = append(args, "--json")
		}
		output, err := os.CreateTemp(t.TempDir(), "stdout")
		if err != nil {
			t.Fatal(err)
		}
		original := os.Stdout
		os.Stdout = output
		err = run(args)
		os.Stdout = original
		if err != nil {
			t.Fatal(err)
		}
		if _, err := output.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(output)
		output.Close()
		if err != nil {
			t.Fatal(err)
		}
		if asJSON {
			var manifest buildinfo.Manifest
			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatal(err)
			}
			if manifest != buildinfo.Current() {
				t.Fatalf("manifest = %#v, want %#v", manifest, buildinfo.Current())
			}
		} else if string(data) != "paperless "+buildinfo.Version+"\n" {
			t.Fatalf("version output = %q", data)
		}
	}
}

func TestMissingExplicitConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	missing := filepath.Join(dir, "typo.toml")
	// service comes with an unknown action so that this can never reach launchctl.
	for _, args := range [][]string{{"doctor"}, {"url"}, {"backup"}, {"process-once"}, {"dry-run", "scan.pdf"}, {"serve"}, {"run"}, {"service", "unknown"}} {
		if err := run(append([]string{"--config", missing}, args...)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%v: error = %v, want missing config", args, err)
		}
	}
	for _, dir := range []string{missing, filepath.Join(home, "Paperless"), filepath.Join(home, "Library")} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("mistyped config path created %s", dir)
		}
	}
	if err := run([]string{"url"}); err != nil {
		t.Errorf("first run without a config: %v", err)
	}

	created := filepath.Join(dir, "init.toml")
	if err := run([]string{"--config", created, "init", "--skip-install"}); err != nil {
		t.Fatal(err)
	}
	if cfg, err := config.Load(created); err != nil || !cfg.NeedsSetup() {
		t.Fatalf("init config: %v", err)
	}
	configured := filepath.Join(dir, "configure.toml")
	if err := run([]string{"--config", configured, "configure", "--archive", dir}); err != nil {
		t.Fatal(err)
	}
	if cfg, err := config.Load(configured); err != nil || cfg.Paths.ArchiveRoot != dir {
		t.Fatalf("configure: archive = %q, %v", cfg.Paths.ArchiveRoot, err)
	}
}
