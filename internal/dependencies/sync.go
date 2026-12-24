package dependencies

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type Options struct {
	LockProviders func(ctx context.Context, directory string) error
}

type tree struct {
	root    string
	current map[string][]byte
	disk    map[string][]byte
}

func (t *tree) read(path string) ([]byte, error) {
	if data, ok := t.current[path]; ok {
		return data, nil
	}
	data, err := os.ReadFile(filepath.Join(t.root, path))
	if err != nil {
		return nil, err
	}
	t.current[path], t.disk[path] = data, data
	return data, nil
}

func (t *tree) write(path string, data []byte) {
	if _, ok := t.disk[path]; !ok {
		t.disk[path], _ = os.ReadFile(filepath.Join(t.root, path))
	}
	t.current[path] = data
}

func (t *tree) changed() []string {
	var paths []string
	for path, data := range t.current {
		if !bytes.Equal(data, t.disk[path]) {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return paths
}

func (t *tree) files(roots []string, keep func(string) bool) ([]string, error) {
	var paths []string
	for _, base := range roots {
		err := filepath.WalkDir(filepath.Join(t.root, base), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			relative, err := filepath.Rel(t.root, path)
			if err != nil {
				return err
			}
			relative = filepath.ToSlash(relative)
			if entry.IsDir() {
				if strings.HasPrefix(entry.Name(), ".") && relative != base || entry.Name() == "testdata" || entry.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.Type().IsRegular() && keep(relative) {
				paths = append(paths, relative)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

func plan(root string, proposed []byte) (*tree, Catalog, []string, error) {
	files := &tree{root: root, current: map[string][]byte{}, disk: map[string][]byte{}}
	if proposed != nil {
		files.write(File, proposed)
	}
	data, err := files.read(File)
	if err != nil {
		return nil, nil, nil, err
	}
	catalog, err := Parse(data)
	if err != nil {
		return nil, nil, nil, err
	}
	covered, problems := applyPins(files, catalog)
	for _, section := range sections {
		for _, id := range slices.Sorted(maps.Keys(catalog[section])) {
			if !catalog[section][id].tracked(section, id) {
				problems = append(problems, fmt.Errorf("%s.%s names neither a source for its version nor a hold", section, id))
			}
		}
	}
	for _, kind := range []reference{images(covered), actions, charts, providers} {
		problems = append(problems, kind.apply(files, catalog)...)
	}
	stale, lockProblems := staleLocks(files, catalog)
	problems = append(problems, lockProblems...)
	if err := writeTools(files, catalog); err != nil {
		problems = append(problems, err)
	}
	return files, catalog, stale, errors.Join(problems...)
}

func applyPins(files *tree, catalog Catalog) (map[string][]string, []error) {
	covered := map[string][]string{}
	var problems []error
	for _, section := range sections {
		for _, id := range slices.Sorted(maps.Keys(catalog[section])) {
			entry := catalog[section][id]
			for _, path := range slices.Sorted(maps.Keys(entry.Pins)) {
				content, err := files.read(path)
				if err != nil {
					problems = append(problems, fmt.Errorf("%s.%s: %w", section, id, err))
					continue
				}
				for _, template := range entry.Pins[path] {
					pinned, err := entry.pin(template)
					if err != nil {
						problems = append(problems, fmt.Errorf("%s.%s: %s: %w", section, id, path, err))
						continue
					}
					updated, matches := pinned.apply(content)
					if matches == 0 {
						problems = append(problems, fmt.Errorf("%s.%s: %s has no %q", section, id, path, template))
						continue
					}
					content = updated
					covered[path] = append(covered[path], pinned.rendered)
				}
				files.write(path, content)
			}
			for _, path := range slices.Sorted(maps.Keys(entry.Expects)) {
				content, err := files.read(path)
				if err != nil {
					problems = append(problems, fmt.Errorf("%s.%s: %w", section, id, err))
					continue
				}
				for _, template := range entry.Expects[path] {
					expected, err := entry.pin(template)
					if err != nil {
						problems = append(problems, fmt.Errorf("%s.%s: %s: %w", section, id, path, err))
					} else if !bytes.Contains(content, []byte(expected.rendered)) {
						problems = append(problems, fmt.Errorf("%s.%s: %s has no %q", section, id, path, expected.rendered))
					}
				}
			}
		}
	}
	return covered, problems
}

func Sync(ctx context.Context, root string, options Options) ([]string, error) {
	files, _, stale, err := plan(root, nil)
	if err != nil {
		return nil, err
	}
	return files.commit(ctx, stale, options)
}

func (t *tree) commit(ctx context.Context, stale []string, options Options) ([]string, error) {
	changed := t.changed()
	for _, path := range changed {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(t.root, path)), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(t.root, path), t.current[path], 0o644); err != nil {
			return nil, err
		}
	}
	for _, directory := range stale {
		if options.LockProviders == nil {
			return nil, fmt.Errorf("%s/.terraform.lock.hcl is stale", directory)
		}
		if err := options.LockProviders(ctx, filepath.Join(t.root, directory)); err != nil {
			return nil, fmt.Errorf("lock providers in %s: %w", directory, err)
		}
		changed = append(changed, directory+"/.terraform.lock.hcl")
	}
	return changed, nil
}

func Check(root string) error {
	files, _, stale, err := plan(root, nil)
	if err != nil {
		return err
	}
	var problems []error
	for _, path := range files.changed() {
		problems = append(problems, fmt.Errorf("%s differs from %s", path, File))
	}
	for _, directory := range stale {
		problems = append(problems, fmt.Errorf("%s/.terraform.lock.hcl differs from %s", directory, File))
	}
	return errors.Join(problems...)
}
