package contracts

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/fredrir/infra/internal/dependencies"
)

type renovateManager struct {
	ManagerFilePatterns []string `json:"managerFilePatterns"`
	MatchStrings        []string `json:"matchStrings"`
	DepNameTemplate     string   `json:"depNameTemplate"`
	DatasourceTemplate  string   `json:"datasourceTemplate"`
}

type renovateRule struct {
	MatchDatasources []string `json:"matchDatasources"`
	MatchUpdateTypes []string `json:"matchUpdateTypes"`
	Enabled          *bool    `json:"enabled"`
}

func (r renovateRule) disablesDigestUpdates(datasource string) bool {
	return slices.Contains(r.MatchDatasources, datasource) && slices.Equal(r.MatchUpdateTypes, []string{"digest"}) && r.Enabled != nil && !*r.Enabled
}

func TestRenovateUpdatesOnlyTheDependencyCatalog(t *testing.T) {
	repository := root(t)
	var config struct {
		EnabledManagers   []string                   `json:"enabledManagers"`
		CustomManagers    []renovateManager          `json:"customManagers"`
		CustomDatasources map[string]json.RawMessage `json:"customDatasources"`
		PackageRules      []renovateRule             `json:"packageRules"`
	}
	if err := json.Unmarshal(read(t, filepath.Join(repository, "renovate.json")), &config); err != nil {
		t.Fatal(err)
	}
	for _, manager := range config.EnabledManagers {
		if !slices.Contains([]string{"pep621", "nix", "custom.regex"}, manager) {
			t.Errorf("Renovate manager %s edits files that %s owns", manager, dependencies.File)
		}
	}
	for name := range config.CustomDatasources {
		if !slices.ContainsFunc(config.PackageRules, func(rule renovateRule) bool { return rule.disablesDigestUpdates("custom." + name) }) {
			t.Errorf("Renovate may rewrite the pinned digest of an unchanged custom.%s version", name)
		}
	}
	content := string(read(t, filepath.Join(repository, dependencies.File)))
	tracked := map[string]string{}
	for _, manager := range config.CustomManagers {
		if !slices.Equal(manager.ManagerFilePatterns, []string{`/^dependencies\.json$/`}) {
			t.Errorf("Renovate manager for %s reads %v", manager.DatasourceTemplate, manager.ManagerFilePatterns)
		}
		if custom, ok := strings.CutPrefix(manager.DatasourceTemplate, "custom."); ok && config.CustomDatasources[custom] == nil {
			t.Errorf("Renovate manager uses the undeclared datasource %s", manager.DatasourceTemplate)
		}
		for _, matchString := range manager.MatchStrings {
			expression := regexp.MustCompile(matchString)
			for _, match := range expression.FindAllStringSubmatch(content, -1) {
				groups := map[string]string{}
				for index, name := range expression.SubexpNames() {
					groups[name] = match[index]
				}
				name := groups["depName"]
				if manager.DepNameTemplate != "" {
					name = strings.NewReplacer("{{{registry}}}", groups["registry"], "{{{chart}}}", groups["chart"]).Replace(manager.DepNameTemplate)
				}
				key := manager.DatasourceTemplate + " " + name + " " + groups["currentValue"] + " " + groups["currentDigest"]
				if previous, taken := tracked[key]; taken {
					t.Errorf("Renovate tracks %s twice: %q and %q", key, previous, match[0])
				}
				tracked[key] = match[0]
			}
		}
	}
	catalog, err := dependencies.Load(repository)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]bool{}
	field := func(section, id, name string) string {
		value, err := catalog.Value(section, id, name)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	for id, entry := range catalog[dependencies.Images] {
		if !entry.Untagged {
			expected["docker "+field(dependencies.Images, id, "name")+" "+field(dependencies.Images, id, "version")+" "+field(dependencies.Images, id, "digest")] = true
		}
	}
	for id := range catalog[dependencies.Actions] {
		if version := field(dependencies.Actions, id, "version"); strings.HasPrefix(version, "v") {
			expected["github-tags "+id+" "+version+" "+field(dependencies.Actions, id, "revision")] = true
		}
	}
	for id := range catalog[dependencies.Charts] {
		repository, version := field(dependencies.Charts, id, "repository"), field(dependencies.Charts, id, "version")
		if registry, oci := strings.CutPrefix(repository, "oci://"); oci {
			expected["docker "+registry+"/"+id+" "+version+" "] = true
		} else {
			expected["helm "+id+" "+version+" "] = true
		}
	}
	for id := range catalog[dependencies.Providers] {
		expected["terraform-provider "+id+" "+field(dependencies.Providers, id, "version")+" "] = true
	}
	released := map[string][2]string{
		"custom.actions-runner": {dependencies.Hosts, "actions-runner"}, "custom.node-exporter": {dependencies.Hosts, "node-exporter"},
		"custom.cargo-zigbuild": {dependencies.Toolchain, "cargo-zigbuild"}, "custom.sccache": {dependencies.Toolchain, "sccache"},
		"custom.cargo-nextest": {dependencies.Toolchain, "cargo-nextest"}, "custom.cargo-audit": {dependencies.Toolchain, "cargo-audit"},
		"custom.ziglang": {dependencies.Toolchain, "zig"},
	}
	for datasource, entry := range released {
		found := false
		suffix := " " + field(entry[0], entry[1], "version") + " " + field(entry[0], entry[1], "sha256")
		for key := range tracked {
			if strings.HasPrefix(key, datasource+" ") && strings.HasSuffix(key, suffix) {
				expected[key], found = true, true
			}
		}
		if !found {
			t.Errorf("Renovate does not update %s.%s with its digest", entry[0], entry[1])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(expected)) {
		if _, ok := tracked[key]; !ok {
			t.Errorf("Renovate does not track %s", key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(tracked)) {
		if !expected[key] {
			t.Errorf("Renovate tracks %s, which %s does not declare that way", key, dependencies.File)
		}
	}
}
