# Development

## Layout

| Path | Contents |
| --- | --- |
| `cmd/infra`, `internal/` | The `infra` CLI; `infra --help` and `infra <command> --help` list everything |
| `dependencies.json` | Every version: images, charts, actions, providers, tools, toolchain, host software |
| `ansible/` | Host configuration; inventory in `ansible/inventory/production.yml` |
| `tofu/` | Provider resources; `tofu/reconciler/` for fredrir-11 |
| `platform/` | Flux tree: `clusters/production`, `components`, `projects` |
| `charts/project` | Helm chart shared by the projects |
| `images/` | Images built here, listed in `images/catalog.yaml` |
| `build/projects/` | CI profile and check recipes per project repository |
| `build/toolchain.json`, `.bazelversion` | Go, Bazel and Dagger versions, written by `infra deps sync` |
| `tailscale/` | Tailnet policy and federated identities |
| `dev/` | Local cluster, guests and benchmarks; [layout](../dev/README.md) |
| `.github/` | Workflows, deployment mappings, octo-sts trust policies, rulesets |

## Tools

| For | Tools |
| --- | --- |
| The CLI and tests | Go, Bazel |
| Image builds | Docker and a Dagger engine (`infra dev engine start`) |
| Hosts | Ansible from `uv sync --frozen --group ci` |
| Cluster | kubectl, Flux, Helm, Kustomize |
| Provider resources | OpenTofu, AWS CLI |
| Secrets | SOPS, age |
| Repository | Git, GitHub CLI, actionlint |
| Restores | Restic and the database's own tools |

`infra dev setup` installs the versions from `tools` in `dependencies.json` into `.cache/dev/tools` on Linux, builds `infra` into `.cache/dev/bin`, sets `core.hooksPath` to `.githooks` and syncs the Ansible environment.
`.envrc` puts those directories on `PATH` and sets `SOPS_AGE_KEY_FILE` and `KUBECONFIG`.
On macOS the tools are installed by hand.

## Commands

```sh
go test ./...
go build -o .cache/dev/bin/infra ./cmd/infra
bazel test //...
bazel run //:gazelle
infra pipeline check --local
infra ci prepare-validation && infra ci validate
infra deps sync --check
infra doctor
```

| Command | Does |
| --- | --- |
| `infra pipeline check --local` | `bazel test //... //:gazelle_test`, what the `check` job in CI runs |
| `infra ci prepare-validation`, `infra ci validate` | The dependency check, and for the paths that changed: `tofu validate` and `fmt`, Ansible syntax check, Kustomize builds, Flux artifacts, `helm lint`, `actionlint` |
| `infra deps sync --check` | Reports consumers that differ from `dependencies.json`, offline; part of `validate` |
| `infra ci project run --repository fredrir/portfolio --root ../portfolio --suite web --infra-binary /tmp/infra-linux` | Runs a project's check suite from `build/projects` through Dagger |
| `source <(infra completion zsh)` | Shell completion |

| Hook | Does |
| --- | --- |
| [`.githooks/pre-commit`](../.githooks/pre-commit) | When `dependencies.json` or `pyproject.toml` is staged: `infra deps sync`, then stages what it wrote |
| [`.githooks/pre-push`](../.githooks/pre-push) | `infra ci prepare-validation` and `infra ci validate`; needs no AWS session |

Both print how to skip them when they fail (`--no-verify`).

## Dependencies

Change a version in `dependencies.json`, commit, push.
The pre-commit hook, or `infra deps sync` by hand, looks up the digests, checksums and revisions of the entries that changed and writes them into the files that use them.

| Command | Does |
| --- | --- |
| `infra deps sync` | Resolves entries edited since `HEAD` (`--base` for another revision), writes consumers, provider locks, `go.mod` requirements, Flux components and artifacts, `uv.lock`; prints the paths it changed |
| `infra upgrade [SECTION\|SECTION.NAME]...` | Moves entries to the newest upstream release and syncs; `--dry-run` reports, `--major` crosses major versions |

| Entry field | Meaning |
| --- | --- |
| `version` | The value to edit |
| `digest`, `sha256`, `revision` and similar | Looked up by sync |
| `sources` | Where a field comes from when the entry itself does not say, for example `oci://IMAGE:TAG`, `git+https://REPOSITORY#REF`, `https://URL`, `https://URL#MEMBER` |
| `pins` | Files and the text written into them |
| `modules` | `go.mod` files that follow the entry |
| `allow` | Pattern for the versions `infra upgrade` picks, for example even nginx minors or Ubuntu LTS tags |

Go modules are in `go.mod`, Python packages in `pyproject.toml`.
Renovate opens pull requests against `dependencies.json`; [`dependencies.yml`](../.github/workflows/dependencies.yml) runs `infra deps sync` on them and commits the result.
Renovate merges its pull requests itself once their checks are green, major versions included; `packageRules` in `renovate.json` repeats the `allow` patterns that apply to it.

Dagger is a version to move together with the hosts: the build VM runs the engine Ansible installed, and `infra doctor --engine-only` compares it with `build/toolchain.json`.

## Local environment

`infra dev` gives a k3d cluster reconciling the working tree, Ubuntu guests for the playbooks, a local Dagger engine, offline renders, benchmarks and the opt-in integration suites.
Commands, files and suites are in [dev/README.md](../dev/README.md).
Linux amd64 runs everything; macOS runs all but `hosts`, with Linux images emulated.

## AWS access

| Setting | Value |
| --- | --- |
| Identity | IAM Identity Center instance `portfolio` in `eu-north-1`; user `fredrir`; permission set `AdministratorAccess` on account `391824190305` |
| Portal | `https://d-c3676b3dfe.awsapps.com/start` |
| Session | 90-day Identity Center session; the CLI refreshes the 12-hour role credentials from it |
| Profile | `default` in `~/.aws/config` on `macie` and `archie`; used by `aws`, `tofu` and the S3 state backend |

```ini
[default]
sso_session = llunde
sso_account_id = 391824190305
sso_role_name = AdministratorAccess
region = eu-north-1

[sso-session llunde]
sso_start_url = https://d-c3676b3dfe.awsapps.com/start
sso_region = eu-north-1
sso_registration_scopes = sso:account:access
```

```sh
aws sso login
ssh archie aws sso login --use-device-code
aws sts get-caller-identity
```

## Kata runtime

`infra kata build` produces the runtime archive that `ansible/ci-runtimes.yml` installs on hosts with `ci_kata_enabled`.
Sources and checksums are in `ansible/roles/ci_runtime/files/kata-runtime.json`; the guest build needs `--allow-privileged-guest`, so it runs on an engine of its own (`infra dev engine start --profile kata`).

```sh
for part in qemu kernel virtiofsd; do
  infra kata build "$part" --work-dir "$KATA_WORK" --binary "$INFRA_LINUX_AMD64" --engine-container "$DAGGER_ENGINE"
done
infra kata build guest --work-dir "$KATA_WORK" --binary "$INFRA_LINUX_AMD64" --engine-container "$DAGGER_ENGINE" --allow-privileged-guest
infra kata build package --work-dir "$KATA_WORK"
infra kata qualify --disposable-host --archive "$KATA_ARCHIVE" --manifest "$KATA_MANIFEST" --image "$IMAGE" --output report.json
```

`infra kata qualify` exercises an installed candidate on a throwaway KVM host: run, exec, virtiofs, cgroups.