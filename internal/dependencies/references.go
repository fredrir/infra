package dependencies

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

const firstParty = "ghcr.io/fredrir/"

var (
	imageReference    = regexp.MustCompile(`([a-z0-9][a-z0-9._/-]*)(?::([A-Za-z0-9][A-Za-z0-9._-]*))?@(sha256:[a-f0-9]{64})`)
	actionReference   = regexp.MustCompile(`(uses:\s*)([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)((?:/[A-Za-z0-9_./-]+)?@)([a-f0-9]{40})`)
	chartReference    = regexp.MustCompile(`(?m)^(\s+chart: )(\S+)(\n\s+version: )(\S+)$`)
	providerReference = regexp.MustCompile(`(source\s*=\s*")([a-z0-9-]+/[a-z0-9-]+)("\s*\n\s*version\s*=\s*")([^"]+)(")`)
	lockedProvider    = regexp.MustCompile(`provider "registry\.opentofu\.org/([a-z0-9-]+/[a-z0-9-]+)" \{\n\s*version\s*=\s*"([^"]+)"`)
	digits            = regexp.MustCompile(`[0-9]+`)

	imageRoots = []string{".github", "ansible", "build/projects", "build/toolchain.json", "build/tools", "charts", "cmd", "dev", "images", "internal", "platform"}
	recorded   = []string{
		"ansible/roles/ci_runtime/files/kata-runtime.json",
		"images/source-watcher/qualification.json",
		"images/source-watcher/upstream-scan.json",
		"platform/clusters/production/flux-system/gotk-components.yaml",
	}
)

type reference struct {
	section string
	roots   []string
	keep    func(string) bool
	pattern *regexp.Regexp
	rewrite func(catalog map[string]Entry, path string, content []byte, match []int, used map[string]bool) (string, error)
}

func (r reference) apply(files *tree, catalog Catalog) []error {
	paths, err := files.files(r.roots, r.keep)
	if err != nil {
		return []error{err}
	}
	var problems []error
	used := map[string]bool{}
	for _, path := range paths {
		content, err := files.read(path)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		var updated []byte
		last := 0
		for _, match := range r.pattern.FindAllSubmatchIndex(content, -1) {
			replacement, err := r.rewrite(catalog[r.section], path, content, match, used)
			if err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", path, err))
				continue
			}
			updated = append(append(updated, content[last:match[0]]...), replacement...)
			last = match[1]
		}
		files.write(path, append(updated, content[last:]...))
	}
	for _, id := range slices.Sorted(maps.Keys(catalog[r.section])) {
		if !used[id] && len(catalog[r.section][id].Pins) == 0 {
			problems = append(problems, fmt.Errorf("%s.%s is not used", r.section, id))
		}
	}
	return problems
}

func text(extensions ...string) func(string) bool {
	return func(path string) bool {
		return slices.ContainsFunc(extensions, func(extension string) bool { return strings.HasSuffix(path, extension) })
	}
}

func canonicalImage(name string) string {
	registry, _, nested := strings.Cut(name, "/")
	switch {
	case !nested:
		return "docker.io/library/" + name
	case !strings.ContainsAny(registry, ".:") && registry != "localhost":
		return "docker.io/" + name
	default:
		return name
	}
}

func shape(tag string) string {
	return digits.ReplaceAllString(tag, "N")
}

func images(covered map[string][]string) reference {
	scanned := func(path string) bool {
		return !strings.HasSuffix(path, "_test.go") && !strings.HasSuffix(path, ".sops.yaml") && !slices.Contains(recorded, path)
	}
	return reference{section: Images, roots: imageRoots, keep: scanned, pattern: imageReference, rewrite: func(catalog map[string]Entry, path string, content []byte, match []int, used map[string]bool) (string, error) {
		found := string(content[match[0]:match[1]])
		name := string(content[match[2]:match[3]])
		for _, rendered := range covered[path] {
			for offset := 0; ; {
				index := strings.Index(string(content[offset:]), rendered)
				if index < 0 {
					break
				}
				if offset+index < match[1] && match[0] < offset+index+len(rendered) {
					return found, nil
				}
				offset += index + 1
			}
		}
		canonical := canonicalImage(name)
		if strings.HasPrefix(canonical, firstParty) {
			return found, nil
		}
		tag := ""
		if match[4] >= 0 {
			tag = string(content[match[4]:match[5]])
		}
		id, err := imageEntry(catalog, canonical, tag)
		if err != nil {
			return "", err
		}
		used[id] = true
		return catalog[id].reference(name), nil
	}}
}

func imageEntry(catalog map[string]Entry, name, tag string) (string, error) {
	var candidates []string
	for _, id := range slices.Sorted(maps.Keys(catalog)) {
		if catalog[id].Fields["name"] == name {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("image %s is not in %s", name, File)
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	matching := slices.DeleteFunc(slices.Clone(candidates), func(id string) bool {
		entry := catalog[id]
		if tag == "" {
			return !entry.Untagged
		}
		return entry.Untagged || shape(entry.Fields["version"]) != shape(tag)
	})
	if len(matching) != 1 {
		return "", fmt.Errorf("image %s:%s matches %d of %s", name, tag, len(matching), strings.Join(candidates, ", "))
	}
	return matching[0], nil
}

var actions = reference{section: Actions, roots: []string{".github"}, keep: text(".yml", ".yaml"), pattern: actionReference, rewrite: func(catalog map[string]Entry, _ string, content []byte, match []int, used map[string]bool) (string, error) {
	id := string(content[match[4]:match[5]])
	entry, ok := catalog[id]
	if !ok {
		return "", fmt.Errorf("action %s is not in %s", id, File)
	}
	used[id] = true
	return string(content[match[2]:match[7]]) + entry.Fields["revision"], nil
}}

var charts = reference{section: Charts, roots: []string{"platform", "charts"}, keep: func(path string) bool {
	return strings.HasSuffix(path, ".yaml") && !slices.Contains(recorded, path) && !strings.HasSuffix(path, ".sops.yaml")
}, pattern: chartReference, rewrite: func(catalog map[string]Entry, _ string, content []byte, match []int, used map[string]bool) (string, error) {
	id := string(content[match[4]:match[5]])
	entry, ok := catalog[id]
	if !ok {
		return "", fmt.Errorf("chart %s is not in %s", id, File)
	}
	used[id] = true
	return string(content[match[2]:match[7]]) + entry.Fields["version"], nil
}}

var providers = reference{section: Providers, roots: []string{"tofu"}, keep: text(".tf"), pattern: providerReference, rewrite: func(catalog map[string]Entry, _ string, content []byte, match []int, used map[string]bool) (string, error) {
	id := string(content[match[4]:match[5]])
	entry, ok := catalog[id]
	if !ok {
		return "", fmt.Errorf("provider %s is not in %s", id, File)
	}
	used[id] = true
	return string(content[match[2]:match[7]]) + entry.Fields["version"] + string(content[match[10]:match[11]]), nil
}}

func staleLocks(files *tree, catalog Catalog) ([]string, []error) {
	paths, err := files.files([]string{"tofu"}, func(path string) bool { return strings.HasSuffix(path, "/.terraform.lock.hcl") })
	if err != nil {
		return nil, []error{err}
	}
	var stale []string
	var problems []error
	for _, path := range paths {
		content, err := files.read(path)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		for _, match := range lockedProvider.FindAllSubmatch(content, -1) {
			if entry, ok := catalog[Providers][string(match[1])]; ok && entry.Fields["version"] != string(match[2]) {
				stale = append(stale, strings.TrimSuffix(path, "/.terraform.lock.hcl"))
				break
			}
		}
	}
	return stale, problems
}
