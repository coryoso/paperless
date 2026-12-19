package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultRequiresDocumentsDirectorySelection(t *testing.T) {
	if got := Default().Paths.ArchiveRoot; got != "" {
		t.Fatalf("archive root = %q, want empty until setup", got)
	}
}

func TestDashboardURLUsesConfiguredAddress(t *testing.T) {
	cfg := Default()
	if got := cfg.DashboardURL(); got != "http://127.0.0.1:8844" {
		t.Fatalf("default dashboard URL = %q", got)
	}
	cfg.Service.Host = "localhost"
	cfg.Service.Port = 9988
	if got := cfg.DashboardURL(); got != "http://localhost:9988" {
		t.Fatalf("configured dashboard URL = %q", got)
	}
	cfg.Service.Host = "::"
	if got := cfg.DashboardURL(); got != "http://127.0.0.1:9988" {
		t.Fatalf("wildcard dashboard URL = %q", got)
	}
}

func TestResolveRejectsInvalidServicePort(t *testing.T) {
	cfg := Default()
	cfg.Service.Port = 65536
	if _, err := cfg.Resolve(); err == nil || !strings.Contains(err.Error(), "service port") {
		t.Fatalf("Resolve() error = %v, want invalid service port", err)
	}
}

func TestWriteAtomicallyPersistsPrivateConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.toml")
	cfg := Default()
	cfg.Paths.ArchiveRoot = filepath.Join(t.TempDir(), "documents")
	if _, err := Write(path, cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "archive_root") {
		t.Fatalf("config missing archive_root: %s", data)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %o, want 600", info.Mode().Perm())
	}
}

func TestEnsureDirsCreatesConfiguredInbox(t *testing.T) {
	base := t.TempDir()
	cfg := Default()
	cfg.Paths.Inbox = filepath.Join(base, "scanner-inbox")
	cfg.Paths.Raw = filepath.Join(base, "raw")
	cfg.Paths.Processing = filepath.Join(base, "processing")
	cfg.Paths.Archive = filepath.Join(base, "archive")
	cfg.Paths.Review = filepath.Join(base, "review")
	cfg.Paths.Rejected = filepath.Join(base, "rejected")
	cfg.Paths.Duplicates = filepath.Join(base, "duplicates")
	cfg.Paths.Logs = filepath.Join(base, "logs")
	cfg.Paths.StateDir = filepath.Join(base, "state")

	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(cfg.Paths.Inbox); err != nil || !info.IsDir() {
		t.Fatalf("inbox was not created: info=%v err=%v", info, err)
	}
}

func TestDefaultUsesNineBModelSettings(t *testing.T) {
	cfg := Default()
	if got := cfg.LLM.Model; got != "qwen3.5:9b-q4_K_M" {
		t.Fatalf("model = %q", got)
	}
	if got := cfg.LLM.TimeoutSeconds; got != 360 {
		t.Fatalf("timeout = %d", got)
	}
	if got := cfg.LLM.ContextTokens; got != 16_384 {
		t.Fatalf("context tokens = %d", got)
	}
	if got := cfg.LLM.ReasoningTokens; got != 2_048 {
		t.Fatalf("reasoning tokens = %d", got)
	}
	if got := cfg.LLM.MaxOutputTokens; got != 2_048 {
		t.Fatalf("max output tokens = %d", got)
	}
	if got := cfg.LLM.KeepAlive; got != "0" {
		t.Fatalf("keep alive = %q", got)
	}
}

func TestLoadFMProviderUsesSystemModel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[llm]\nprovider = 'fm'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LLM.Provider != "fm" || cfg.ModelName() != "system" {
		t.Fatalf("fm config = %+v", cfg.LLM)
	}
	cfg.LLM.Provider = "ollama"
	cfg, err = cfg.Resolve()
	if err != nil || cfg.ModelName() != Default().LLM.Model {
		t.Fatalf("switch back to Ollama = %+v, %v", cfg.LLM, err)
	}
}

func TestResolveRejectsUnknownModelProvider(t *testing.T) {
	cfg := Default()
	cfg.LLM.Provider = "typo"
	if _, err := cfg.Resolve(); err == nil {
		t.Fatal("expected unknown provider error")
	}
}

func TestBonsaiProviderPreservesOllamaSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg := Default()
	cfg.LLM.Endpoint = "http://localhost:11435"
	cfg.LLM.Model = "custom-ollama-model"
	cfg.LLM.Provider = "bonsai"
	if _, err := Write(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Bonsai.Endpoint != DefaultBonsaiEndpoint || loaded.ModelName() != DefaultBonsaiModel || loaded.LLM.Endpoint != cfg.LLM.Endpoint || loaded.LLM.Model != cfg.LLM.Model {
		t.Fatalf("config=%+v", loaded)
	}
	loaded.LLM.Provider = "ollama"
	loaded, err = loaded.Resolve()
	if err != nil || loaded.ModelName() != cfg.LLM.Model || loaded.LLM.Endpoint != cfg.LLM.Endpoint {
		t.Fatalf("switch back=%+v, %v", loaded, err)
	}
}

func TestFirstRunSetupProgressAndExistingConfigMigration(t *testing.T) {
	cfg := Default()
	if !cfg.NeedsSetup() || cfg.SetupStep() != "documents" {
		t.Fatal("new install should start at documents")
	}
	cfg.Paths.ArchiveRoot = t.TempDir()
	if cfg.NeedsSetup() {
		t.Fatal("existing configured installs should not re-enter setup")
	}
	cfg.Setup.Step = "scanner"
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := Write(path, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.NeedsSetup() || saved.SetupStep() != "scanner" {
		t.Fatalf("progress not preserved: %+v", saved.Setup)
	}
	cfg.Setup.Step = "complete"
	if cfg.NeedsSetup() {
		t.Fatal("completed setup should open archive")
	}
	cfg.Paths.ArchiveRoot = ""
	if !cfg.NeedsSetup() {
		t.Fatal("missing archive should re-enter setup")
	}
	cfg.Setup.Step = "typo"
	if _, err := cfg.Resolve(); err == nil {
		t.Fatal("invalid setup step accepted")
	}
}

func TestEmbeddingEndpointStaysLocal(t *testing.T) {
	for _, endpoint := range []string{"https://example.com", "http://192.168.1.2:11434", "http://localhost@example.com", "http://127.0.0.1:11434/forward", "http://localhost:11434?url=remote"} {
		cfg := Default()
		cfg.Embeddings.Endpoint = endpoint
		if _, err := cfg.Resolve(); err == nil {
			t.Fatalf("accepted %q", endpoint)
		}
	}
	for _, endpoint := range []string{"http://localhost:11434", "http://127.0.0.1:11434", "http://[::1]:11434"} {
		cfg := Default()
		cfg.Embeddings.Endpoint = endpoint
		cfg.LLM.Provider = "fm"
		got, err := cfg.Resolve()
		if err != nil {
			t.Fatal(err)
		}
		if got.Embeddings.Endpoint != endpoint || got.LLM.Provider != "fm" {
			t.Fatal("embedding config changed classification")
		}
	}
}

func TestFMProviderPreservesOllamaModel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg := Default()
	cfg.LLM.Model = "custom:7b"
	for _, provider := range []string{"fm", "bonsai", "fm", "ollama"} {
		cfg.LLM.Provider = provider
		if _, err := Write(path, cfg); err != nil {
			t.Fatal(err)
		}
		var err error
		if cfg, err = Load(path); err != nil {
			t.Fatal(err)
		}
		if cfg.LLM.Model != "custom:7b" {
			t.Fatalf("%s: Ollama model = %q", provider, cfg.LLM.Model)
		}
	}
	if cfg.ModelName() != "custom:7b" {
		t.Fatalf("model = %q", cfg.ModelName())
	}
	// Configurations saved by earlier versions while fm was selected.
	cfg.LLM.Model = "system"
	if cfg, err := cfg.Resolve(); err != nil || cfg.ModelName() != Default().LLM.Model {
		t.Fatalf("legacy model = %q, %v", cfg.ModelName(), err)
	}
}

func TestLoadOnlyDefaultsForMissingDefaultConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// The Makefile passes the default location explicitly.
	for _, path := range []string{"", DefaultPath(), "~/.paperless/config.toml"} {
		cfg, err := Load(path)
		if err != nil || !cfg.NeedsSetup() {
			t.Fatalf("first run with %q: %v", path, err)
		}
		if _, created, err := LoadOrCreate(path); err != nil || created {
			t.Fatalf("first run setup with %q: created=%v, %v", path, created, err)
		}
	}

	missing := filepath.Join(t.TempDir(), "new", "config.toml")
	if _, err := Load(missing); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), missing) {
		t.Fatalf("Load() error = %v, want missing config with its path", err)
	}
	cfg, created, err := LoadOrCreate(missing)
	if err != nil || !created || !cfg.NeedsSetup() {
		t.Fatalf("LoadOrCreate() = created %v, %v", created, err)
	}
	if _, err := Load(missing); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(missing, []byte("[service]\nport = 9988\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, created, err := LoadOrCreate(missing); err != nil || created || cfg.Service.Port != 9988 {
		t.Fatalf("existing config replaced: port=%d created=%v err=%v", cfg.Service.Port, created, err)
	}
}

func TestPathExpansion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("money", "expanded")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ path, want string }{
		{"", ""},
		{"~/Paperless/raw", filepath.Join(home, "Paperless/raw")},
		{"$HOME/Paperless/raw", filepath.Join(home, "Paperless/raw")},
		{"${HOME}/$money", filepath.Join(home, "expanded")},
		{"~/$money", filepath.Join(home, "expanded")},
		{"/Volumes/Cash $money", "/Volumes/Cash $money"},
		{"/Volumes/${money}/$HOME", "/Volumes/${money}/$HOME"},
		{"Cash $money", filepath.Join(cwd, "Cash $money")},
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte("[paths]\narchive_root = '"+tt.path+"'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Saving and reloading repeatedly must not change the folder again.
		for range 3 {
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Paths.ArchiveRoot != tt.want {
				t.Fatalf("%q resolved to %q, want %q", tt.path, cfg.Paths.ArchiveRoot, tt.want)
			}
			if _, err := Write(path, cfg); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestResolveRejectsInvalidDurations(t *testing.T) {
	for name, set := range map[string]func(*Config, int){
		"service.poll_seconds":           func(c *Config, v int) { c.Service.PollSeconds = v },
		"service.file_stability_seconds": func(c *Config, v int) { c.Service.FileStabilitySeconds = v },
		"llm.timeout_seconds":            func(c *Config, v int) { c.LLM.TimeoutSeconds = v },
	} {
		for value, valid := range map[int]bool{-1: false, 0: true, 1: true, maxSeconds: true, maxSeconds + 1: false, 10_000_000_000: false} {
			cfg := Default()
			set(&cfg, value)
			_, err := cfg.Resolve()
			if valid && err != nil {
				t.Errorf("%s = %d: %v", name, value, err)
			}
			if !valid && (err == nil || !strings.Contains(err.Error(), name)) {
				t.Errorf("%s = %d: error = %v", name, value, err)
			}
		}
	}
}

func runtimeConfig(base string) Config {
	cfg := Default()
	cfg.Paths = Paths{
		Inbox:       filepath.Join(base, "inbox"),
		Raw:         filepath.Join(base, "raw"),
		Processing:  filepath.Join(base, "processing"),
		Archive:     filepath.Join(base, "archive"),
		Review:      filepath.Join(base, "review"),
		Rejected:    filepath.Join(base, "rejected"),
		Duplicates:  filepath.Join(base, "duplicates"),
		Logs:        filepath.Join(base, "logs"),
		StateDir:    filepath.Join(base, "state"),
		ArchiveRoot: filepath.Join(base, "documents"),
	}
	return cfg
}

func wantMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s mode = %o, want %o", path, got, want)
	}
}

func TestEnsureDirsKeepsPrivateFoldersPrivate(t *testing.T) {
	for _, existing := range []bool{false, true} {
		base := filepath.Join(t.TempDir(), "Paperless")
		cfg := runtimeConfig(base)
		private := []string{cfg.Paths.Raw, cfg.Paths.Processing, cfg.Paths.Review, cfg.Paths.Rejected, cfg.Paths.Duplicates, cfg.Paths.Logs, cfg.Paths.StateDir}
		if err := os.MkdirAll(cfg.Paths.ArchiveRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		if existing {
			for _, dir := range private {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			// Sharing may have opened the inbox to a scanner account.
			if err := os.Mkdir(cfg.Paths.Inbox, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(cfg.Paths.Inbox, 0o775); err != nil {
				t.Fatal(err)
			}
		}
		if err := cfg.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		for _, dir := range private {
			wantMode(t, dir, 0o700)
		}
		if existing {
			wantMode(t, cfg.Paths.Inbox, 0o775)
		} else {
			wantMode(t, cfg.Paths.Inbox, 0o755)
		}
		wantMode(t, cfg.Paths.ArchiveRoot, 0o755)
		wantMode(t, base, 0o755)
	}
}

func TestEnsureDirsKeepsSharedFoldersReachable(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, cfg *Config)
	}{
		{"inbox inside", func(t *testing.T, cfg *Config) { cfg.Paths.Inbox = filepath.Join(cfg.Paths.Raw, "scanner", "inbox") }},
		{"same as inbox", func(t *testing.T, cfg *Config) { cfg.Paths.Inbox = cfg.Paths.Raw }},
		{"documents inside", func(t *testing.T, cfg *Config) { cfg.Paths.ArchiveRoot = filepath.Join(cfg.Paths.Raw, "documents") }},
		{"home inside", func(t *testing.T, cfg *Config) { t.Setenv("HOME", filepath.Join(cfg.Paths.Raw, "user")) }},
		{"inbox links inside", func(t *testing.T, cfg *Config) {
			target := filepath.Join(cfg.Paths.Raw, "inbox")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, cfg.Paths.Inbox); err != nil {
				t.Fatal(err)
			}
		}},
		{"folder is a link", func(t *testing.T, cfg *Config) {
			target := filepath.Join(filepath.Dir(cfg.Paths.Raw), "target")
			if err := os.Mkdir(target, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, cfg.Paths.Raw); err != nil {
				t.Fatal(err)
			}
			cfg.Paths.Inbox = filepath.Join(target, "inbox")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := runtimeConfig(t.TempDir())
			tt.setup(t, &cfg)
			// service install prepares a private folder before the inbox exists.
			if err := cfg.EnsurePrivateDir(cfg.Paths.Raw); err != nil {
				t.Fatal(err)
			}
			if err := cfg.EnsureDirs(); err != nil {
				t.Fatal(err)
			}
			wantMode(t, cfg.Paths.Raw, 0o755)
			wantMode(t, cfg.Paths.Processing, 0o700)
		})
	}
}
