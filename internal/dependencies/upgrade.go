package dependencies

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"
)

const upgradeConcurrency = 8

type UpgradeOptions struct {
	Options
	Client *http.Client
	Only   []string
	Major  bool
	DryRun bool
}

type Change struct {
	Dependency string
	From       string
	To         string
	Available  string
	Reason     string
}

func (c Change) String() string {
	switch {
	case c.Available != "":
		return fmt.Sprintf("%s %s held, %s available: %s", c.Dependency, c.From, c.Available, c.Reason)
	case c.From != c.To:
		return fmt.Sprintf("%s %s -> %s", c.Dependency, c.From, c.To)
	}
	return fmt.Sprintf("%s %s refreshed", c.Dependency, c.From)
}

func Upgrade(ctx context.Context, root string, options UpgradeOptions) ([]Change, error) {
	data, err := os.ReadFile(filepath.Join(root, File))
	if err != nil {
		return nil, err
	}
	catalog, err := Parse(data)
	if err != nil {
		return nil, err
	}
	directory, err := os.MkdirTemp("", "infra-upgrade-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory)
	from := &upstream{client: options.Client, directory: directory, calls: map[string]*call{}}

	type target struct {
		section, id string
		forced      bool
		fields      map[string]string
		changes     []Change
		err         error
	}
	var targets []*target
	unknown := slices.Clone(options.Only)
	for _, section := range sections {
		for _, id := range slices.Sorted(maps.Keys(catalog[section])) {
			name := section + "." + id
			forced := slices.Contains(options.Only, name)
			if len(options.Only) > 0 && !forced && !slices.Contains(options.Only, section) {
				continue
			}
			targets = append(targets, &target{section: section, id: id, forced: forced})
			unknown = slices.DeleteFunc(unknown, func(selected string) bool { return selected == name || selected == section })
		}
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("%s has no %s", File, strings.Join(unknown, ", "))
	}
	var group errgroup.Group
	group.SetLimit(upgradeConcurrency)
	for _, target := range targets {
		group.Go(func() error {
			target.fields, target.changes, target.err = from.upgrade(ctx, root, target.section, target.id, catalog[target.section][target.id], target.forced, options.Major)
			return nil
		})
	}
	group.Wait()

	values := map[[3]string]string{}
	var changes []Change
	var problems []error
	for _, target := range targets {
		if target.err != nil {
			problems = append(problems, fmt.Errorf("%s.%s: %w", target.section, target.id, target.err))
			continue
		}
		changes = append(changes, target.changes...)
		for field, value := range target.fields {
			values[[3]string{target.section, target.id, field}] = value
		}
	}
	if len(values) == 0 {
		return changes, errors.Join(problems...)
	}
	updated, err := rewrite(data, values)
	if err != nil {
		return nil, errors.Join(append(problems, err)...)
	}
	files, _, stale, err := plan(root, updated)
	if err != nil {
		return nil, errors.Join(append(problems, fmt.Errorf("the upgraded %s is rejected: %w", File, err))...)
	}
	if !options.DryRun {
		if _, err := files.commit(ctx, stale, options.Options); err != nil {
			problems = append(problems, err)
		}
	}
	return changes, errors.Join(problems...)
}

func (u *upstream) upgrade(ctx context.Context, root, section, id string, entry Entry, forced, major bool) (map[string]string, []Change, error) {
	sources, err := entry.upstreams(section, id)
	if err != nil {
		return nil, nil, err
	}
	resolve := func(e Entry, field string) (source, error) {
		from := sources[field]
		except := ""
		if from.searches(field) {
			except = field
		}
		locator, err := e.render(from.locator, "")
		selector, selectorErr := e.render(from.selector, except)
		return source{from.kind, locator, selector}, errors.Join(err, selectorErr)
	}
	change := Change{Dependency: section + "." + id}
	change.From, _ = entry.Value("version")
	next := entry.with(nil)
	var held []Change
	moved := false
	fields := slices.Sorted(maps.Keys(sources))
	for _, field := range fields {
		if !entry.versioned(field, sources[field]) {
			continue
		}
		from, err := resolve(next, field)
		if err != nil {
			return nil, nil, err
		}
		candidates, err := u.candidates(ctx, from, field)
		if err != nil {
			return nil, nil, err
		}
		newest := latest(candidates, entry.Fields[field], entry.Allow, major)
		if newest == entry.Fields[field] {
			continue
		}
		proposed := next.with(map[string]string{field: newest})
		reason := entry.Hold
		if forced || reason == "" {
			reason = proposed.unmet(root)
		}
		if reason != "" {
			held = append(held, Change{Dependency: change.Dependency, From: change.From, Available: newest, Reason: reason})
			continue
		}
		next, moved = proposed, true
	}
	for _, field := range fields {
		if entry.versioned(field, sources[field]) {
			continue
		}
		from, err := resolve(next, field)
		if err != nil {
			return nil, nil, err
		}
		var value string
		if !from.searches(field) {
			value, err = u.lookup(ctx, from, moved)
		} else if moved {
			var candidates []string
			candidates, err = u.candidates(ctx, from, field)
			candidates = slices.DeleteFunc(candidates, func(candidate string) bool { return encoding(candidate) != encoding(entry.Fields[field]) })
			if err == nil && len(candidates) != 1 {
				err = fmt.Errorf("%s names %d values for %s", from.locator, len(candidates), field)
			}
			value = strings.Join(candidates, "")
		}
		if err != nil {
			return nil, nil, err
		}
		if value != "" {
			next.Fields[field] = value
		}
	}
	changed := map[string]string{}
	for _, field := range slices.Sorted(maps.Keys(entry.Fields)) {
		if _, sourced := sources[field]; moved && !sourced && opaque(entry.Fields[field]) {
			return nil, nil, fmt.Errorf("no source for %s", field)
		}
		if next.Fields[field] != entry.Fields[field] {
			changed[field] = next.Fields[field]
		}
	}
	if len(changed) == 0 {
		return nil, held, nil
	}
	change.To, _ = next.Value("version")
	return changed, append([]Change{change}, held...), nil
}

func latest(candidates []string, current, allow string, major bool) string {
	allowed := regexp.MustCompile("^(?:" + allow + ")$")
	leading := digits.FindString(current)
	newest := current
	for _, candidate := range candidates {
		switch {
		case shape(candidate) != shape(current), allow != "" && !allowed.MatchString(candidate):
		case !major && len(leading) < 4 && order(digits.FindString(candidate), leading) != 0:
		case order(candidate, newest) > 0:
			newest = candidate
		}
	}
	return newest
}

func order(left, right string) int {
	a, b := digits.FindAllString(left, -1), digits.FindAllString(right, -1)
	for index := range min(len(a), len(b)) {
		x, y := strings.TrimLeft(a[index], "0"), strings.TrimLeft(b[index], "0")
		if difference := cmp.Or(cmp.Compare(len(x), len(y)), cmp.Compare(x, y)); difference != 0 {
			return difference
		}
	}
	return cmp.Compare(len(a), len(b))
}

func (e Entry) unmet(root string) string {
	for _, path := range slices.Sorted(maps.Keys(e.Expects)) {
		content, _ := os.ReadFile(filepath.Join(root, path))
		for _, template := range e.Expects[path] {
			if expected, err := e.pin(template); err != nil || !bytes.Contains(content, []byte(expected.rendered)) {
				return fmt.Sprintf("%s has no %q", path, cmp.Or(expected.rendered, template))
			}
		}
	}
	return ""
}

func rewrite(data []byte, values map[[3]string]string) ([]byte, error) {
	type edit struct {
		start, end int
		text       []byte
	}
	var edits []edit
	decoder := json.NewDecoder(bytes.NewReader(data))
	var walk func(path []string) error
	walk = func(path []string) error {
		start := int(decoder.InputOffset())
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		switch token := token.(type) {
		case json.Delim:
			for decoder.More() {
				member := ""
				if token == '{' {
					key, err := decoder.Token()
					if err != nil {
						return err
					}
					member, _ = key.(string)
				}
				if err := walk(append(path, member)); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		case string:
			if len(path) != 3 {
				return nil
			}
			if value, selected := values[[3]string(path)]; selected {
				end := int(decoder.InputOffset())
				text, _ := json.Marshal(value)
				edits = append(edits, edit{start + bytes.IndexByte(data[start:end], '"'), end, text})
			}
		}
		return nil
	}
	if err := walk(nil); err != nil {
		return nil, fmt.Errorf("%s: %w", File, err)
	}
	if len(edits) != len(values) {
		return nil, fmt.Errorf("%s: found %d of %d values", File, len(edits), len(values))
	}
	for _, edit := range slices.Backward(edits) {
		data = slices.Concat(data[:edit.start], edit.text, data[edit.end:])
	}
	return data, nil
}
