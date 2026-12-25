# Platform

| Name | Value |
| --- | --- |
| Hosts | Ubuntu 26.04 LTS; [nodes](../README.md#nodes), [inventory](../ansible/inventory/production.yml) |
| Cluster | K3s: servers `fredrir-05`, `fredrir-07`, `fredrir-08` with embedded etcd on `10.60.0.0/24`; agents `fredrir-04`, `fredrir-09` and the tainted `fredrir-10` |
| Between nodes | Tailscale; flannel `wireguard-native` on top of it |
| Host configuration | Ansible: packages, SSH, nftables, Tailscale, K3s, containerd runtimes (gVisor, Kata), systemd services |
| Cluster configuration | Flux from the `production` branch: HelmRelease, Kustomize, plain YAML |
| Provider resources | OpenTofu: Hetzner machines and network, Cloudflare DNS and tunnels, AWS IAM for backups and mail |
| Images | GHCR, referenced by digest |
| Versions | [`dependencies.json`](../dependencies.json); [how to change one](development.md#dependencies) |
| Secrets | SOPS with age; [locations](secrets.md) |

## Shared services

| Component | Configuration |
| --- | --- |
| Ingress | Two Traefik and two Cloudflare Tunnel replicas; ingress class `platform`; `platform/components/ingress` |
| Certificates | cert-manager, ClusterIssuer `letsencrypt`, DNS-01 through Cloudflare; used by the tailnet Ingress of `llm.fredrir.com` |
| Metrics | Prometheus, 15 days or 18 GB; Grafana at `GRAFANA_HOST` in `platform/clusters/production/settings.yaml` |
| Logs | Alloy to Loki, 7 days |
| Traces | Alloy to Tempo, 7 days |
| Cluster DNS | NodeLocal DNSCache on every node, answering on `10.43.0.10` and `169.254.20.10` |
| Object store | SeaweedFS cells `seaweedfs-hel1` (`fredrir-04`) and `seaweedfs-nl` (`fredrir-09`); [runbook](runbook.md#object-store) |
| Bazel cache | bazel-remote on `fredrir-09`, tailnet ports 9092 (read) and 9093 (write); [runbook](runbook.md#bazel-cache) |
| CI runners | ARC scale sets in the cluster and listeners on the build VM; [runbook](runbook.md#runners) |
| Policy | Admission policies, quotas, priorities, network policies, runtime classes; `platform/components/policy` |
| Model gateway | [LiteLLM](llm.md) |
| Monitoring from outside | Gatus on `fredrir-06`; [mail and Gatus](mail.md) |

## Flux

| Name | Value |
| --- | --- |
| Entrypoint | `platform/clusters/production`; Kustomizations declared in `root.yaml` |
| Source | Git branch `production`, which the reconciler publishes after applying `main` |
| Per-project artifacts | `platform/clusters/production/artifacts`, generated from `root.yaml`: an ArtifactGenerator cuts an ExternalArtifact for the policy component and for each project, so a change to one project reconciles that project; the other components follow the Git source |
| Controller for the artifacts | Upstream source-watcher, `platform/clusters/production/source-watcher` |
| Regenerate | `infra deps sync` writes `artifacts/` and the Flux components |
| Parser order | PostgreSQL ready, then `llunde-pyparser-migration`, then `llunde-pyparser-application` |
| Settings | `platform/clusters/production/settings.yaml`: `STORAGE_CLASS`, `GRAFANA_HOST` |

```sh
kubectl kustomize platform/clusters/production
infra dev render
infra dev diff
```

## Projects

| Directory | Repositories | Deployment mapping |
| --- | --- | --- |
| `platform/projects/llunde` | `fredrir/llunde-frontend`, `fredrir/llunde-backend` | `.github/deployments/1328144104.yaml`, `1327945675.yaml` |
| `platform/projects/llunde-pyparser` | `fredrir/llunde-pyparser` | `1328252868.yaml` |
| `platform/projects/portfolio` | `fredrir/portfolio` | `773018612.yaml` |
| `platform/projects/rif` | `fredrir/rif` | `820906810.yaml` |
| `platform/projects/y` | `fredrir/Y` | `900286164.yaml` |

| Name | Value |
| --- | --- |
| Shared workflows | `fredrir/infra/.github/workflows/{project-ci,project-images,rust-auto-tag,rust-release,packages-publish}.yml@ci-v1` |
| `ci-v1` | A tag that [`ci-release.yml`](../.github/workflows/ci-release.yml) moves to each commit of `main` whose Reconcile infrastructure run succeeded, so project repositories pick up changes here on their next run |
| Profiles | [`build/projects`](../build/projects): checks, inputs that select them, image matrix, check recipes |
| Image build | [`build-image.yml`](../.github/workflows/build-image.yml): build with Dagger, smoke test, push, Trivy report in the job summary, then a request to [`deploy.yml`](../.github/workflows/deploy.yml) |
| Deploy | `deploy.yml` writes the digest into the project directory named by the mapping and pushes to `main`; the reconciler takes it from there |
| Trust | octo-sts policies in `.github/chainguard`: one `deploy-<repository id>` per project repository, naming `build-image.yml@refs/tags/ci-v1` |
| Roll back | Revert the deploy commit; the database schema is the part to check first |
| Chart | [`charts/project`](../charts/project): web services, workers, scheduled jobs |
| Caller | A `build.yaml` in the project repository whose one job `uses:` `project-images.yml@ci-v1`, with `contents: read`, `packages: write`, `id-token: write`; `infra onboard` writes it |

### Add a project

```sh
infra onboard fredrir/example \
  --project example \
  --image "ghcr.io/fredrir/example@sha256:$image_digest" \
  --source-revision "$source_revision" \
  --domain example.fredrir.com \
  --test-command '<project test command>' \
  --output .infra/onboarding/example
```

| Generated | Goes to |
| --- | --- |
| `project/` | `platform/projects/example/`; add it to `platform/projects/kustomization.yaml`, then `infra deps sync` |
| `infrastructure/build/projects/example.json` | `build/projects/` |
| `infrastructure/.github/deployments/<id>.yaml`, `infrastructure/.github/chainguard/deploy-<id>.sts.yaml` | `.github/` |
| `caller/.github/workflows/build.yaml` | The project repository |

Still by hand: the encrypted registry and runtime Secrets, storage and backup for a database, and raising replicas from zero.
For a private package, grant `fredrir/infra` read under Package settings, Manage Actions access.

### Rust projects

| Name | Value |
| --- | --- |
| Registry | [`.github/rust-projects.yaml`](../.github/rust-projects.yaml) |
| CI | [`project-ci.yml`](../.github/workflows/project-ci.yml) calls [`rust-ci.yml`](../.github/workflows/rust-ci.yml): format, lint, tests, minimal build; scheduled MSRV and audit |
| Pools | `rust-pr-amd64`, `rust-amd64`, `rust-tag-amd64`, `rust-release-amd64` on the [Rust runner image](../images/runner-rust/Containerfile), gVisor; sccache and a `target/` archive in the object store |
| Versioning | [`rust-auto-tag.yml`](../.github/workflows/rust-auto-tag.yml): patch bump, git-cliff, `v*` tag |
| Release | [`rust-release.yml`](../.github/workflows/rust-release.yml): GoReleaser and cargo-zigbuild; Linux gnu and musl, macOS, each for `x86_64` and `aarch64` |
| Channels | GitHub Release, crates.io (trusted publishing), `fredrir/homebrew-tap`, AUR, `fredrir/nur-packages`, `pkgs.fredrir.com` |
| Package repositories | `fredrir/packages` calls [`packages-publish.yml`](../.github/workflows/packages-publish.yml) |
| Public keys | [GPG](../internal/packages/assets/fredrir.asc), [apk](../internal/packages/assets/fredrir.rsa.pub) |
| Release settings | `[package.metadata.release]` in the project's `Cargo.toml` |

```sh
infra onboard-rust fredrir/example --project example --output .infra/onboarding/example
gh workflow run release.yml --repo fredrir/example
gh workflow run publish.yml --repo fredrir/packages
infra operations macos-sdk package .infra/macos-sdk
infra operations macos-sdk upload .infra/macos-sdk/MacOSX<version>.sdk.tar.zst
```

`onboard-rust` writes the runner pools, cache credentials, buckets, `build/projects/example.json` and the registry entry in place, and puts the callers for the project repository and the trust policy for `fredrir/packages` in the output directory.

## Backups

| Data | When | Where | Kept |
| --- | --- | --- | --- |
| Parser PostgreSQL, local files, dataset | Daily 00:15 UTC | SeaweedFS `hel1` | 3 snapshots |
| Y MongoDB and media | Daily 03:35 UTC | SeaweedFS `hel1` | 3 snapshots |
| Portfolio PostgreSQL | Daily 04:05 UTC | SeaweedFS `hel1` | 3 snapshots |
| RIF PostgreSQL and mirror bucket | Daily 04:35 UTC | SeaweedFS `hel1` | 3 snapshots |
| The four above | When the last AWS copy is 14 days old | AWS S3 | 1 snapshot |
| LiteLLM PostgreSQL | Daily 00:35 UTC | AWS S3, control repository | 7 daily, 4 weekly, 12 monthly |
| Control plane: etcd snapshot, K3s tokens and config | Daily 05:55 UTC, `fredrir-07` | AWS S3, control repository | 7 daily, 4 weekly, 12 monthly |
| Repository check and prune | Saturdays 01:42 UTC | Each repository |  |

| Name | Value |
| --- | --- |
| Format | Encrypted Restic |
| Primary buckets | `backup-<project>` on `seaweedfs-hel1`, reachable from the project's `repository-maintenance` pods |
| AWS | Project repositories under `llunde-pyparser-bucket-backups`, one prefix each; control repository `llunde-pyparser-bucket/restic/platform/control` |
| Jobs | `data-backup` and `repository-maintenance` CronJobs per project namespace; `platform-control-backup.service` on `fredrir-07` |
| Writers | A backup scales the writers to zero, exports, and scales back; the Deployments leave `replicas` out so Flux does not undo that mid-export |
| Heartbeats | Each backup reports to Gatus, which mails when one is missing for 26 hours |
| Not backed up | Observability history, caches, the seeded Llunde database |
| Volumes | Local and retained; they stay on their node, so losing a node means restoring to a new one |

Restore steps and the restic job are in the [runbook](runbook.md#restore-data).

## Provider resources

| Name | Value |
| --- | --- |
| Inputs | [`tofu/production.tfvars.json`](../tofu/production.tfvars.json) |
| State | S3 `llunde-pyparser-bucket`, key `tofu-state/infra.tfstate`, `eu-north-1` |
| Credentials | AWS profile; `TF_VAR_hcloud_token`, `CLOUDFLARE_API_TOKEN`, `TF_VAR_platform_mail_recipient` from `secrets/operator.sops.yaml` |
| fredrir-11 | Separate root `tofu/reconciler`, state key `tofu-state/reconciler.tfstate`, applied by hand |

The reconciler plans and applies `tofu/` on a push. By hand:

```sh
tofu -chdir=tofu init -lockfile=readonly -input=false
TF_VAR_hcloud_token="$(sops decrypt --extract '["HCLOUD_TOKEN"]' secrets/operator.sops.yaml)" \
CLOUDFLARE_API_TOKEN="$(sops decrypt --extract '["CLOUDFLARE_API_TOKEN"]' secrets/operator.sops.yaml)" \
TF_VAR_platform_mail_recipient="$(sops decrypt --extract '["PLATFORM_ALERT_RECIPIENT"]' secrets/operator.sops.yaml)" \
tofu -chdir=tofu plan -input=false -var-file=production.tfvars.json
```