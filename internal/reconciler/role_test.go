package reconciler

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type reconcilerDefaults struct {
	VerifyCredentials []string       `yaml:"reconciler_verify_credentials"`
	ApplyCredentials  []string       `yaml:"reconciler_apply_credentials"`
	Shared            string         `yaml:"reconciler_shared"`
	KnownHosts        string         `yaml:"reconciler_known_hosts"`
	Verify            map[string]any `yaml:"reconciler_verify"`
	Apply             map[string]any `yaml:"reconciler_apply"`
}

func roleDefaults(t *testing.T) reconcilerDefaults {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "ansible", "roles", "reconciler", "defaults", "main.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var defaults reconcilerDefaults
	if err := yaml.Unmarshal(data, &defaults); err != nil {
		t.Fatal(err)
	}
	return defaults
}

// roleConfiguration writes a configuration from the role defaults the way the
// role installs it, with a fixed address in place of every host lookup.
func roleConfiguration(t *testing.T, defaults reconcilerDefaults, declared map[string]any) string {
	t.Helper()
	templated := regexp.MustCompile(`\{\{.*\}\}`)
	var resolve func(any) any
	resolve = func(value any) any {
		switch value := value.(type) {
		case map[string]any:
			for key, item := range value {
				value[key] = resolve(item)
			}
		case string:
			return templated.ReplaceAllString(strings.NewReplacer("{{ reconciler_shared }}", defaults.Shared, "{{ reconciler_known_hosts }}", defaults.KnownHosts).Replace(value), "100.64.0.1")
		}
		return value
	}
	data, err := json.Marshal(resolve(declared))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRoleConfigurationMatchesTheSupervisorSchema(t *testing.T) {
	t.Parallel()
	defaults := roleDefaults(t)
	if !slices.Equal(defaults.VerifyCredentials, VerifyCredentials) {
		t.Errorf("role lists verify credentials %q, supervisor reads %q", defaults.VerifyCredentials, VerifyCredentials)
	}
	if _, err := LoadConfig(roleConfiguration(t, defaults, defaults.Verify)); err != nil {
		t.Errorf("role configuration: %v", err)
	}
}

func TestApplyRoleConfigurationMatchesTheSupervisorSchema(t *testing.T) {
	t.Parallel()
	defaults := roleDefaults(t)
	if !slices.Equal(defaults.ApplyCredentials, ApplyCredentials) {
		t.Errorf("role lists apply credentials %q, supervisor reads %q", defaults.ApplyCredentials, ApplyCredentials)
	}
	if _, err := LoadApplyConfig(roleConfiguration(t, defaults, defaults.Apply)); err != nil {
		t.Errorf("role configuration: %v", err)
	}
}
