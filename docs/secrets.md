# Secrets

SOPS with age. Recipients are in [`.sops.yaml`](../.sops.yaml), with creation rules for some paths; a new file elsewhere under `platform/` takes Macie, Archie and Flux through `--age`.

| Recipient | Key | Private key |
| --- | --- | --- |
| Macie | `age1wflp6cynwm97wndq5zxmpaxwz59h62a7dku8qdyue5zm9g4djfnqwj9n0m` | `~/.config/age/keys.txt` |
| Archie | `age1mxszcn7gs8gnvhpq8ku748szqe8u6raferefg986slu83r3zkcmswe29zs` | `~/.config/age/keys.txt` |
| Flux | `age1eva47ddzjgmvrzjd8mxm7h0n6vvamw5xp94aqvlm2d3yf3uvracqypxu7x` | Secret `flux-system/sops-age` |
| `fredrir-06`, `fredrir-07`, `fredrir-11` | Anchors of the same name | `/etc/age/host.key` on the host |

```sh
export SOPS_AGE_KEY_FILE="$HOME/.config/age/keys.txt"   # .envrc sets it
sops secrets/operator.sops.yaml
sops platform/projects/<project>/<name>.secret.sops.yaml
jq -Rs 'rtrimstr("\n")' < VALUE | sops set --value-stdin <file> '["KEY"]'
sops decrypt --extract '["KEY"]' <file>
sops encrypt -i --age "$MACIE,$ARCHIE,$FLUX" --encrypted-regex '^(data|stringData)$' platform/projects/<project>/<name>.secret.sops.yaml
```

## Where things are

| Secret | Location | Readable by |
| --- | --- | --- |
| Provider APIs, runner App, mail, package signing, enrollment | `secrets/operator.sops.yaml` | Macie, Archie |
| Cluster runtime secrets | `platform/**/*.secret.sops.yaml` | Macie, Archie, Flux |
| Reconciler credentials | `ansible/roles/reconciler/files/credentials.sops.yaml`, maps `apply` and `verify`; [sources](runbook.md#reconciler-host-fredrir-11) | Macie, Archie, `fredrir-11` |
| Pull request plans | GitHub environment `infrastructure-plan` | The plan job |
| Gatus | `ansible/roles/gatus/files/secrets.sops.yaml` | Macie, Archie, `fredrir-06` |
| Control-plane backup | `ansible/roles/control_backup/files/control.sops.yaml`; cluster copy `platform/components/backups/backup.secret.sops.yaml` | Macie, Archie, `fredrir-07` |
| Object store | `platform/components/object-store/<cell>.secret.sops.yaml` (JWT, SSE key, TLS keys), `<cell>-identities.secret.sops.yaml` (S3 credentials), `restic.secret.sops.yaml` (primary backup credentials; consumer copies `platform/projects/<project>/backup-primary.secret.sops.yaml`) | Macie, Archie, Flux |
| Object store CA key | `platform/components/object-store/pki/ca.sops.yaml` | Macie, Archie |
| Build cache keys | `platform/components/runners/<project>/sccache-*.secret.sops.yaml`, `platform/components/object-store/ci/<project>.secret.sops.yaml` | Macie, Archie, Flux |
| Certificate DNS token | `platform/components/cert-manager/cloudflare.secret.sops.yaml`; Cloudflare account token `cert-manager-dns01` | Macie, Archie, Flux |
| Model gateway | `platform/components/llm/*.secret.sops.yaml`; [keys](llm.md) | Macie, Archie, Flux |
| K3s join tokens | `/etc/rancher/k3s/server-token`, `agent-token` on the hosts |  |
| Application environments | Each project's Doppler configuration |  |
| Release publishing | No stored tokens: crates.io trusted publishing and octo-sts |  |
| Recovery archives | `.infra/` on Macie, copies on Archie |  |
| Older files | `secrets/*.yaml` other than `operator.sops.yaml`, encrypted to `admin`, `llunde-01` and `llunde-parser`; nothing in the tree reads them |  |

| Field in `secrets/operator.sops.yaml` | Used for |
| --- | --- |
| `HCLOUD_TOKEN`, `CLOUDFLARE_API_TOKEN`, `PLATFORM_ALERT_RECIPIENT` | Fleet OpenTofu; [command](platform.md#provider-resources) |
| `HETZNER_RECONCILER_ADMIN` (as `TF_VAR_reconciler_hcloud_token`), `CLOUDFLARE_OPENTOFU_ROOT` (as `CLOUDFLARE_API_TOKEN`) | `tofu/reconciler` |
| `HETZNER_RECONCILIATION_VERIFY` | Copy of the reconciler's `verify.hcloud-token` |
| `TAILSCALE_ENROLL_CLIENT_ID`, `TAILSCALE_ENROLL_CLIENT_SECRET` | Node enrollment; owner tag `tag:platform-enrollment` |
| `TAILSCALE_POLICY_CLIENT_ID`, `TAILSCALE_POLICY_CLIENT_SECRET` | Tailnet policy and device inventory |
| `ARC_GITHUB_APP_ID`, `ARC_GITHUB_APP_INSTALLATION_ID`, `ARC_GITHUB_APP_PRIVATE_KEY` | Runner App; read by `infra onboard-rust` |
| `PACKAGES_GPG_KEY`, `PACKAGES_APK_KEY`, `AUR_SSH_KEY` | Package signing and AUR; also in `fredrir/packages` environment `publish` |
| `PLATFORM_WATCHDOG_SMTP_USERNAME`, `PLATFORM_WATCHDOG_SMTP_PASSWORD` | [Alert mail](mail.md) |
| `GHCR_READ_PACKAGES_TOKEN` | Classic `read:packages` token for private image checks |
| `LINODE_TOKEN` | `fredrir-06`'s provider |

## Host-scoped secrets

Three services decrypt on their host with a key that was generated there by the `host_secrets` role and has not left it.

| Unit | Host | File | How it reaches the process |
| --- | --- | --- | --- |
| `platform-control-backup.service` | `fredrir-07` | `ansible/roles/control_backup/files/control.sops.yaml` | `sops exec-env` |
| `gatus.service` | `fredrir-06` | `ansible/roles/gatus/files/secrets.sops.yaml` | `ExecStartPre` writes an `EnvironmentFile`, removed after start |
| `infra-reconcile-apply.service`, `infra-reconcile-verify.service` | `fredrir-11` | `ansible/roles/reconciler/files/credentials.sops.yaml` | `ExecStartPre` decrypts the unit's own map into its runtime directory |

| Enroll a host, or replace a lost key | Command |
| --- | --- |
| Read the recipient | `ssh root@<host> age-keygen -y /etc/age/host.key`; a missing key is generated on the next play |
| Declare it | The host's anchor in `.sops.yaml` and its creation rule |
| Re-encrypt | `sops updatekeys -y ansible/roles/<role>/files/<file>.sops.yaml` |
| Apply | Push; for `fredrir-11` the [administrator command](runbook.md#reconciler-host-fredrir-11) |

## Values that live in two places

| Credential | Copies |
| --- | --- |
| Heartbeat tokens | Gatus `GATUS_TOKEN_BACKUPS_<NAME>`, `GATUS_TOKEN_RECONCILIATION_APPLY`, `…_VERIFICATION`; the producer's `BACKUP_HEARTBEAT_TOKEN` (`control.sops.yaml`, `platform/components/backups`, `platform/projects/{llunde-pyparser,y,portfolio,rif}`) or the reconciler's `gatus-token` |
| SMTP | Gatus `GATUS_SMTP_*`; `platform/components/observability/alertmanager.secret.sops.yaml`; operator `PLATFORM_WATCHDOG_SMTP_*` |
| Control backup access key and password | `control.sops.yaml` and `platform/components/backups/backup.secret.sops.yaml`: `AWS_*`, `RESTIC_PASSWORD` |
| Primary repository key | `platform/components/object-store/restic.secret.sops.yaml` `RESTIC_<PROJECT>_*` and the project's `backup-primary.secret.sops.yaml` `AWS_*`; restart `seaweedfs-hel1` after a change |
| Runner App key | Reconciler `apply.runner-app-key`; operator `ARC_GITHUB_APP_PRIVATE_KEY`; `github-app.secret.sops.yaml` in `platform/components/runners/{infra,nsql,packages}` |
| Fleet Hetzner tokens | Reconciler `apply.hcloud-token` with operator `HCLOUD_TOKEN`; `verify.hcloud-token` with `HETZNER_RECONCILIATION_VERIFY` |
| Plan credentials | GitHub `infrastructure-plan`: AWS pair from `/automation/infra-reconciliation-plan`, Cloudflare and Hetzner read tokens, kubeconfig for `flux-system/infrastructure-plan` |
| Kubernetes tokens | Token Secrets in `flux-system` from `platform/components/policy/reconciliation.yaml`; copies in the plan kubeconfig and the reconciler maps. Deleting a Secret and reconciling `platform-policy` issues a new token |

Notes for a rotation:

- IAM access keys (`fredrir-platform-alerts-smtp`, `platform-restic-control`) are made outside OpenTofu; a user holds two, so the old one can stay until the new one works. SMTP passwords are [derived](https://docs.aws.amazon.com/ses/latest/dg/smtp-credentials.html) from the secret key.
- `restic key add` and `restic key remove` change the password that unlocks a repository; the data key stays.
- Reconciler keys from `tofu/reconciler` rotate with `tofu -chdir=tofu/reconciler apply -replace=aws_iam_access_key.verify` (or `cloudflare_account_token.verify`).
- To retire a recipient: remove its anchor, `sops rotate -i --rm-age <recipient> <file>` per file, and rotate the values it could read. `go test ./internal/repolint` reports a file still encrypted to a key that `.sops.yaml` no longer lists.

## Open items

- `apply.provenance-token` in the reconciler credentials and `GHCR_PROVENANCE_PAT` in `secrets/operator.sops.yaml` have no reader left.