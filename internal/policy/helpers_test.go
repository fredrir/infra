package policy

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"github.com/fredrir/infra/internal/dependencies"
	"github.com/fredrir/infra/internal/kustomize"
	"go.yaml.in/yaml/v3"
	"sigs.k8s.io/kustomize/kyaml/filesys"
)

type object = map[string]any

const controller = "system:serviceaccount:arc-system:arc-controller"
const reconciler = "system:serviceaccount:flux-system:platform-reconciler"
const projectRunner = "system:serviceaccount:ci-example:runner"

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, e := os.Getwd()
	if e != nil {
		t.Fatal(e)
	}
	for {
		if _, e = os.Stat(filepath.Join(dir, "platform/components/policy/admission.yaml")); e == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("policy fixtures not found")
		}
		dir = parent
	}
}
func yamlObjects(t *testing.T, data []byte) []object {
	t.Helper()
	docs, e := decodeObjects(data)
	if e != nil {
		t.Fatal(e)
	}
	return docs
}
func decodeObjects(data []byte) ([]object, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var docs []object
	for {
		var doc object
		e := decoder.Decode(&doc)
		if e == io.EOF {
			return docs, nil
		}
		if e != nil {
			return nil, e
		}
		if doc != nil {
			docs = append(docs, doc)
		}
	}
}
func load(t *testing.T, path string) object {
	t.Helper()
	data, e := os.ReadFile(filepath.Join(repoRoot(t), path))
	if e != nil {
		t.Fatal(e)
	}
	docs := yamlObjects(t, data)
	if len(docs) != 1 {
		t.Fatalf("expected one document in %s", path)
	}
	return docs[0]
}
func pinnedImage(t *testing.T, id string) string {
	t.Helper()
	catalog, err := dependencies.Load(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	image, err := catalog.Image(id)
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func rendered(t *testing.T, path string) []object {
	t.Helper()
	return renderedWith(t, path, nil)
}
func renderedTree(t *testing.T, tree, path string) []object {
	t.Helper()
	return renderedFrom(t, tree, path, nil)
}
func renderedWith(t *testing.T, path string, overrides map[string][]byte) []object {
	t.Helper()
	return renderedFrom(t, "platform/components", path, overrides)
}

var renders sync.Map

func renderedFrom(t *testing.T, tree, path string, overrides map[string][]byte) []object {
	t.Helper()
	root := repoRoot(t)
	render := func() ([]byte, error) { return build(root, tree, path, overrides) }
	if overrides == nil {
		shared, _ := renders.LoadOrStore([2]string{tree, path}, sync.OnceValues(render))
		render = shared.(func() ([]byte, error))
	}
	data, e := render()
	if e != nil {
		t.Fatal(e)
	}
	return yamlObjects(t, data)
}

func build(root, tree, path string, overrides map[string][]byte) ([]byte, error) {
	memory := filesys.MakeFsInMemory()
	e := filepath.WalkDir(filepath.Join(root, tree), func(source string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, source)
		if err != nil {
			return err
		}
		target := "/" + filepath.ToSlash(relative)
		if d.IsDir() {
			return memory.MkdirAll(target)
		}
		data, ok := overrides[relative]
		if !ok {
			data, err = os.ReadFile(source)
		}
		if err != nil {
			return err
		}
		return memory.WriteFile(target, data)
	})
	if e != nil {
		return nil, e
	}
	return kustomize.BuildFileSystem(memory, "/"+filepath.ToSlash(path))
}
func at(v any, path ...any) any {
	for _, key := range path {
		switch key := key.(type) {
		case string:
			v = v.(map[string]any)[key]
		case int:
			v = v.([]any)[key]
		default:
			panic("invalid path")
		}
	}
	return v
}
func set(v any, value any, path ...any) {
	last := path[len(path)-1]
	target := at(v, path[:len(path)-1]...)
	switch key := last.(type) {
	case string:
		target.(map[string]any)[key] = value
	case int:
		target.([]any)[key] = value
	}
}
func clone(v any) any {
	switch v := v.(type) {
	case map[string]any:
		r := object{}
		for k, x := range v {
			r[k] = clone(x)
		}
		return r
	case []any:
		r := make([]any, len(v))
		for i, x := range v {
			r[i] = clone(x)
		}
		return r
	case int:
		return int64(v)
	default:
		return v
	}
}
func appendAt(v any, value any, path ...any) {
	items, _ := at(v, path...).([]any)
	set(v, append(items, value), path...)
}
func runner(t *testing.T, path string) object {
	t.Helper()
	p := clone(at(load(t, "platform/components/runners/"+path), "spec", "values", "template")).(object)
	if p["metadata"] == nil {
		p["metadata"] = object{}
	}
	set(p, "runner-1", "metadata", "name")
	return p
}
func rustRunner(t *testing.T, variant string) object {
	t.Helper()
	docs := rendered(t, "platform/components/runners/rust/"+variant)
	if len(docs) != 1 {
		t.Fatal("unexpected rust pool resources")
	}
	values := at(docs[0], "spec", "values").(object)
	p := clone(values["template"]).(object)
	p["metadata"] = object{"name": "rust-1", "labels": object{"actions.github.com/scale-set-name": values["runnerScaleSetName"]}}
	return p
}

type variable struct {
	name    string
	program cel.Program
}

type compiledPolicy struct {
	rules       []any
	variables   []variable
	validations []cel.Program
}

type evaluator struct{ policies map[string]compiledPolicy }

var evaluators sync.Map

func newEvaluator(t *testing.T) evaluator {
	t.Helper()
	root := repoRoot(t)
	compiled, _ := evaluators.LoadOrStore(root, sync.OnceValues(func() (evaluator, error) { return compileEvaluator(root) }))
	v, e := compiled.(func() (evaluator, error))()
	if e != nil {
		t.Fatal(e)
	}
	return v
}

func compileEvaluator(root string) (evaluator, error) {
	env, e := cel.NewEnv(cel.Variable("object", cel.DynType), cel.Variable("oldObject", cel.DynType), cel.Variable("request", cel.DynType), cel.Variable("variables", cel.DynType))
	if e != nil {
		return evaluator{}, e
	}
	var docs []object
	for _, path := range []string{"platform/components/policy/admission.yaml", "platform/components/policy/netpol-gate.yaml"} {
		data, e := os.ReadFile(filepath.Join(root, path))
		if e != nil {
			return evaluator{}, e
		}
		decoded, e := decodeObjects(data)
		if e != nil {
			return evaluator{}, e
		}
		docs = append(docs, decoded...)
	}
	compile := func(name string, expr string) (cel.Program, error) {
		if _, issues := env.Compile(expr); issues.Err() != nil {
			return nil, fmt.Errorf("compile %s: %w", name, issues.Err())
		}
		ast, issues := env.Parse(expr)
		if issues.Err() != nil {
			return nil, fmt.Errorf("compile %s: %w", name, issues.Err())
		}
		return env.Program(ast)
	}
	v := evaluator{policies: map[string]compiledPolicy{}}
	for _, doc := range docs {
		if doc["kind"] != "ValidatingAdmissionPolicy" {
			continue
		}
		name := at(doc, "metadata", "name").(string)
		policy := compiledPolicy{}
		policy.rules, _ = at(doc, "spec", "matchConstraints", "resourceRules").([]any)
		variables, _ := at(doc, "spec", "variables").([]any)
		for _, item := range variables {
			p, e := compile(name, at(item, "expression").(string))
			if e != nil {
				return evaluator{}, e
			}
			policy.variables = append(policy.variables, variable{name: at(item, "name").(string), program: p})
		}
		for _, item := range at(doc, "spec", "validations").([]any) {
			p, e := compile(name, at(item, "expression").(string))
			if e != nil {
				return evaluator{}, e
			}
			policy.validations = append(policy.validations, p)
		}
		v.policies[name] = policy
	}
	return v, nil
}
func (e evaluator) intercepts(name, resource, operation string) bool {
	for _, rule := range e.policies[name].rules {
		resources, _ := at(rule, "resources").([]any)
		operations, _ := at(rule, "operations").([]any)
		if slices.Contains(resources, any(resource)) && (slices.Contains(operations, any(operation)) || slices.Contains(operations, any("*"))) {
			return true
		}
	}
	return false
}
func (e evaluator) admitted(names []string, obj object, namespace, user, operation string, old any) bool {
	for _, name := range names {
		policy := e.policies[name]
		if len(policy.validations) == 0 {
			panic(fmt.Sprintf("missing policy %s", name))
		}
		activation := map[string]any{"object": clone(obj), "oldObject": clone(old), "request": object{"namespace": namespace, "operation": operation, "userInfo": object{"username": user}}}
		variables := map[string]any{}
		activation["variables"] = variables
		for _, v := range policy.variables {
			value, _, err := v.program.Eval(activation)
			if err != nil {
				return false
			}
			variables[v.name] = value
		}
		for _, p := range policy.validations {
			value, _, err := p.Eval(activation)
			if err != nil || value != types.True {
				return false
			}
		}
	}
	return true
}
func (e evaluator) runner(p object, namespace, user string) bool {
	return e.admitted([]string{"ci-sandbox", "ci-job-credentials", "workload-isolation"}, p, namespace, user, "CREATE", nil)
}
func (e evaluator) project(policy string, p object) bool {
	return e.admitted([]string{policy}, p, "portfolio", projectRunner, "CREATE", nil)
}
