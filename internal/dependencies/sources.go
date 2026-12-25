package dependencies

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

const (
	registrySource = "oci"
	layerSource    = "oci+layer"
	memberSource   = "oci+file"
	gitSource      = "git"
	fileSource     = "https"
	chartSource    = "helm"
	providerSource = "opentofu"
	hole           = `[A-Za-z0-9._+-]+`
)

var releaseAsset = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/releases/download/(.+)/[^/]+$`)

// A source says where a field's value is looked up. The member of an
// oci+layer or oci+file source is a file in the linux/amd64 image: the first
// yields the digest of the layer that holds it, the second the file's checksum.
type source struct {
	kind     string
	locator  string
	selector string
	member   string
}

func parseSource(text string) (source, error) {
	switch {
	case strings.HasPrefix(text, "oci://"), strings.HasPrefix(text, layerSource+"://"), strings.HasPrefix(text, memberSource+"://"):
		kind, reference, _ := strings.Cut(text, "://")
		reference, member, _ := strings.Cut(reference, "#")
		colon := strings.LastIndex(reference, ":")
		if colon <= strings.LastIndex(reference, "/") {
			return source{}, fmt.Errorf("source %q names no tag", text)
		}
		if (kind == registrySource) != (member == "") {
			return source{}, fmt.Errorf("source %q names a file only for %s and %s", text, layerSource, memberSource)
		}
		return source{kind, reference[:colon], reference[colon+1:], member}, nil
	case strings.HasPrefix(text, "git+https://"):
		repository, ref, found := strings.Cut(strings.TrimPrefix(text, "git+"), "#")
		if !found || ref == "" {
			return source{}, fmt.Errorf("source %q names no ref", text)
		}
		return source{kind: gitSource, locator: repository, selector: ref}, nil
	case strings.HasPrefix(text, "https://"):
		location, selector, _ := strings.Cut(text, "#")
		return source{kind: fileSource, locator: location, selector: selector}, nil
	}
	return source{}, fmt.Errorf("source %q is not oci://, %s://, %s://, git+https:// or https://", text, layerSource, memberSource)
}

func (s source) searches(field string) bool {
	return s.kind == chartSource || s.kind == providerSource || strings.Contains(s.selector, "{"+field+"}")
}

func (s source) String() string {
	return strings.TrimSpace(s.kind + " " + s.locator + " " + s.selector + " " + s.member)
}

func encoding(value string) *regexp.Regexp {
	for _, pattern := range []*regexp.Regexp{sha256Pattern, digestPattern, commitPattern} {
		if pattern.MatchString(value) {
			return pattern
		}
	}
	return nil
}

func opaque(value string) bool {
	return encoding(value) != nil
}

func (e Entry) versioned(field string, from source) bool {
	return from.searches(field) && !opaque(e.Fields[field])
}

func (e Entry) references(template string, seen []string) []string {
	var fields []string
	for _, match := range placeholder.FindAllStringSubmatch(template, -1) {
		if name := match[1]; e.has(name) && !slices.Contains(seen, name) {
			fields = append(append(fields, name), e.references(e.Fields[name], append(seen, name))...)
		}
	}
	return fields
}

func (e Entry) upstreams(section, id string) (map[string]source, error) {
	sources := map[string]source{}
	switch section {
	case Images:
		tag := source{kind: registrySource, locator: "{name}", selector: "{version}"}
		sources["version"], sources["digest"] = tag, tag
	case Charts:
		if repository, registry := strings.CutPrefix(e.Fields["repository"], "oci://"); registry {
			sources["version"] = source{kind: registrySource, locator: repository + "/" + id, selector: "{version}"}
		} else {
			sources["version"] = source{kind: chartSource, locator: "{repository}", selector: id}
		}
	case Actions:
		tag := source{kind: gitSource, locator: "https://github.com/" + id, selector: "{version}"}
		sources["version"], sources["revision"] = tag, tag
	case Providers:
		sources["version"] = source{kind: providerSource, locator: "https://registry.opentofu.org/v1/providers/" + id + "/versions"}
	case Tools:
		sources["sha256"] = source{kind: fileSource, locator: "{url}"}
		if match := releaseAsset.FindStringSubmatch(e.Fields["url"]); match != nil && !placeholder.MatchString(e.Fields["version"]) {
			sources["version"] = source{kind: gitSource, locator: "https://github.com/" + match[1], selector: match[2]}
		}
	}
	for field, text := range e.Sources {
		declared, err := parseSource(text)
		if err != nil {
			return nil, err
		}
		sources[field] = declared
	}
	for _, field := range slices.Sorted(maps.Keys(sources)) {
		from := sources[field]
		if _, declared := e.Fields[field]; !declared {
			return nil, fmt.Errorf("source for undeclared %s", field)
		}
		if from.searches(field) && placeholder.MatchString(e.Fields[field]) {
			return nil, fmt.Errorf("source searches for %s, which is composed of other fields", field)
		}
		for _, match := range placeholder.FindAllStringSubmatch(from.locator+from.selector+from.member, -1) {
			if !e.has(match[1]) {
				return nil, fmt.Errorf("source for %s refers to undeclared %s", field, match[1])
			}
		}
		for _, name := range e.references(from.locator, nil) {
			if name == field {
				return nil, fmt.Errorf("source for %s locates itself", field)
			}
		}
		for _, name := range e.references(from.locator+from.selector, nil) {
			if other, sourced := sources[name]; sourced && name != field && !e.versioned(name, other) {
				return nil, fmt.Errorf("source for %s depends on %s, which is not a version", field, name)
			}
		}
	}
	return sources, nil
}

func (e Entry) with(fields map[string]string) Entry {
	e.Fields = maps.Clone(e.Fields)
	maps.Copy(e.Fields, fields)
	return e
}

func (e Entry) render(template, except string) (string, error) {
	var failure error
	rendered := placeholder.ReplaceAllStringFunc(template, func(match string) string {
		name := match[1 : len(match)-1]
		if name == except || !e.has(name) {
			return match
		}
		value, err := e.Value(name)
		if err != nil {
			failure = err
		}
		return value
	})
	return rendered, failure
}

func capture(template, field string, whole bool) *regexp.Regexp {
	parts := strings.Split(template, "{"+field+"}")
	for index, part := range parts {
		parts[index] = regexp.QuoteMeta(part)
	}
	pattern := parts[0] + "(" + hole + ")" + strings.Join(parts[1:], hole)
	if whole {
		pattern = "^" + pattern + "$"
	}
	return regexp.MustCompile(pattern)
}

func extract(pattern *regexp.Regexp, template, field string, texts ...string) []string {
	var values []string
	for _, text := range texts {
		for _, match := range pattern.FindAllStringSubmatch(text, -1) {
			if strings.ReplaceAll(template, "{"+field+"}", match[1]) == match[0] && !slices.Contains(values, match[1]) {
				values = append(values, match[1])
			}
		}
	}
	return values
}
