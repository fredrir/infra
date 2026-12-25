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
	Only   []string
	Major  bool
	DryRun bool
}

type Change struct {
	Dependency string
	From       string
	To         string
}

func (c Change) String() string {
	if c.From != c.To {
		return fmt.Sprintf("%s %s -> %s", c.Dependency, c.From, c.To)
	}
	return fmt.Sprintf("%s %s refreshed", c.Dependency, c.From)
}

type target struct {
	section, id string
	fields      map[string]string
	change      *Change
	err         error
}

// lookUp asks upstream about every target at once and returns the catalog
// with the answers written in, or nil when nothing moved.
func lookUp(client *http.Client, data []byte, targets []*target, visit func(*upstream, *target)) ([]byte, []Change, error) {
	directory, err := os.MkdirTemp("", "infra-upgrade-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(directory)
	from := &upstream{client: client, directory: directory, calls: map[string]*call{}}
	var group errgroup.Group
	group.SetLimit(upgradeConcurrency)
	for _, target := range targets {
		group.Go(func() error {
			visit(from, target)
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
		if target.change != nil {
			changes = append(changes, *target.change)
		}
		for field, value := range target.fields {
			values[[3]string{target.section, target.id, field}] = value
		}
	}
	if len(values) == 0 {
		return nil, changes, errors.Join(problems...)
	}
	updated, err := rewrite(data, values)
	return updated, changes, errors.Join(append(problems, err)...)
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
	var targets []*target
	unknown := slices.Clone(options.Only)
	for _, section := range sections {
		for _, id := range slices.Sorted(maps.Keys(catalog[section])) {
			name := section + "." + id
			if len(options.Only) > 0 && !slices.Contains(options.Only, name) && !slices.Contains(options.Only, section) {
				continue
			}
			targets = append(targets, &target{section: section, id: id})
			unknown = slices.DeleteFunc(unknown, func(selected string) bool { return selected == name || selected == section })
		}
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("%s has no %s", File, strings.Join(unknown, ", "))
	}
	updated, changes, failure := lookUp(options.Client, data, targets, func(from *upstream, target *target) {
		target.fields, target.change, target.err = from.upgrade(ctx, target.section, target.id, catalog[target.section][target.id], false, options.Major)
	})
	if updated == nil {
		return changes, failure
	}
	files, _, todo, err := plan(root, updated)
	if err != nil {
		return nil, errors.Join(failure, fmt.Errorf("the upgraded %s is rejected: %w", File, err))
	}
	if !options.DryRun {
		if _, err := files.commit(ctx, todo, options.Options); err != nil {
			failure = errors.Join(failure, err)
		}
	}
	return changes, failure
}

// resolve looks up the checksums, digests and revisions of the entries that
// were edited since an earlier catalog, so that a version typed by hand
// brings the values that depend on it along. It returns nil when nothing
// was edited.
func resolve(ctx context.Context, root string, options Options) ([]byte, error) {
	if options.Previous == nil || options.Client == nil {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(root, File))
	if err != nil {
		return nil, err
	}
	catalog, err := Parse(data)
	if err != nil {
		return nil, err
	}
	var before map[string]map[string]map[string]json.RawMessage
	if err := json.Unmarshal(options.Previous, &before); err != nil {
		return nil, fmt.Errorf("the earlier %s: %w", File, err)
	}
	var targets []*target
	for _, section := range sections {
		for _, id := range slices.Sorted(maps.Keys(catalog[section])) {
			earlier, known := before[section][id]
			edited := !known
			for name, value := range catalog[section][id].Fields {
				var was string
				json.Unmarshal(earlier[name], &was)
				edited = edited || !opaque(value) && value != was
			}
			if edited {
				targets = append(targets, &target{section: section, id: id})
			}
		}
	}
	updated, changes, err := lookUp(options.Client, data, targets, func(from *upstream, target *target) {
		target.fields, target.change, target.err = from.upgrade(ctx, target.section, target.id, catalog[target.section][target.id], true, false)
	})
	if options.Resolved != nil {
		for _, change := range changes {
			options.Resolved(change)
		}
	}
	return updated, err
}

// upgrade returns the fields of an entry that upstream answers differently.
// A pinned entry keeps its version and has only the values that follow from
// it looked up.
func (u *upstream) upgrade(ctx context.Context, section, id string, entry Entry, pinned, major bool) (map[string]string, *Change, error) {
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
		member, memberErr := e.render(from.member, "")
		return source{from.kind, locator, selector, member}, errors.Join(err, selectorErr, memberErr)
	}
	change := Change{Dependency: section + "." + id}
	change.From, _ = entry.Value("version")
	next := entry.with(nil)
	moved := pinned
	fields := slices.Sorted(maps.Keys(sources))
	for _, field := range fields {
		if pinned || !entry.versioned(field, sources[field]) {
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
		if newest := latest(candidates, entry.Fields[field], entry.Allow, major); newest != entry.Fields[field] {
			next, moved = next.with(map[string]string{field: newest}), true
		}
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
		if _, sourced := sources[field]; moved && !pinned && !sourced && opaque(entry.Fields[field]) {
			return nil, nil, fmt.Errorf("no source for %s", field)
		}
		if next.Fields[field] != entry.Fields[field] {
			changed[field] = next.Fields[field]
		}
	}
	if len(changed) == 0 {
		return nil, nil, nil
	}
	change.To, _ = next.Value("version")
	return changed, &change, nil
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
