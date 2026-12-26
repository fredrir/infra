package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fredrir/infra/internal/process"
)

func readyResource(t *testing.T, kind, namespace, name string) resource {
	t.Helper()
	return artifactFixture(t, fmt.Sprintf(`{"kind":%q,"metadata":{"name":%q,"namespace":%q,"generation":1},"status":{"observedGeneration":1,"conditions":[{"type":"Ready","status":"True","observedGeneration":1}]}}`, kind, name, namespace))
}

func declaredRoot(t *testing.T) *kubernetesState {
	root := readyResource(t, "Kustomization", "flux-system", "flux-system")
	root.Spec.SourceRef.Kind, root.Spec.SourceRef.Name = "GitRepository", "flux-system"
	return &kubernetesState{owners: map[string]resource{"flux-system": root}, generator: readyGenerator(t), workloads: map[string][]resource{"flux-system": nil}}
}

func readyGenerator(t *testing.T) resource {
	return artifactFixture(t, `{"kind":"ArtifactGenerator","metadata":{"name":"platform-artifacts","namespace":"flux-system","uid":"generator-id","generation":1},"status":{"observedGeneration":1,"conditions":[{"type":"Ready","status":"True","observedGeneration":1}],"inventory":[]}}`)
}

func deployedArtifacts(t *testing.T, revision, args string) (process.Result, bool) {
	var value any
	switch {
	case strings.HasPrefix(args, "get gitrepositories.source.toolkit.fluxcd.io flux-system "):
		source := readyResource(t, "GitRepository", "flux-system", "flux-system")
		source.Spec.Ref.Branch, source.Status.Artifact.Revision = "production", "production@sha1:"+revision
		value = source
	case strings.HasPrefix(args, "get artifactgenerators.source.extensions.fluxcd.io platform-artifacts "):
		value = readyGenerator(t)
	case strings.HasPrefix(args, "get externalartifacts.source.toolkit.fluxcd.io "):
		value = items()
	default:
		return process.Result{}, false
	}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return process.Result{Stdout: data}, true
}

func notReady(item *resource) {
	item.Status.Conditions[0].Status = "False"
}

func failedChecks(item *resource) {
	notReady(item)
	item.Status.Conditions[0].Reason, item.Status.Conditions[0].Message = "HealthCheckFailed", "Deployment/llm/codex failed"
}

type kubernetesFake map[string]any

func (f kubernetesFake) handles(command string) bool {
	for prefix := range f {
		if strings.HasPrefix(command, prefix) {
			return true
		}
	}
	return false
}

func (f kubernetesFake) execute(t *testing.T, options process.Options) (process.Result, error) {
	t.Helper()
	command := strings.Join(options.Args, " ")
	for prefix, value := range f {
		if strings.HasPrefix(command, prefix) {
			if err, ok := value.(error); ok {
				return process.Result{ExitCode: 1}, err
			}
			data, err := json.Marshal(value)
			return process.Result{Stdout: data}, err
		}
	}
	t.Errorf("unexpected kubectl %s", command)
	return process.Result{ExitCode: 1}, errors.New("unexpected command")
}

func items(resources ...resource) any { return struct{ Items []resource }{resources} }

func TestKustomizationWaitRequiresTheAppliedRequestedRevision(t *testing.T) {
	t.Parallel()
	revision := strings.Repeat("a", 40)
	root := func(t *testing.T) resource {
		item := readyResource(t, "Kustomization", "flux-system", "flux-system")
		item.Spec.SourceRef.Kind, item.Spec.SourceRef.Name = "GitRepository", "flux-system"
		item.Status.LastAppliedRevision, item.Status.LastHandledReconcileAt = "production@sha1:"+revision, "token"
		return item
	}
	for _, test := range []struct {
		name    string
		mutate  func(*resource)
		want    string
		stalled bool
	}{
		{name: "applied"},
		{name: "suspended root", mutate: func(item *resource) { item.Spec.Suspend = true }, want: "Kustomization flux-system/flux-system is suspended"},
		{name: "missing root", mutate: func(item *resource) { item.Metadata.Name = "platform-cache" }, want: "active Flux root not found"},
		{name: "unapplied revision", mutate: func(item *resource) { item.Status.LastAppliedRevision = "production@sha1:old" }, want: "Kustomization flux-system/flux-system has not applied " + revision},
		{name: "unhandled request", mutate: func(item *resource) { item.Status.LastHandledReconcileAt = "earlier" }, want: "flux-system has not reconciled its requested configuration"},
		{name: "unready", mutate: func(item *resource) { notReady(item) }, want: "flux-system/flux-system is not ready"},
		{name: "failed", mutate: func(item *resource) { failedChecks(item) }, want: "flux-system/flux-system: Deployment/llm/codex failed", stalled: true},
		{name: "failure of an earlier attempt", mutate: func(item *resource) {
			failedChecks(item)
			item.Status.LastHandledReconcileAt = "earlier"
		}, want: "flux-system has not reconciled its requested configuration"},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := root(t)
			if test.mutate != nil {
				test.mutate(&item)
			}
			fake := kubernetesFake{"get kustomizations.kustomize.toolkit.fluxcd.io --all-namespaces": items(item)}
			commands := Commands{Runner: process.Runner{Execute: func(_ context.Context, options process.Options) (process.Result, error) {
				return fake.execute(t, options)
			}}}
			err := commands.verifyKubernetes(context.Background(), revision, "token")
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("Kustomization wait returned %v, want %q", err, test.want)
			}
			if got := errors.As(err, new(stalled)); got != test.stalled {
				t.Fatalf("stalled = %v for %v", got, err)
			}
		})
	}
}

func TestHelmReleaseMismatchesAreDifferences(t *testing.T) {
	t.Parallel()
	monitoring := func(t *testing.T) resource {
		item := readyResource(t, "HelmRelease", "observability", "monitoring")
		item.Spec.Values.Grafana.INI.Server.RootURL = "https://logs.fredrir.com"
		return item
	}
	for _, test := range []struct {
		name        string
		mutate      func(releases *[]resource)
		differences []Difference
		errors      []string
	}{
		{name: "matching"},
		{name: "Grafana root_url", mutate: func(releases *[]resource) {
			(*releases)[0].Spec.Values.Grafana.INI.Server.RootURL = "https://grafana.fredrir.com"
		}, differences: []Difference{{System: "kubernetes", Item: `HelmRelease observability/monitoring serves Grafana at "https://grafana.fredrir.com", want "https://logs.fredrir.com"`}}},
		{name: "suspended Grafana", mutate: func(releases *[]resource) { (*releases)[0].Spec.Suspend = true }, errors: []string{"HelmRelease observability/monitoring is suspended"}},
		{name: "missing Grafana", mutate: func(releases *[]resource) {
			*releases = []resource{readyResource(t, "HelmRelease", "cache", "valkey")}
		}, differences: []Difference{{System: "kubernetes", Item: "HelmRelease observability/monitoring is missing"}}},
		{name: "unready release", mutate: func(releases *[]resource) {
			release := readyResource(t, "HelmRelease", "cache", "valkey")
			notReady(&release)
			*releases = append(*releases, release)
		}, errors: []string{"cache/valkey is not ready"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			releases := []resource{monitoring(t)}
			if test.mutate != nil {
				test.mutate(&releases)
			}
			fake := kubernetesFake{"get helmreleases.helm.toolkit.fluxcd.io": items(releases...)}
			commands := Commands{Runner: process.Runner{Execute: func(_ context.Context, options process.Options) (process.Result, error) {
				return fake.execute(t, options)
			}}}
			outcome := VerificationOutcome("", ScopeCloud, commands.verifyHelm(context.Background(), "", "logs.fredrir.com"))
			if !reflect.DeepEqual(outcome.Differences, append([]Difference{}, test.differences...)) || !reflect.DeepEqual(outcome.Errors, append([]string{}, test.errors...)) {
				t.Fatalf("release verification reported %+v, want differences %+v and errors %q", outcome, test.differences, test.errors)
			}
		})
	}
}

func TestDeploymentVerificationClassifiesMismatches(t *testing.T) {
	t.Parallel()
	revision := strings.Repeat("a", 40)
	digest := "sha256:" + strings.Repeat("b", 64)
	generator := artifactFixture(t, fmt.Sprintf(`{"kind":"ArtifactGenerator","metadata":{"name":"platform-artifacts","namespace":"flux-system","uid":"generator-id","generation":1},"spec":{"sources":[{"alias":"repo","kind":"GitRepository","name":"flux-system"}],"artifacts":[{"name":"project-y","originRevision":"@repo","copy":[{"from":"@repo/platform/projects/y/**","to":"@artifact/platform/projects/y/"}]}]},"status":{"conditions":[{"type":"Ready","status":"True","observedGeneration":1}],"inventory":[{"name":"project-y","namespace":"flux-system","digest":%q}]}}`, digest))
	externalArtifact := func(origin string) resource {
		return artifactFixture(t, fmt.Sprintf(`{"kind":"ExternalArtifact","metadata":{"name":"project-y","namespace":"flux-system","generation":1,"labels":{"source.extensions.fluxcd.io/generator":"generator-id"}},"spec":{"sourceRef":{"kind":"ArtifactGenerator","name":"platform-artifacts","namespace":"flux-system"}},"status":{"conditions":[{"type":"Ready","status":"True","observedGeneration":1}],"artifact":{"digest":%q,"revision":%q,"metadata":{"org.opencontainers.image.revision":%q}}}}`, digest, "latest@"+digest, "production@sha1:"+origin))
	}
	artifact := externalArtifact(revision)
	source := readyResource(t, "GitRepository", "flux-system", "flux-system")
	source.Spec.Ref.Branch, source.Status.Artifact.Revision = "production", "production@sha1:"+revision
	declared := map[string]resource{}
	for name, sourceRef := range map[string]string{"flux-system": "GitRepository", "project-y": "ExternalArtifact"} {
		owner := readyResource(t, "Kustomization", "flux-system", name)
		owner.Spec.Path = "./" + name
		owner.Spec.SourceRef.Kind, owner.Spec.SourceRef.Name = sourceRef, map[string]string{"GitRepository": "flux-system", "ExternalArtifact": "project-y"}[sourceRef]
		owner.Status.LastAppliedRevision = map[string]string{"GitRepository": "production@sha1:" + revision, "ExternalArtifact": "latest@" + digest}[sourceRef]
		owner.Status.Inventory = json.RawMessage(`{"entries":[{"id":"y_api_apps_Deployment"}]}`)
		declared[name] = owner
	}
	expected := artifactFixture(t, `{"kind":"Deployment","metadata":{"name":"api","namespace":"y"},"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"api","image":"example@sha256:desired"}]}}}}`)
	deployment := artifactFixture(t, `{"kind":"Deployment","metadata":{"name":"api","namespace":"y","generation":2,"labels":{"kustomize.toolkit.fluxcd.io/name":"project-y","kustomize.toolkit.fluxcd.io/namespace":"flux-system"}},"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"api","image":"example@sha256:desired"}]}}},"status":{"observedGeneration":2,"replicas":1,"updatedReplicas":1,"availableReplicas":1}}`)
	monitoring := readyResource(t, "HelmRelease", "observability", "monitoring")
	monitoring.Spec.Values.Grafana.INI.Server.RootURL = "https://logs.fredrir.com"
	type state struct {
		source, generator, artifact, deployment, monitoring resource
		owners                                              map[string]resource
	}
	image := Difference{System: "kubernetes", Item: "Deployment y/api does not run the declared container images"}
	for _, test := range []struct {
		name        string
		mutate      func(*state)
		differences []Difference
		errors      []string
	}{
		{name: "matching", mutate: func(*state) {}},
		{name: "source changed", mutate: func(s *state) { s.source.Status.Artifact.Revision = "production@sha1:old" }, differences: []Difference{{System: "kubernetes", Item: "GitRepository flux-system/flux-system is at production@sha1:old of branch production, want production@sha1:" + revision}}},
		{name: "suspended source", mutate: func(s *state) {
			s.source.Spec.Suspend = true
			s.source.Status.Artifact.Revision = "production@sha1:old"
		}, errors: []string{"GitRepository flux-system/flux-system is suspended"}},
		{name: "suspended generator", mutate: func(s *state) {
			s.generator.Spec.Suspend = true
			s.artifact = externalArtifact(strings.Repeat("c", 40))
		}, errors: []string{"ArtifactGenerator flux-system/platform-artifacts is suspended"}},
		{name: "unadvanced provenance", mutate: func(s *state) { s.artifact = externalArtifact(strings.Repeat("c", 40)) }, differences: []Difference{{System: "kubernetes", Item: "ExternalArtifact flux-system/project-y origin revision has not advanced from " + strings.Repeat("c", 40) + " to " + revision}}},
		{name: "suspended owner", mutate: func(s *state) {
			owner := s.owners["project-y"]
			owner.Spec.Suspend = true
			s.owners["project-y"] = owner
		}, errors: []string{"Kustomization flux-system/project-y is suspended"}},
		{name: "topology", mutate: func(s *state) {
			owner := s.owners["project-y"]
			owner.Spec.Path = "./elsewhere"
			s.owners["project-y"] = owner
		}, differences: []Difference{{System: "kubernetes", Item: "Kustomization flux-system/project-y source topology differs from its declaration"}}},
		{name: "unapplied revision", mutate: func(s *state) {
			owner := s.owners["flux-system"]
			owner.Status.LastAppliedRevision = "production@sha1:old"
			s.owners["flux-system"] = owner
		}, differences: []Difference{{System: "kubernetes", Item: "Kustomization flux-system/flux-system has not applied " + revision}}},
		{name: "image", mutate: func(s *state) { s.deployment.Spec.Template.Spec.Containers[0].Image = "example@sha256:old" }, differences: []Difference{image}},
		{name: "missing workload", mutate: func(s *state) { s.deployment.Metadata.Name = "renamed" }, differences: []Difference{{System: "kubernetes", Item: "deployments.apps y/api is missing"}}},
		{name: "rollout incomplete", mutate: func(s *state) { s.deployment.Status.AvailableReplicas = 0 }, errors: []string{"y/api deployment rollout is incomplete"}},
		{name: "scaled", mutate: func(s *state) {
			scaled := int64(3)
			s.deployment.Spec.Replicas = &scaled
		}, differences: []Difference{{System: "kubernetes", Item: "Deployment y/api runs 3 replicas, want 1"}}},
		{name: "image and unready Grafana", mutate: func(s *state) {
			s.deployment.Spec.Template.Spec.Containers[0].Image = "example@sha256:old"
			notReady(&s.monitoring)
		}, differences: []Difference{image}, errors: []string{"observability/monitoring is not ready"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			current := state{source: source, generator: generator, artifact: artifact, deployment: deployment, monitoring: monitoring, owners: map[string]resource{}}
			for name, owner := range declared {
				current.owners[name] = owner
			}
			current.deployment.Spec.Template.Spec.Containers = append([]struct{ Name, Image string }{}, deployment.Spec.Template.Spec.Containers...)
			current.monitoring.Status.Conditions = append(current.monitoring.Status.Conditions[:0:0], monitoring.Status.Conditions...)
			test.mutate(&current)
			fake := kubernetesFake{
				"get gitrepositories.source.toolkit.fluxcd.io flux-system":              current.source,
				"get kustomizations.kustomize.toolkit.fluxcd.io -n=flux-system":         items(current.owners["flux-system"], current.owners["project-y"]),
				"get artifactgenerators.source.extensions.fluxcd.io platform-artifacts": current.generator,
				"get externalartifacts.source.toolkit.fluxcd.io":                        items(current.artifact),
				"get deployments.apps -n=y":                                             items(current.deployment),
				"get helmreleases.helm.toolkit.fluxcd.io --all-namespaces":              items(current.monitoring),
			}
			var mu sync.Mutex
			commands := Commands{kubernetes: &kubernetesState{owners: declared, generator: generator, workloads: map[string][]resource{"flux-system": nil, "project-y": {expected}}}, Runner: process.Runner{Execute: func(_ context.Context, options process.Options) (process.Result, error) {
				mu.Lock()
				defer mu.Unlock()
				return fake.execute(t, options)
			}}}
			outcome := VerificationOutcome("", ScopeCloud, commands.verifyDeployment(context.Background(), Plan{Revision: revision, Affected: All(), Host: "logs.fredrir.com"}))
			if !reflect.DeepEqual(outcome.Differences, append([]Difference{}, test.differences...)) || !reflect.DeepEqual(outcome.Errors, append([]string{}, test.errors...)) {
				t.Fatalf("deployment verification reported %+v, want differences %+v and errors %q", outcome, test.differences, test.errors)
			}
		})
	}
}

func TestVerificationCollectsEveryPart(t *testing.T) {
	t.Parallel()
	fleet := testRunnerFleet()
	revision := strings.Repeat("a", 40)
	declared := declaredRoot(t)
	for _, name := range []string{"platform-policy", "project-portfolio"} {
		owner := readyResource(t, "Kustomization", "flux-system", name)
		owner.Spec.SourceRef.Kind, owner.Spec.SourceRef.Name = "GitRepository", "flux-system"
		declared.owners[name], declared.workloads[name] = owner, nil
	}
	deployed := func(name, applied string, ready bool) resource {
		item := readyResource(t, "Kustomization", "flux-system", name)
		item.Spec.SourceRef = declared.owners[name].Spec.SourceRef
		item.Status.LastAppliedRevision, item.Status.Inventory = "production@sha1:"+applied, json.RawMessage(`{"entries":[]}`)
		if !ready {
			notReady(&item)
		}
		return item
	}
	drift := junitCase("[infra-build-09] Verify dedicated build runners: Reject declared runner state drift", "verify-runners.yml:92", `<failure message="The build VM differs from its declared runner state"/>`)
	inactive := junitCase("[fredrir-04] Verify cluster services: Read Kubernetes service status", "verify.yml:6", `<failure message="non-zero return code"/>`)
	service := "verify.yml comparison incomplete: host tasks failed: [fredrir-04] Verify cluster services: Read Kubernetes service status"
	runnerDrift := Difference{System: "runners", Host: "infra-build-09", Item: "Verify dedicated build runners: Reject declared runner state drift"}
	for _, test := range []struct {
		name        string
		kubernetes  kubernetesFake
		live        bool
		differences []Difference
		errors      []string
	}{
		{name: "cluster mismatch", kubernetes: kubernetesFake{"get kustomizations.kustomize.toolkit.fluxcd.io -n=flux-system": items(deployed("flux-system", "old", true), deployed("platform-policy", revision, true), deployed("project-portfolio", revision, false))}, differences: []Difference{
			{System: "kubernetes", Item: "Kustomization flux-system/flux-system has not applied " + revision},
		}, errors: []string{"flux-system/project-portfolio is not ready", service}},
		{name: "cluster unreachable", kubernetes: kubernetesFake{"get gitrepositories.source.toolkit.fluxcd.io": errors.New("kubectl failed: connection refused")}, differences: []Difference{}, errors: []string{"kubectl failed: connection refused", service}},
		{name: "desired state unrendered", kubernetes: kubernetesFake{"kustomize": errors.New("kubectl failed: kustomize build failed")}, live: true, differences: []Difference{runnerDrift}, errors: []string{"kubectl failed: kustomize build failed", service}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var mu sync.Mutex
			commands := Commands{Work: t.TempDir(), Runner: process.Runner{Dir: writeRunnerFleet(t, fleet), Execute: func(_ context.Context, options process.Options) (process.Result, error) {
				switch options.Name {
				case "kubectl":
					mu.Lock()
					defer mu.Unlock()
					if args := strings.Join(options.Args, " "); !test.kubernetes.handles(args) {
						if result, ok := deployedArtifacts(t, revision, args); ok {
							return result, nil
						}
					}
					return test.kubernetes.execute(t, options)
				case "ansible-playbook":
					reports := map[string]string{"verify.yml": junitReport("verify", inactive), "verify-runners.yml": junitReport("verify-runners", drift)}[playbookArgument(options)]
					return fakePlaybooks{reports: []string{reports}, exit: 2}.execute(t, options)
				case "gh":
					return runnerResponse(t, healthyRunners(fleet, queriedRepository(options))...), nil
				}
				t.Errorf("unexpected command %s", options.Name)
				return process.Result{}, errors.New("unexpected command")
			}}}
			plan := Plan{Revision: revision, Affected: Selection{Kubernetes: true, Ansible: true, HostScope: HostScopeFull, Projects: []string{"portfolio"}}}
			verify := commands.Verify
			if test.live {
				verify = commands.VerifyLive
			} else {
				commands.kubernetes = declared
			}
			outcome := VerificationOutcome("", ScopeCloud, verify(context.Background(), plan))
			if !reflect.DeepEqual(outcome.Differences, test.differences) || !reflect.DeepEqual(outcome.Errors, test.errors) {
				t.Fatalf("verification reported %+v, want differences %+v and errors %q", outcome, test.differences, test.errors)
			}
		})
	}
}

func TestUnchangedKubernetesInputsRequestOnlyKustomizations(t *testing.T) {
	t.Parallel()
	revision := strings.Repeat("a", 40)
	kustomizations, releases := "kustomizations.kustomize.toolkit.fluxcd.io", "helmreleases.helm.toolkit.fluxcd.io"
	for _, test := range []struct {
		name      string
		selected  Selection
		requested []string
	}{
		{"host playbooks", Selection{Ansible: true, HostScope: HostScopeFull, HostPlaybooks: []string{"k3s.yml", "volatile.yml"}}, []string{kustomizations}},
		{"runners", Selection{Ansible: true, HostScope: HostScopeRunners}, []string{kustomizations}},
		{"declared Kubernetes change", Selection{Kubernetes: true}, []string{kustomizations + "," + releases, releases}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var mu sync.Mutex
			var requested []string
			token := ""
			handled := func(item resource) resource {
				item.Status.LastHandledReconcileAt = token
				return item
			}
			root := readyResource(t, "Kustomization", "flux-system", "flux-system")
			root.Spec.SourceRef.Kind, root.Spec.SourceRef.Name = "GitRepository", "flux-system"
			root.Status.LastAppliedRevision, root.Status.Inventory = "production@sha1:"+revision, json.RawMessage(`{"entries":[]}`)
			commands := Commands{kubernetes: declaredRoot(t), Runner: process.Runner{Execute: func(_ context.Context, options process.Options) (process.Result, error) {
				mu.Lock()
				defer mu.Unlock()
				args := strings.Join(options.Args, " ")
				if options.Name == "flux" {
					return process.Result{}, nil
				}
				if kinds, ok := strings.CutPrefix(args, "annotate "); ok {
					kinds, annotation, _ := strings.Cut(kinds, " --all --all-namespaces --overwrite --field-manager=flux-client-side-apply ")
					requested, token = append(requested, kinds), strings.TrimSuffix(strings.TrimPrefix(annotation, "reconcile.fluxcd.io/requestedAt="), " --request-timeout=30s")
					return process.Result{}, nil
				}
				if result, ok := deployedArtifacts(t, revision, args); ok {
					return result, nil
				}
				return kubernetesFake{
					"get gitrepository flux-system -n=flux-system": map[string]any{"spec": map[string]any{"ref": map[string]string{"branch": "production"}}, "status": map[string]any{"artifact": map[string]string{"revision": "production@sha1:" + revision}}},
					"get " + kustomizations + " -n=flux-system":    items(root),
					"get " + kustomizations + " --all-namespaces":  items(handled(root)),
					"get " + releases + " --all-namespaces":        items(handled(readyResource(t, "HelmRelease", "observability", "monitoring"))),
				}.execute(t, options)
			}}}
			if err := commands.Kubernetes(context.Background(), Plan{Revision: revision, Affected: test.selected}); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(requested, test.requested) || token == "" {
				t.Fatalf("requested reconciliation of %q with token %q, want %q", requested, token, test.requested)
			}
		})
	}
}

func TestVerificationPartsRunConcurrently(t *testing.T) {
	t.Parallel()
	var arrived sync.WaitGroup
	arrived.Add(2)
	together := make(chan struct{})
	go func() {
		arrived.Wait()
		close(together)
	}()
	part := func(*Commands, context.Context, Plan) error {
		arrived.Done()
		select {
		case <-together:
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("verification part ran alone")
		}
	}
	var commands Commands
	if err := commands.verifyParts(context.Background(), Plan{Affected: Selection{Projects: []string{"portfolio"}}}, part, part); err != nil {
		t.Fatalf("verification parts ran sequentially: %v", err)
	}
}

func runnerSet(t *testing.T, namespace, name, phase string) resource {
	return artifactFixture(t, fmt.Sprintf(`{"kind":"AutoscalingRunnerSet","metadata":{"name":%q,"namespace":%q},"status":{"phase":%q}}`, name, namespace, phase))
}

func listenerPod(t *testing.T, namespace, name string, ready bool) resource {
	return artifactFixture(t, fmt.Sprintf(`{"kind":"Pod","metadata":{"name":"%s-listener","namespace":"arc-system","labels":{"actions.github.com/scale-set-name":%q,"actions.github.com/scale-set-namespace":%q}},"status":{"conditions":[{"type":"Ready","status":%q}]}}`, name, name, namespace, map[bool]string{true: "True", false: "False"}[ready]))
}

func ephemeralRunner(t *testing.T, namespace, scaleSet, job string) resource {
	return artifactFixture(t, fmt.Sprintf(`{"kind":"EphemeralRunner","metadata":{"name":"%s-runner","namespace":%q,"labels":{"actions.github.com/scale-set-name":%q,"actions.github.com/scale-set-namespace":%q}},"status":{"phase":"Running","jobId":%q}}`, scaleSet, namespace, scaleSet, namespace, job))
}

func TestRunnerSetsWithoutRunningListenersFailVerification(t *testing.T) {
	t.Parallel()
	check, deploy := runnerSet(t, "ci-infra", "check-amd64", "Running"), runnerSet(t, "ci-infra", "deploy-amd64", "Running")
	listeners := []resource{listenerPod(t, "ci-infra", "check-amd64", true), listenerPod(t, "ci-infra", "deploy-amd64", true)}
	idle, busy := ephemeralRunner(t, "ci-infra", "check-amd64", ""), ephemeralRunner(t, "ci-infra", "check-amd64", "1234")
	missing := "AutoscalingRunnerSet ci-infra/check-amd64 has no running listener"
	for _, test := range []struct {
		name      string
		sets      []resource
		listeners func(poll int) []resource
		runners   []resource
		want      string
	}{
		{name: "listening", sets: []resource{check, deploy}, listeners: func(int) []resource { return listeners }, runners: []resource{idle}},
		{name: "listener recreated within the grace period", sets: []resource{check, deploy}, listeners: func(poll int) []resource {
			if poll == 0 {
				return listeners[1:]
			}
			return listeners
		}},
		{name: "listener deleted", sets: []resource{check, deploy}, listeners: func(int) []resource { return listeners[1:] }, want: missing + ` in phase "Running"`},
		{name: "listener deleted while its warm runner idles", sets: []resource{runnerSet(t, "ci-infra", "check-amd64", "Pending"), deploy}, listeners: func(int) []resource { return listeners[1:] }, runners: []resource{idle}, want: missing + ` in phase "Pending"`},
		{name: "listener deleted while a runner finishes its job", sets: []resource{runnerSet(t, "ci-infra", "check-amd64", "Pending"), deploy}, listeners: func(int) []resource { return listeners[1:] }, runners: []resource{idle, busy}},
		{name: "busy runner of another scale set", sets: []resource{check, deploy}, listeners: func(int) []resource { return listeners[1:] }, runners: []resource{ephemeralRunner(t, "ci-nsql", "check-amd64", "1234")}, want: missing + ` in phase "Running"`},
		{name: "outdated runner set", sets: []resource{runnerSet(t, "ci-infra", "check-amd64", "Outdated"), deploy}, listeners: func(int) []resource { return listeners }, runners: []resource{busy}, want: "AutoscalingRunnerSet ci-infra/check-amd64 is outdated"},
		{name: "listener unready", sets: []resource{check, deploy}, listeners: func(int) []resource {
			return []resource{listenerPod(t, "ci-infra", "check-amd64", false), listeners[1]}
		}, want: missing + ` in phase "Running"`},
		{name: "listener of another namespace", sets: []resource{check}, listeners: func(int) []resource { return []resource{listenerPod(t, "ci-nsql", "check-amd64", true)} }, want: missing + ` in phase "Running"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				polls := 0
				commands := Commands{Runner: process.Runner{Execute: func(_ context.Context, options process.Options) (process.Result, error) {
					fake := kubernetesFake{
						"get autoscalingrunnersets.actions.github.com --all-namespaces":                   items(test.sets...),
						"get pods -n=arc-system -l=app.kubernetes.io/component=runner-scale-set-listener": items(test.listeners(polls)...),
						"get ephemeralrunners.actions.github.com --all-namespaces":                        items(test.runners...),
					}
					if strings.HasPrefix(strings.Join(options.Args, " "), "get pods") {
						polls++
					}
					return fake.execute(t, options)
				}}}
				started := time.Now()
				err := commands.verifyRunnerListeners(t.Context(), Plan{Affected: All()})
				if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
					t.Fatalf("listener verification returned %v, want %q", err, test.want)
				}
				if waited := time.Since(started); test.want != "" && waited < 3*time.Minute {
					t.Fatalf("listener verification failed after %s, before its three-minute window", waited)
				}
			})
		})
	}
	scoped := Commands{Runner: process.Runner{Execute: func(_ context.Context, options process.Options) (process.Result, error) {
		t.Errorf("project-scoped verification ran kubectl %s", strings.Join(options.Args, " "))
		return process.Result{}, errors.New("unexpected command")
	}}}
	if err := scoped.verifyRunnerListeners(context.Background(), Plan{Affected: Selection{Kubernetes: true, Projects: []string{"portfolio"}}}); err != nil {
		t.Fatal(err)
	}
}

func fluxResource(t *testing.T, generation, observed int, conditions string) resource {
	t.Helper()
	var item resource
	data := fmt.Sprintf(`{"metadata":{"name":"platform-controllers","namespace":"flux-system","generation":%d},"status":{"observedGeneration":%d,"conditions":[%s]}}`, generation, observed, conditions)
	if err := json.Unmarshal([]byte(data), &item); err != nil {
		t.Fatal(err)
	}
	return item
}

func TestReadinessSeparatesProgressFromFailure(t *testing.T) {
	for name, test := range map[string]struct {
		item                          resource
		ready, inProgression, stalled bool
	}{
		"ready":                  {item: fluxResource(t, 2, 2, `{"type":"Ready","status":"True","observedGeneration":2}`), ready: true},
		"health checks":          {item: fluxResource(t, 2, 2, `{"type":"Reconciling","status":"True","message":"Running health checks"},{"type":"Ready","status":"Unknown","observedGeneration":2}`), inProgression: true},
		"unobserved":             {item: fluxResource(t, 3, 2, `{"type":"Ready","status":"True","observedGeneration":2}`), inProgression: true},
		"stalled":                {item: fluxResource(t, 2, 2, `{"type":"Reconciling","status":"True"},{"type":"Stalled","status":"True","message":"invalid"}`)},
		"failed checks":          {item: fluxResource(t, 2, 2, `{"type":"Ready","status":"False","message":"health check failed","observedGeneration":2}`)},
		"retrying failed checks": {item: fluxResource(t, 8, 7, `{"type":"Reconciling","status":"True","reason":"ProgressingWithRetry","observedGeneration":8},{"type":"Ready","status":"False","reason":"HealthCheckFailed","message":"Deployment/llm/codex failed","observedGeneration":8}`), stalled: true},
		"exhausted retries":      {item: fluxResource(t, 2, 2, `{"type":"Stalled","status":"True","reason":"RetriesExceeded","observedGeneration":2}`), stalled: true},
		"failure before an edit": {item: fluxResource(t, 3, 2, `{"type":"Ready","status":"False","reason":"HealthCheckFailed","observedGeneration":2}`), inProgression: true},
		"waiting on another":     {item: fluxResource(t, 2, 2, `{"type":"Ready","status":"False","reason":"DependencyNotReady","observedGeneration":2}`)},
		"stale conditions":       {item: fluxResource(t, 2, 2, `{"type":"Ready","status":"True","observedGeneration":1}`)},
	} {
		t.Run(name, func(t *testing.T) {
			err := ready(test.item)
			if (err == nil) != test.ready {
				t.Fatalf("ready = %v", err)
			}
			if got := errors.As(err, new(progressing)); got != test.inProgression {
				t.Fatalf("progressing = %v for %v", got, err)
			}
			if got := errors.As(err, new(stalled)); got != test.stalled {
				t.Fatalf("stalled = %v for %v", got, err)
			}
		})
	}
}

func TestSettleWaitsOnlyForProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		checks := 0
		err := settle(t.Context(), time.Minute, 10*time.Second, func() error {
			checks++
			if checks < 3 {
				return errors.Join(errors.New("unrelated"), progressing{errors.New("reconciling")})
			}
			return nil
		})
		if err != nil || checks != 3 {
			t.Fatalf("settled after %d checks: %v", checks, err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		checks := 0
		failure := errors.New("health check failed")
		if err := settle(t.Context(), time.Minute, 10*time.Second, func() error { checks++; return failure }); err != failure || checks != 1 {
			t.Fatalf("waited %d checks on a failure: %v", checks, err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := settle(t.Context(), time.Minute, 10*time.Second, func() error { return progressing{errors.New("reconciling")} })
		if !errors.As(err, new(progressing)) || time.Since(start) != time.Minute {
			t.Fatalf("gave up after %s with %v", time.Since(start), err)
		}
	})
}

func TestSettleReturnsAStallAmongProgress(t *testing.T) {
	checks := 0
	err := settle(t.Context(), time.Minute, time.Second, func() error {
		checks++
		return errors.Join(progressing{errors.New("reconciling")}, stalled{errors.New("crash loop")})
	})
	if !errors.As(err, new(stalled)) || checks != 1 {
		t.Fatalf("waited %d checks on a stall: %v", checks, err)
	}
}

func TestPollStopsOnALastingStall(t *testing.T) {
	stall := errors.Join(errors.New("dependency is not ready"), stalled{errors.New("crash loop")})
	for name, test := range map[string]struct {
		check   func(elapsed time.Duration) error
		stopped time.Duration
		want    string
	}{
		"lasting": {check: func(time.Duration) error { return stall }, stopped: stallGrace, want: "crash loop"},
		"recovered": {check: func(elapsed time.Duration) error {
			if elapsed < time.Minute {
				return stall
			}
			return nil
		}, stopped: time.Minute},
		"interrupted by progress": {check: func(elapsed time.Duration) error {
			if elapsed == time.Minute {
				return progressing{errors.New("reconciling")}
			}
			return stall
		}, stopped: time.Minute + 2*time.Second + stallGrace, want: "crash loop"},
		"slow but moving": {check: func(time.Duration) error { return progressing{errors.New("reconciling")} }, stopped: 20 * time.Minute, want: "deadline exceeded"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
				defer cancel()
				start := time.Now()
				err := poll(ctx, func() error { return test.check(time.Since(start)) })
				if (err == nil) != (test.want == "") || err != nil && !strings.Contains(err.Error(), test.want) {
					t.Fatalf("poll returned %v, want %q", err, test.want)
				}
				if elapsed := time.Since(start); elapsed != test.stopped {
					t.Fatalf("stopped after %s, want %s", elapsed, test.stopped)
				}
			})
		})
	}
}

func TestFailedWorkloadsAreStalled(t *testing.T) {
	for name, test := range map[string]struct {
		data    string
		stalled bool
	}{
		"crash loop":  {`{"kind":"Deployment","metadata":{"name":"codex","namespace":"llm"},"status":{"updatedReplicas":1,"replicas":1,"conditions":[{"type":"Progressing","status":"False","reason":"ProgressDeadlineExceeded"}]}}`, true},
		"rolling out": {`{"kind":"Deployment","metadata":{"name":"codex","namespace":"llm"},"status":{"updatedReplicas":1,"replicas":1,"conditions":[{"type":"Progressing","status":"True"}]}}`, false},
		"failed job":  {`{"kind":"Job","metadata":{"name":"migration","namespace":"llunde"},"status":{"failed":1,"conditions":[{"type":"Failed","status":"True"}]}}`, true},
		"running job": {`{"kind":"Job","metadata":{"name":"migration","namespace":"llunde"}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			item := artifactFixture(t, test.data)
			if err := workloadReady(item, item); err == nil || errors.As(err, new(stalled)) != test.stalled {
				t.Fatalf("workload returned %v, want stalled %v", err, test.stalled)
			}
		})
	}
}
