package repolint

import (
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type sopsCreationRule struct {
	PathRegex string `yaml:"path_regex"`
	KeyGroups []struct {
		Age []string `yaml:"age"`
	} `yaml:"key_groups"`
}

func sopsRecipients(t *testing.T, path string) []string {
	t.Helper()
	var file struct {
		SOPS struct {
			Age []struct {
				Recipient string `yaml:"recipient"`
			} `yaml:"age"`
		} `yaml:"sops"`
	}
	if err := yaml.Unmarshal(read(t, path), &file); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	var recipients []string
	for _, entry := range file.SOPS.Age {
		recipients = append(recipients, entry.Recipient)
	}
	slices.Sort(recipients)
	return recipients
}

func TestHostSecretRecipientsAgreeWithTheirCreationRule(t *testing.T) {
	repository := root(t)
	var config struct {
		CreationRules []sopsCreationRule `yaml:"creation_rules"`
	}
	if err := yaml.Unmarshal(read(t, filepath.Join(repository, ".sops.yaml")), &config); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(repository, "ansible/roles/*/files/*.sops.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	operator, err := filepath.Glob(filepath.Join(repository, "secrets/operator.sops.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range append(files, operator...) {
		relative, err := filepath.Rel(repository, file)
		if err != nil {
			t.Fatal(err)
		}
		index := slices.IndexFunc(config.CreationRules, func(rule sopsCreationRule) bool {
			return regexp.MustCompile(rule.PathRegex).MatchString(relative)
		})
		if index < 0 {
			t.Errorf("%s matches no creation rule in .sops.yaml", relative)
			continue
		}
		var declared []string
		for _, group := range config.CreationRules[index].KeyGroups {
			declared = append(declared, group.Age...)
		}
		slices.Sort(declared)
		if encrypted := sopsRecipients(t, file); !slices.Equal(encrypted, declared) {
			t.Errorf("%s is encrypted to %v, .sops.yaml declares %v; sops updatekeys %s brings them together", relative, encrypted, declared, relative)
		}
	}
}

func TestGatusPlaceholdersAgreeWithItsSecretKeys(t *testing.T) {
	repository := root(t)
	config := string(read(t, filepath.Join(repository, "ansible/roles/gatus/templates/config.yaml.j2")))
	placeholders := map[string]bool{}
	for _, match := range regexp.MustCompile(`\$\{([A-Z0-9_]+)\}`).FindAllStringSubmatch(config, -1) {
		placeholders[match[1]] = true
	}
	var secrets map[string]any
	if err := yaml.Unmarshal(read(t, filepath.Join(repository, "ansible/roles/gatus/files/secrets.sops.yaml")), &secrets); err != nil {
		t.Fatal(err)
	}
	delete(secrets, "sops")
	if got, want := slices.Sorted(maps.Keys(placeholders)), slices.Sorted(maps.Keys(secrets)); !slices.Equal(got, want) {
		t.Fatalf("Gatus config placeholders %v differ from the keys of its secrets file %v", got, want)
	}
}

func TestSOPSFileRecipientsAgreeWithDeclaredKeys(t *testing.T) {
	repository := root(t)
	var config struct {
		Keys []string `yaml:"keys"`
	}
	if err := yaml.Unmarshal(read(t, filepath.Join(repository, ".sops.yaml")), &config); err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, pattern := range []string{"ansible/roles/*/files/*.sops.yaml", "secrets/*.yaml"} {
		matches, err := filepath.Glob(filepath.Join(repository, pattern))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, matches...)
	}
	if err := filepath.WalkDir(filepath.Join(repository, "platform"), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".sops.yaml") {
			files = append(files, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		for _, recipient := range sopsRecipients(t, path) {
			if !slices.Contains(config.Keys, recipient) {
				relative, _ := filepath.Rel(repository, path)
				t.Errorf("%s is encrypted to %s, which is not among the keys in .sops.yaml", relative, recipient)
			}
		}
	}
}
