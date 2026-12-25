package dependencies

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const File = "dependencies.json"

const (
	Toolchain = "toolchain"
	Hosts     = "hosts"
	Tools     = "tools"
	Images    = "images"
	Charts    = "charts"
	Actions   = "actions"
	Providers = "providers"
)

var (
	sections       = []string{Toolchain, Hosts, Tools, Images, Charts, Actions, Providers}
	placeholder    = regexp.MustCompile(`\{([a-z][a-z0-9_]*)\}`)
	sha256Pattern  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	digestPattern  = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	commitPattern  = regexp.MustCompile(`^[a-f0-9]{40}$`)
	slugPattern    = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	imagePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*\.[a-z]+(/[a-z0-9][a-z0-9._-]*)+$`)
	versionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
)

type Catalog map[string]map[string]Entry

type Entry struct {
	Fields   map[string]string
	Binaries map[string]string
	Untagged bool
	Allow    string
	Sources  map[string]string
	Pins     map[string][]string
	Modules  map[string]string
}

func (e *Entry) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	e.Fields = map[string]string{}
	for key, value := range raw {
		var err error
		switch key {
		case "pins":
			err = json.Unmarshal(value, &e.Pins)
		case "modules":
			err = json.Unmarshal(value, &e.Modules)
		case "binaries":
			err = json.Unmarshal(value, &e.Binaries)
		case "untagged":
			err = json.Unmarshal(value, &e.Untagged)
		case "allow":
			err = json.Unmarshal(value, &e.Allow)
		case "sources":
			err = json.Unmarshal(value, &e.Sources)
		default:
			var text string
			err = json.Unmarshal(value, &text)
			e.Fields[key] = text
		}
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	return nil
}

func Load(root string) (Catalog, error) {
	data, err := os.ReadFile(filepath.Join(root, File))
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

func Parse(data []byte) (Catalog, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var catalog Catalog
	if err := decoder.Decode(&catalog); err != nil {
		return nil, fmt.Errorf("%s: %w", File, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("%s: trailing data", File)
	}
	if err := catalog.validate(); err != nil {
		return nil, err
	}
	return catalog, nil
}

func (c Catalog) validate() error {
	var problems []error
	for _, section := range slices.Sorted(maps.Keys(c)) {
		if !slices.Contains(sections, section) {
			problems = append(problems, fmt.Errorf("%s: unknown section %q", File, section))
			continue
		}
		for _, id := range slices.Sorted(maps.Keys(c[section])) {
			if err := c[section][id].validate(section, id); err != nil {
				problems = append(problems, fmt.Errorf("%s.%s: %w", section, id, err))
			}
		}
	}
	return errors.Join(problems...)
}

func (e Entry) validate(section, id string) error {
	version, err := e.Value("version")
	if err != nil {
		return err
	}
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("invalid version %q", version)
	}
	for name := range e.Fields {
		if _, err := e.Value(name); err != nil {
			return err
		}
	}
	for _, path := range slices.Concat(slices.Collect(maps.Keys(e.Pins)), slices.Collect(maps.Keys(e.Modules))) {
		if filepath.IsAbs(path) || filepath.ToSlash(filepath.Clean(path)) != path || strings.HasPrefix(path, "../") {
			return fmt.Errorf("pin path %q is not a repository path", path)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(e.Modules)) {
		if _, err := e.module(path); err != nil {
			return err
		}
	}
	require := func(field string, pattern *regexp.Regexp) error {
		if value, err := e.Value(field); err != nil || !pattern.MatchString(value) {
			return errors.Join(fmt.Errorf("invalid %s %q", field, value), err)
		}
		return nil
	}
	switch section {
	case Tools:
		if len(e.Binaries) == 0 {
			return errors.New("no binaries")
		}
		if _, err = e.Value("url"); err == nil {
			err = require("sha256", sha256Pattern)
		}
	case Images:
		err = errors.Join(require("name", imagePattern), require("digest", digestPattern))
	case Charts:
		_, err = e.Value("repository")
	case Actions:
		if !slugPattern.MatchString(id) {
			return errors.New("action is not owner/repository")
		}
		err = require("revision", commitPattern)
	case Providers:
		if !slugPattern.MatchString(id) {
			return errors.New("provider is not namespace/name")
		}
	}
	if err != nil {
		return err
	}
	if _, err := regexp.Compile(e.Allow); err != nil {
		return fmt.Errorf("invalid allow %q", e.Allow)
	}
	_, err = e.upstreams(section, id)
	return err
}

func (e Entry) Value(name string) (string, error) {
	return e.resolve(name, nil)
}

func (e Entry) has(name string) bool {
	_, declared := e.Fields[name]
	_, digest := e.Fields["digest"]
	return declared || name == "hex" && digest
}

func (e Entry) resolve(name string, seen []string) (string, error) {
	if _, declared := e.Fields[name]; !declared && e.has(name) {
		digest, err := e.resolve("digest", seen)
		return strings.TrimPrefix(digest, "sha256:"), err
	}
	value, ok := e.Fields[name]
	if !ok || value == "" {
		return "", fmt.Errorf("no %s", name)
	}
	if slices.Contains(seen, name) {
		return "", fmt.Errorf("%s refers to itself", name)
	}
	var failure error
	resolved := placeholder.ReplaceAllStringFunc(value, func(match string) string {
		field := match[1 : len(match)-1]
		if !e.has(field) {
			return match
		}
		inner, err := e.resolve(field, append(seen, name))
		failure = errors.Join(failure, err)
		return inner
	})
	return resolved, failure
}

func (c Catalog) Entry(section, id string) (Entry, error) {
	entry, ok := c[section][id]
	if !ok {
		return Entry{}, fmt.Errorf("%s: no %s.%s", File, section, id)
	}
	return entry, nil
}

func (c Catalog) Value(section, id, field string) (string, error) {
	entry, err := c.Entry(section, id)
	if err != nil {
		return "", err
	}
	value, err := entry.Value(field)
	if err != nil {
		return "", fmt.Errorf("%s.%s: %w", section, id, err)
	}
	return value, nil
}

func (c Catalog) Image(id string) (string, error) {
	entry, err := c.Entry(Images, id)
	if err != nil {
		return "", err
	}
	name, _ := entry.Value("name")
	return entry.reference(name), nil
}

func (e Entry) reference(name string) string {
	version, _ := e.Value("version")
	digest, _ := e.Value("digest")
	if e.Untagged {
		return name + "@" + digest
	}
	return name + ":" + version + "@" + digest
}
