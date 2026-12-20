package config

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

type Config struct {
	Embeddings         Embeddings         `toml:"embeddings"`
	Paths              Paths              `toml:"paths"`
	Service            Service            `toml:"service"`
	OCR                OCR                `toml:"ocr"`
	Labels             Labels             `toml:"labels"`
	LLM                LLM                `toml:"llm"`
	Bonsai             Bonsai             `toml:"bonsai"`
	Setup              Setup              `toml:"setup"`
	Policy             Policy             `toml:"policy"`
	SenderFolders      map[string]string  `toml:"sender_folders"`
	RecipientProfiles  []RecipientProfile `toml:"recipient_profiles"`
	RecipientAddresses []string           `toml:"recipient_addresses"`
}

type RecipientProfile struct {
	ID           int64    `json:"id" toml:"-"`
	Name         string   `json:"name" toml:"name"`
	Scope        string   `json:"scope" toml:"scope"`
	Aliases      []string `json:"aliases" toml:"aliases"`
	Addresses    []string `json:"addresses" toml:"addresses"`
	FolderPrefix string   `json:"folder_prefix" toml:"folder_prefix"`
}

type Paths struct {
	Inbox       string `toml:"inbox"`
	Raw         string `toml:"raw"`
	Processing  string `toml:"processing"`
	Archive     string `toml:"archive"`
	Review      string `toml:"review"`
	Rejected    string `toml:"rejected"`
	Duplicates  string `toml:"duplicates"`
	Logs        string `toml:"logs"`
	StateDir    string `toml:"state_dir"`
	ArchiveRoot string `toml:"archive_root"`
}

// maxSeconds limits the configurable intervals and timeouts to one day.
const maxSeconds = 24 * 60 * 60

type Service struct {
	Host                 string `toml:"host"`
	Port                 int    `toml:"port"`
	PollSeconds          int    `toml:"poll_seconds"`
	FileStabilitySeconds int    `toml:"file_stability_seconds"`
	// AllowedHosts are extra hostnames, such as a proxy's, used to open the dashboard.
	AllowedHosts []string `toml:"allowed_hosts"`
}

// OCR engines for scanned pages. Embedded PDF text never needs one.
const (
	EngineOCRia     = "ocria"
	EngineTesseract = "tesseract"
)

type OCR struct {
	Engine            string   `toml:"engine"`
	Workers           int      `toml:"workers"`
	Languages         []string `toml:"languages"`
	RenderDPI         int      `toml:"render_dpi"`
	CropContent       bool     `toml:"crop_content"`
	CropPaddingPixels int      `toml:"crop_padding_pixels"`
	MinCropConfidence float64  `toml:"min_crop_confidence"`
}

// Engines that label text blocks as sender, subject, items and so on.
const (
	LabelsD1     = "d1"
	LabelsBonsai = "bonsai"
)

// Labels choose what labels text blocks. Endpoint optionally names a running
// llama.cpp server with a decision model; empty uses the installed one.
type Labels struct {
	Engine   string `toml:"engine"`
	Endpoint string `toml:"endpoint"`
}

type LLM struct {
	Provider        string `toml:"provider"`
	Endpoint        string `toml:"endpoint"`
	Model           string `toml:"model"`
	Enabled         bool   `toml:"enabled"`
	TimeoutSeconds  int    `toml:"timeout_seconds"`
	ContextTokens   int    `toml:"context_tokens"`
	ReasoningTokens int    `toml:"reasoning_tokens"`
	MaxOutputTokens int    `toml:"max_output_tokens"`
	KeepAlive       string `toml:"keep_alive"`
}

const DefaultBonsaiEndpoint = "http://127.0.0.1:8080"
const DefaultBonsaiModel = "Bonsai-8B"

// Bonsai keeps its server settings separate so selecting it preserves Ollama's
// endpoint and model. Shared inference limits remain in LLM.
type Bonsai struct {
	Endpoint string `toml:"endpoint"`
	Model    string `toml:"model"`
}

// Embeddings are independent of the document classification provider.
type Embeddings struct {
	Enabled        bool   `toml:"enabled" json:"enabled"`
	Endpoint       string `toml:"endpoint" json:"endpoint"`
	Model          string `toml:"model" json:"model"`
	TimeoutSeconds int    `toml:"timeout_seconds" json:"-"`
}

// localEndpoint keeps document text on this computer.
func localEndpoint(name, endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return fmt.Errorf("%s must be a local HTTP server URL", name)
	}
	ip := net.ParseIP(u.Hostname())
	if u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("%s must use localhost or a loopback IP address", name)
	}
	return nil
}

func (e Embeddings) Validate() error {
	if err := localEndpoint("embeddings.endpoint", e.Endpoint); err != nil {
		return err
	}
	if strings.TrimSpace(e.Model) == "" || len(e.Model) > 200 || strings.ContainsAny(e.Model, " \t\r\n") {
		return fmt.Errorf("embeddings.model must be a model name")
	}
	if e.TimeoutSeconds < 1 || e.TimeoutSeconds > 600 {
		return fmt.Errorf("embeddings.timeout_seconds must be between 1 and 600")
	}
	return nil
}

type Setup struct {
	Step string `toml:"step"`
}

// Older configurations with a documents folder are already set up. New
// installations enter the guide without forcing existing users through it.
func (c Config) SetupStep() string {
	if strings.TrimSpace(c.Paths.ArchiveRoot) == "" {
		return "documents"
	}
	if c.Setup.Step == "" {
		return "complete"
	}
	return c.Setup.Step
}

func (c Config) NeedsSetup() bool { return c.SetupStep() != "complete" }

type Policy struct {
	AutoFileMinConfidence   int      `toml:"auto_file_min_confidence"`
	MinApprovedExamples     int      `toml:"min_approved_examples"`
	AllowNewTopLevelFolders bool     `toml:"allow_new_top_level_folders"`
	KnownFolders            []string `toml:"known_folders"`
}

func DefaultPath() string {
	return filepath.Join(homeDir(), ".paperless", "config.toml")
}

func Default() Config {
	base := filepath.Join(homeDir(), "Paperless")
	return Config{
		Paths: Paths{
			Inbox:      filepath.Join(base, "inbox"),
			Raw:        filepath.Join(base, "raw"),
			Processing: filepath.Join(base, "processing"),
			Archive:    filepath.Join(base, "archive"),
			Review:     filepath.Join(base, "review"),
			Rejected:   filepath.Join(base, "rejected"),
			Duplicates: filepath.Join(base, "duplicates"),
			Logs:       filepath.Join(base, "logs"),
			StateDir:   filepath.Join(homeDir(), "Library", "Application Support", "Paperless"),
			// The document root is intentionally unset until the user chooses it.
			// Cloud-provider folders are valid once they are mounted locally.
			ArchiveRoot: "",
		},
		Service: Service{
			Host:                 "127.0.0.1",
			Port:                 8844,
			PollSeconds:          5,
			FileStabilitySeconds: 10,
		},
		OCR: OCR{
			Engine:            EngineOCRia,
			Workers:           2,
			Languages:         []string{"deu", "eng"},
			RenderDPI:         300,
			CropContent:       true,
			CropPaddingPixels: 30,
			MinCropConfidence: 0.75,
		},
		Labels: Labels{Engine: LabelsD1},
		LLM: LLM{
			Provider:        "ollama",
			Endpoint:        "http://localhost:11434",
			Model:           "qwen3.5:9b-q4_K_M",
			Enabled:         true,
			TimeoutSeconds:  360,
			ContextTokens:   16_384,
			ReasoningTokens: 2_048,
			MaxOutputTokens: 2_048,
			KeepAlive:       "0",
		},
		Embeddings: Embeddings{Endpoint: "http://127.0.0.1:11434", Model: "embeddinggemma", TimeoutSeconds: 120},
		Bonsai:     Bonsai{Endpoint: DefaultBonsaiEndpoint, Model: DefaultBonsaiModel},
		Policy: Policy{
			AutoFileMinConfidence:   92,
			MinApprovedExamples:     2,
			AllowNewTopLevelFolders: false,
			KnownFolders:            []string{},
		},
		SenderFolders: map[string]string{},
	}
}

// ResolvePath returns the absolute location of a configuration file, using the
// default location when path is empty.
func ResolvePath(path string) string {
	if strings.TrimSpace(path) == "" {
		path = DefaultPath()
	}
	return expand(path)
}

// Load reads a configuration. Only the default location may be missing, so that
// a first run works without any configuration; a missing file anywhere else is
// most likely a mistyped path. The Makefile always passes --config, so the
// default location is recognized by its path and not by whether it was given.
func Load(path string) (Config, error) {
	cfg := Default()
	path = ResolvePath(path)
	if _, err := os.Stat(path); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return cfg, err
		}
		if path == ResolvePath("") {
			return cfg, nil
		}
		return cfg, fmt.Errorf("config file %s: %w; check the --config path, or create it with the init or configure command", path, os.ErrNotExist)
	}
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return cfg, err
	}
	return cfg.Resolve()
}

// LoadOrCreate is Load for setup commands, which may be given a new path. It
// writes the defaults to a missing explicit path and reports whether it did.
func LoadOrCreate(path string) (cfg Config, created bool, err error) {
	cfg, err = Load(path)
	if !errors.Is(err, os.ErrNotExist) {
		return cfg, false, err
	}
	if _, err := WriteDefault(path, Default(), false); err != nil {
		return cfg, false, err
	}
	cfg, err = Load(path)
	return cfg, true, err
}

func (c Config) Resolve() (Config, error) {
	paths := []*string{
		&c.Paths.Inbox,
		&c.Paths.Raw,
		&c.Paths.Processing,
		&c.Paths.Archive,
		&c.Paths.Review,
		&c.Paths.Rejected,
		&c.Paths.Duplicates,
		&c.Paths.Logs,
		&c.Paths.StateDir,
		&c.Paths.ArchiveRoot,
	}
	for _, value := range paths {
		*value = expand(*value)
	}
	if c.Service.Host == "" {
		c.Service.Host = "127.0.0.1"
	}
	if c.Service.Port == 0 {
		c.Service.Port = 8844
	}
	if c.Service.Port < 1 || c.Service.Port > 65535 {
		return Config{}, fmt.Errorf("service port must be between 1 and 65535")
	}
	if c.Service.PollSeconds == 0 {
		c.Service.PollSeconds = 5
	}
	if c.Service.FileStabilitySeconds == 0 {
		c.Service.FileStabilitySeconds = 10
	}
	c.OCR.Engine = strings.ToLower(strings.TrimSpace(c.OCR.Engine))
	if c.OCR.Engine == "" {
		c.OCR.Engine = EngineOCRia
	}
	if c.OCR.Engine != EngineOCRia && c.OCR.Engine != EngineTesseract {
		return Config{}, fmt.Errorf("ocr.engine must be ocria or tesseract")
	}
	c.Labels.Engine = strings.ToLower(strings.TrimSpace(c.Labels.Engine))
	if c.Labels.Engine == "" {
		c.Labels.Engine = LabelsD1
	}
	if c.Labels.Engine != LabelsD1 && c.Labels.Engine != LabelsBonsai {
		return Config{}, fmt.Errorf("labels.engine must be d1 or bonsai")
	}
	if c.Labels.Endpoint != "" {
		if err := localEndpoint("labels.endpoint", c.Labels.Endpoint); err != nil {
			return Config{}, err
		}
	}
	if c.LLM.TimeoutSeconds == 0 {
		c.LLM.TimeoutSeconds = 360
	}
	// The upper bound also keeps conversions to time.Duration from overflowing.
	for _, setting := range []struct {
		name  string
		value int
	}{
		{"service.poll_seconds", c.Service.PollSeconds},
		{"service.file_stability_seconds", c.Service.FileStabilitySeconds},
		{"llm.timeout_seconds", c.LLM.TimeoutSeconds},
	} {
		if setting.value < 1 || setting.value > maxSeconds {
			return Config{}, fmt.Errorf("%s must be between 1 and %d, got %d", setting.name, maxSeconds, setting.value)
		}
	}
	if c.OCR.RenderDPI == 0 {
		c.OCR.RenderDPI = 300
	}
	if c.OCR.CropPaddingPixels == 0 {
		c.OCR.CropPaddingPixels = 30
	}
	if c.OCR.MinCropConfidence == 0 {
		c.OCR.MinCropConfidence = 0.75
	}
	if c.LLM.Endpoint == "" {
		c.LLM.Endpoint = "http://localhost:11434"
	}
	c.LLM.Provider = strings.ToLower(strings.TrimSpace(c.LLM.Provider))
	if c.LLM.Provider == "" {
		c.LLM.Provider = "ollama"
	}
	if c.LLM.Provider != "ollama" && c.LLM.Provider != "fm" && c.LLM.Provider != "bonsai" {
		return Config{}, fmt.Errorf("llm.provider must be ollama, fm, or bonsai")
	}
	// llm.model always holds the Ollama model, whichever provider is selected, so
	// switching providers preserves it. Earlier versions saved "system" for fm.
	if c.LLM.Model == "" || c.LLM.Model == "system" {
		c.LLM.Model = "qwen3.5:9b-q4_K_M"
	}
	if c.LLM.ContextTokens == 0 {
		c.LLM.ContextTokens = 16_384
	}
	if c.LLM.ReasoningTokens == 0 {
		c.LLM.ReasoningTokens = 2_048
	}
	if c.LLM.MaxOutputTokens == 0 {
		c.LLM.MaxOutputTokens = 2_048
	}
	if c.LLM.KeepAlive == "" {
		c.LLM.KeepAlive = "0"
	}
	if c.Bonsai.Endpoint == "" {
		c.Bonsai.Endpoint = DefaultBonsaiEndpoint
	}
	if c.Bonsai.Model == "" {
		c.Bonsai.Model = DefaultBonsaiModel
	}
	if c.Embeddings.Endpoint == "" {
		c.Embeddings.Endpoint = "http://127.0.0.1:11434"
	}
	if c.Embeddings.Model == "" {
		c.Embeddings.Model = "embeddinggemma"
	}
	if c.Embeddings.TimeoutSeconds == 0 {
		c.Embeddings.TimeoutSeconds = 120
	}
	if err := c.Embeddings.Validate(); err != nil {
		return Config{}, err
	}
	switch c.Setup.Step {
	case "", "documents", "scanner", "model", "ready", "complete":
	default:
		return Config{}, fmt.Errorf("invalid setup.step %q", c.Setup.Step)
	}
	return c, nil
}

// ModelName returns the model used by the selected provider.
func (c Config) ModelName() string {
	switch c.LLM.Provider {
	case "bonsai":
		return c.Bonsai.Model
	case "fm":
		return "system" // Apple's on-device model as exposed by the fm command.
	default:
		return c.LLM.Model
	}
}

// DashboardURL returns the browser-facing URL for the configured service.
// Wildcard bind addresses are replaced with loopback because they are not
// useful destinations for a local browser.
func (c Config) DashboardURL() string {
	host := strings.TrimSpace(c.Service.Host)
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(c.Service.Port))
}

func (c Config) DBPath() string {
	return filepath.Join(c.Paths.StateDir, "paperless.sqlite")
}

func (c Config) RuntimeDirs() []string {
	return []string{
		c.Paths.Inbox,
		c.Paths.Raw,
		c.Paths.Processing,
		c.Paths.Archive,
		c.Paths.Review,
		c.Paths.Rejected,
		c.Paths.Duplicates,
		c.Paths.Logs,
		c.Paths.StateDir,
	}
}

// EnsureDirs creates the runtime folders. Folders holding scans, extracted text
// or logs are private to the user. The inbox is not, because a separate scanner
// account may write to it over SMB.
func (c Config) EnsureDirs() error {
	for _, dir := range []string{c.Paths.Inbox, c.Paths.Archive} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	for _, dir := range []string{
		c.Paths.Raw,
		c.Paths.Processing,
		c.Paths.Review,
		c.Paths.Rejected,
		c.Paths.Duplicates,
		c.Paths.Logs,
		c.Paths.StateDir,
	} {
		if err := c.EnsurePrivateDir(dir); err != nil {
			return err
		}
	}
	return nil
}

// EnsurePrivateDir creates dir for the current user only and tightens an
// existing one. A folder that contains the inbox, the documents directory or
// the home directory keeps its permissions, since restricting it would also cut
// off access to those.
func (c Config) EnsurePrivateDir(dir string) error {
	// Restrict the folder only after creating it: MkdirAll applies its mode to
	// missing parents too, and those may hold a shared inbox.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	for _, shared := range []string{c.Paths.Inbox, c.Paths.ArchiveRoot, homeDir()} {
		if shared != "" && containsPath(info, shared) {
			slog.Warn("folder stays readable by other users because it contains a shared folder", "folder", dir, "contains", shared)
			return nil
		}
	}
	// Some volumes do not support permissions, and the folder may belong to
	// another user. Neither should stop an installation that already works.
	if err := os.Chmod(dir, info.Mode().Perm()&0o700); err != nil {
		slog.Warn("could not make folder private", "folder", dir, "error", err)
	}
	return nil
}

// containsPath reports whether dir is path or one of its ancestors. It compares
// files rather than names, as paths may differ in case or go through symlinks.
func containsPath(dir os.FileInfo, path string) bool {
	paths := []string{path}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		paths = append(paths, resolved)
	}
	for _, path := range paths {
		for {
			if info, err := os.Stat(path); err == nil && os.SameFile(dir, info) {
				return true
			}
			parent := filepath.Dir(path)
			if parent == path {
				break
			}
			path = parent
		}
	}
	return false
}

func WriteDefault(path string, cfg Config, force bool) (string, error) {
	path = ResolvePath(path)
	if _, err := os.Stat(path); err == nil && !force {
		return "", fmt.Errorf("config already exists: %s", path)
	}
	return Write(path, cfg)
}

// Write atomically replaces a Paperless configuration file. It is used by the
// guided local setup as well as the command-line configure flow.
func Write(path string, cfg Config) (string, error) {
	path = ResolvePath(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	cfg, err := cfg.Resolve()
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(cfg); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".paperless-config-*")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return "", err
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return "", err
	}
	return path, nil
}

// expand makes a path absolute. Only a path that starts with ~/ or a variable
// such as $HOME has its variables expanded; a dollar sign anywhere else is part
// of a folder name. Expanded paths are absolute and therefore stay unchanged
// when they are saved, reloaded or resolved again.
func expand(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		path = filepath.Join(homeDir(), os.ExpandEnv(rest))
	} else if strings.HasPrefix(path, "$") {
		path = os.ExpandEnv(path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		return home
	}
	return "."
}
