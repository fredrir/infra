package dependencies

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Options carries what synchronization cannot do by rewriting text. A lock,
// requirement or export whose function is nil is reported as stale instead.
type Options struct {
	// LockProviders rewrites the provider lock of an OpenTofu directory.
	LockProviders func(ctx context.Context, directory string) error
	// RequireModule moves a requirement of the Go module in a directory.
	RequireModule func(ctx context.Context, directory, module, version string) error
	// ExportFlux returns the manifests of Flux components at a version.
	ExportFlux func(ctx context.Context, version string, components []string) ([]byte, error)
	// Generate runs after everything else is written and returns the
	// repository paths it changed.
	Generate func(ctx context.Context, root string) ([]string, error)
	// Previous is an earlier dependencies.json. Entries edited since then
	// have their checksums, digests and revisions looked up through Client.
	Previous []byte
	Client   *http.Client
	Resolved func(Change)
}

// pending lists what follows from the catalog but is produced by a tool.
type pending struct {
	locks   []string
	modules []requirement
	exports []export
}

func (p pending) paths() []string {
	var paths []string
	for _, directory := range p.locks {
		paths = append(paths, directory+"/.terraform.lock.hcl")
	}
	for _, module := range p.modules {
		paths = append(paths, module.path)
	}
	for _, export := range p.exports {
		paths = append(paths, export.path)
	}
	return paths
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

func plan(root string, proposed []byte) (*tree, Catalog, pending, error) {
	files := &tree{root: root, current: map[string][]byte{}, disk: map[string][]byte{}}
	if proposed != nil {
		files.write(File, proposed)
	}
	data, err := files.read(File)
	if err != nil {
		return nil, nil, pending{}, err
	}
	catalog, err := Parse(data)
	if err != nil {
		return nil, nil, pending{}, err
	}
	covered, problems := applyPins(files, catalog)
	for _, kind := range []reference{images(covered), actions, charts, providers} {
		problems = append(problems, kind.apply(files, catalog)...)
	}
	var todo pending
	var found []error
	todo.locks, found = staleLocks(files, catalog)
	problems = append(problems, found...)
	todo.modules, found = staleModules(files, catalog)
	problems = append(problems, found...)
	todo.exports, found = staleExports(files, catalog)
	problems = append(problems, found...)
	if err := writeTools(files, catalog); err != nil {
		problems = append(problems, err)
	}
	return files, catalog, todo, errors.Join(problems...)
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
		}
	}
	return covered, problems
}

func Sync(ctx context.Context, root string, options Options) ([]string, error) {
	resolved, err := resolve(ctx, root, options)
	if err != nil {
		return nil, err
	}
	files, _, todo, err := plan(root, resolved)
	if err != nil {
		return nil, err
	}
	return files.commit(ctx, todo, options)
}

func (t *tree) commit(ctx context.Context, todo pending, options Options) ([]string, error) {
	changed := t.changed()
	for _, path := range changed {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(t.root, path)), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(t.root, path), t.current[path], 0o644); err != nil {
			return nil, err
		}
	}
	for _, directory := range todo.locks {
		if options.LockProviders == nil {
			return nil, fmt.Errorf("%s/.terraform.lock.hcl is stale", directory)
		}
		if err := options.LockProviders(ctx, filepath.Join(t.root, directory)); err != nil {
			return nil, fmt.Errorf("lock providers in %s: %w", directory, err)
		}
		changed = append(changed, directory+"/.terraform.lock.hcl")
	}
	for _, module := range todo.modules {
		if options.RequireModule == nil {
			return nil, fmt.Errorf("%s is stale", module.path)
		}
		if err := options.RequireModule(ctx, filepath.Dir(filepath.Join(t.root, module.path)), module.module, module.version); err != nil {
			return nil, fmt.Errorf("require %s %s in %s: %w", module.module, module.version, module.path, err)
		}
		changed = append(changed, module.path)
		if sums := strings.TrimSuffix(module.path, ".mod") + ".sum"; t.exists(sums) {
			changed = append(changed, sums)
		}
	}
	for _, export := range todo.exports {
		if options.ExportFlux == nil {
			return nil, fmt.Errorf("%s is stale", export.path)
		}
		manifests, err := options.ExportFlux(ctx, export.version, export.components)
		if err != nil {
			return nil, fmt.Errorf("export Flux %s into %s: %w", export.version, export.path, err)
		}
		if err := os.WriteFile(filepath.Join(t.root, export.path), manifests, 0o644); err != nil {
			return nil, err
		}
		changed = append(changed, export.path)
	}
	if options.Generate != nil {
		generated, err := options.Generate(ctx, t.root)
		if err != nil {
			return nil, err
		}
		changed = append(changed, generated...)
	}
	var paths []string
	for _, path := range changed {
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

func (t *tree) exists(path string) bool {
	_, err := os.Stat(filepath.Join(t.root, path))
	return err == nil
}

func Check(root string) error {
	files, _, todo, err := plan(root, nil)
	if err != nil {
		return err
	}
	var problems []error
	for _, path := range slices.Concat(files.changed(), todo.paths()) {
		problems = append(problems, fmt.Errorf("%s differs from %s", path, File))
	}
	return errors.Join(problems...)
}
