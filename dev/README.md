# Local development

| Path | Contents |
| --- | --- |
| `internal/dev` | `infra dev` operations |
| `internal/cli/dev.go` | `infra dev` commands |
| `.cache/dev` | Local state; ignored by Git |
| `.cache/dev/tools` | Pinned tools from `infra dev setup` |
| `.cache/dev/render` | Offline Flux renders |
| `.cache/dev/engine` | Engine GC policy |
| `.cache/dev/bin` | `infra` built by `setup`, qualification suites and benchmark scenarios; first on `PATH` through `.envrc` |
| `dev/cluster/k3d.yaml` | Cluster shape, pinned K3s image, local registry |
| `dev/cluster/patches.yaml` | Flux Kustomization patches applied in the dev cluster |
| `dev/cluster/secrets/` | Plaintext Secrets replacing synthesized placeholders, same relative path as under `platform/` |
| `.cache/dev/cluster` | Kubeconfig, dev age key, pushed artifact, generated `root.yaml` |
| `dev/hosts/hosts.yaml` | Guest nodes, pinned Ubuntu cloud image, multicast segment |
| `.cache/dev/hosts` | Base image, guest disks, seeds, serial logs, SSH key, inventory, known hosts |
| `.cache/dev/reconciler` | SeaweedFS and Gatus binaries and per-run scratch of the `reconciler` suite |
| `dev/bench/scenarios.yaml` | Commands, optional setup, runs, warmups and budgets sampled by hyperfine; `{infra}` is the built binary |
| `.cache/dev/bench` | Timestamped samples, `latest.json`, `go-baseline.txt` |

Flags and defaults: `infra dev <command> --help`.

| Command | Result |
| --- | --- |
| `infra dev doctor` | JSON report on Go, Bazel, tools, Docker, KVM, QEMU, kubeconfig, cluster and Ansible environment |
| `infra dev setup` | `infra` built into `.cache/dev/bin`, `core.hooksPath` set to `.githooks`, tools from `dependencies.json` installed into `.cache/dev/tools` (Linux), Ansible environment synced |
| `infra dev clean [--all]` | Removes `.cache/dev`; `--all` also stops engines, cluster and guests |
| `infra dev render [--project P] [--out FILE]` | Offline Flux build of the platform tree into `.cache/dev/render/platform.yaml`; `--out -` streams it |
| `infra dev diff` | Server-side dry-run of the tree against the `KUBECONFIG` cluster; exit 1 on differences |
| `infra dev engine start\|stop\|status [--profile build\|kata]` | Local Dagger engine from `build/toolchain.json`; `direnv reload` afterwards picks it up |
| `infra dev cluster up\|sync\|status\|down [--profile minimal\|platform]` | k3d cluster `infra-dev` reconciling the working tree with Flux; workloads at zero replicas, Secrets replaced by placeholders |
| `infra dev hosts up\|status\|down [--purge]` | Ubuntu guests under QEMU/KVM; inventory `.cache/dev/hosts/inventory.yml` mirrors the production groups |
| `infra dev hosts play\|check PLAYBOOK [-- flags]` | `ansible-playbook` against the guests; `check` adds `--check --diff` |
| `infra dev hosts ssh NODE [-- command]` | Shell on a guest |
| `infra dev bench run [--baseline FILE] [SCENARIO...]` | hyperfine samples; `infra dev bench compare BASE CANDIDATE` for two summaries |
| `infra dev bench go [PACKAGE...]` | `go test -bench`, benchstat against `go-baseline.txt` when present |
| `infra dev qualify SUITE [-- go test flags]` | An opt-in integration suite from the table below |

```sh
infra dev render --out - | kubectl apply --dry-run=server -f -
KUBECONFIG=.cache/dev/cluster/kubeconfig kubectl get kustomizations -A
infra dev hosts up dev-reconciler-1
infra dev hosts ssh dev-server-1 -- sudo k3s kubectl get nodes
cp .cache/dev/bench/latest.json .cache/dev/bench/baseline.json
infra dev bench run --baseline .cache/dev/bench/baseline.json render validate
infra dev qualify reconciler -- -timeout=60m
```

| Role | Guests |
| --- | --- |
| `ubuntu`, `firewall`, `k3s` | `site.yml` runs against `dev-server-1` and `dev-agent-1` |
| `reconciler` | `reconciler.yml` runs against `dev-reconciler-1`, in `reconcilers` outside `ubuntu`, with `--skip-tags=transport`; `hosts up` starts it only when named |
| `tailscale` | Skipped; `tailscale0` is a renamed multicast NIC carrying the fake tailnet address at MTU 1280, and a stub `tailscaled.service` satisfies the K3s unit dependency |
| `build_vm`, `build_engine`, `build_runner`, `ci_runtime`, `gatus`, `control_backup` | Need nested KVM, GitHub credentials or secrets encrypted to the guest host key |

| Cluster profile | Kustomizations |
| --- | --- |
| `minimal` | `platform-policy`, `project-llunde`, `project-portfolio`, `project-y`, `project-llunde-pyparser`, `project-rif` |
| `platform` | minimal plus `platform-sources`, `platform-ingress`, `platform-observability`, `platform-object-store`, `platform-backups`, `platform-dns` |
| neither | `platform-controllers`, `platform-runners`, `llunde-pyparser-migration`, `llunde-pyparser-application` |

| Suite | Enabled by | Needs |
| --- | --- | --- |
| `onboarding` | `INFRA_ONBOARD_INTEGRATION=1` | age-keygen, sops, helm, kustomize |
| `image` | `INFRA_DAGGER_IMAGE_TEST_ROOT` | engine |
| `reconcile-plan` | `INFRA_RECONCILE_PLAN_QUALIFY=1` | tofu |
| `kustomize` | `INFRA_KUSTOMIZE_QUALIFY=1` | kubectl |
| `packages` | `INFRA_PACKAGE_QUALIFY=1` | nfpm, gpg, openssl, go, engine, binary |
| `kata` | `INFRA_KATA_ENGINE_TEST=1` | kata engine profile, binary |
| `reconciler` | `INFRA_RECONCILER_QUALIFY=1` | `dev-reconciler-1`, started by the suite; Git daemon; Go; SeaweedFS from its pinned release archive with versioning and SSE-S3, and Gatus from the role's pinned layer, both on loopback |
| `engine-policy` | `INFRA_ENGINE_POLICY_TEST=1` | Docker |
| `admission-flood` | `INFRA_ADMISSION_FLOOD_TEST=1` | Linux |

| Platform | Support |
| --- | --- |
| Linux amd64 | Full |
| macOS | `doctor`, `clean`, `render`, `diff`, `engine`, `cluster`, `bench`; tools installed manually; Linux images run emulated; no `hosts` |