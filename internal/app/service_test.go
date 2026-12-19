package app

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"howett.net/plist"
)

func TestLaunchAgentFindsToolsAndConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ config, want string }{
		{"local/config.toml", filepath.Join(cwd, "local/config.toml")},
		{"/etc/paperless.toml", "/etc/paperless.toml"},
		{"", filepath.Join(home, ".paperless/config.toml")},
	} {
		path, err := writeLaunchAgent(testServerConfig(t.TempDir()), tt.config)
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(home, "Library/LaunchAgents", launchAgentLabel+".plist"); path != want {
			t.Fatalf("agent path = %q, want %q", path, want)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var agent struct {
			ProgramArguments     []string
			EnvironmentVariables map[string]string
		}
		if _, err := plist.Unmarshal(data, &agent); err != nil {
			t.Fatal(err)
		}
		if len(agent.ProgramArguments) != 4 || !slices.Equal(agent.ProgramArguments[1:], []string{"--config", tt.want, "run"}) {
			t.Errorf("arguments = %q, want config %q", agent.ProgramArguments, tt.want)
		}
		path = agent.EnvironmentVariables["PATH"]
		for _, dir := range []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin"} {
			if !slices.Contains(filepath.SplitList(path), dir) {
				t.Errorf("PATH = %q, missing %s", path, dir)
			}
		}
	}
}
