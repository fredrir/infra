# Runbook

```sh
kubectl get nodes -o wide
flux get kustomizations --all-namespaces
flux get helmreleases --all-namespaces
kubectl get pods --all-namespaces
ssh root@fredrir-11 journalctl -u infra-reconcile-apply.service -n 50 --no-pager
infra reconcile status
```

## What a push to main starts

| Step | Where | What |
| --- | --- | --- |
| 1 | GitHub, [`reconcile.yml`](../.github/workflows/reconcile.yml) | Builds the CLI, runs the checks, builds the images in `images/catalog.yaml` whose inputs changed, and commits their new digests to `main` as `Pin rebuilt images` (`infra ci pin-images`) |
| 2 | `fredrir-11`, every 30 s | Sees the new tip, clones `main`, builds `infra` and runs `infra reconcile apply`: plan, OpenTofu, host playbooks, publish `production`, Kubernetes, monitor, verify. It does not wait for step 1 |
| 3 | Cluster | Flux reconciles from `production` |
| 4 | GitHub, [`ci-release.yml`](../.github/workflows/ci-release.yml) | After step 1 succeeds, moves the tag `ci-v1` to the commit |
| Hourly | `fredrir-11` | Verifies `production` against what is live; a difference queues one full apply of `main` |

A commit that touches only `*.md` at the root or `docs/**/*.md` starts neither the workflow nor an apply.
A push in a project repository builds its images and asks [`deploy.yml`](../.github/workflows/deploy.yml) to commit the digest to `main`, which enters at step 2.

## Workflows

| Workflow | Starts on | Does |
| --- | --- | --- |
| `reconcile.yml` (Reconcile infrastructure) | Push to `main`, pull request | Calls `infra-cli.yml`, `check.yml`, on pull requests `reconcile-job.yml`, on pushes `images.yml` and then the `pin` job |
| `infra-cli.yml` | Called | `go build ./cmd/infra`, uploaded as an artifact for the other jobs |
| `check.yml` | Called | `check`: Bazel tests with the remote cache; `alerts`: promtool cases for the object store alerts |
| `reconcile-job.yml` (Plan infrastructure) | Called on pull requests | `infra ci validate` and `infra reconcile plan` in the environment `infrastructure-plan`; the plan lands in the job summary. A fork gets validation and no live plan |
| `images.yml` | Called on pushes; Mondays 04:00 UTC; manual | Builds catalog images whose inputs changed, all of them on the schedule or a manual run |
| `build-image.yml` | Called | Dagger build, smoke test, push, tag, deploy request, Trivy report |
| `deploy.yml` | Dispatched by `build-image.yml` | On `deploy-amd64`: writes the digest into the project and pushes to `main` |
| `ci-release.yml` (Release shared CI) | Reconcile infrastructure finished on a push to `main` | Moves `ci-v1` |
| `dependencies.yml` | Renovate pull request that changes `dependencies.json` | `infra deps sync`, committed to the pull request |
| `project-ci.yml`, `project-images.yml`, `project-dependencies.yml` | Called by project repositories at `@ci-v1` | Project checks, image builds, the runtime dependency image; the CLI comes from `infra-cli.yml` |
| `rust-ci.yml`, `rust-auto-tag.yml`, `rust-release.yml`, `packages-publish.yml` | Called by Rust projects and `fredrir/packages` | [Rust projects](platform.md#rust-projects) |
| `bazel-cache-filter.yml` | Changes under `platform/components/bazel-cache` | bazel-remote behind the shipped nginx configuration |
| `s3-filter.yml` | Changes to the S3 filter, its test or `images/caddy` | The shipped Caddyfile against allowed and refused requests |
| `cache-writer-cleanup.yml` | Every 15 minutes; manual | Removes tailnet nodes tagged `tag:ci-bazel-writer` that are over an hour old |

## When something is red

| Symptom | Look at |
| --- | --- |
| Red check on a commit or pull request | The Reconcile infrastructure run: `check` (Bazel test log), `alerts`, `reconcile / plan`, one `images` job per image |
| Pushed, nothing happened | `ssh root@fredrir-11 journalctl -u infra-reconcile-apply.service`; `jq . /var/lib/infra-apply/ledger.json` there; `infra reconcile status` |
| Apply failed | The journal names the stage; full log in `s3://llunde-pyparser-bucket/reconciliation/production/runs/`; Gatus group `reconciliation` |
| Applied, cluster unchanged | `git ls-remote origin production`; `flux get kustomizations -A`; `flux logs --level=error` |
| Mail from Gatus or Alertmanager | [Mail](mail.md); Gatus at `http://100.86.241.75:8080` on the tailnet |
| `ci-v1` did not move | The Release shared CI run; it moves after a successful Reconcile infrastructure run on `main` |
| Renovate pull request without synced files | `Dependencies` run in `startup_failure`: the repository Actions policy `dependencies-pull-request-target` allows `pull_request_target` for that workflow; `gh api repos/fredrir/infra/actions/policies -H 'X-GitHub-Api-Version: 2026-03-10'` |
| Project image built, not deployed | The Deploy run in `fredrir/infra`; then the rows above |
| Jobs queued on a scale set | [Missing ARC listener](#runners) |
| New pods stuck in `Init:0/1` | [Egress gate](#egress-gate) |
| Verification reports a difference | `ssh root@fredrir-11 journalctl -u infra-reconcile-verify.service`; the report under `runs/` lists each difference |

## Reconciler host (fredrir-11)

| Name | Value |
| --- | --- |
| Host | `fredrir-11`, inventory group `reconcilers`, tailnet `tag:infra-reconciler`; root SSH to every managed host |
| Provisioning | `tofu/reconciler` and `ansible/reconciler.yml`, both run by hand; a reconciliation leaves its own host alone |
| Wrapper | `/usr/local/libexec/infra-reconcile`: builds `./cmd/infra` from the tip of `main` into the unit's cache when the tip moved, then runs `infra reconcile run …`. With GitHub unreachable it runs the last build |
| Apply | `infra-reconcile-apply.timer` (`*:*:0/30`) and `.service`, user `infra-apply`; state `/var/lib/infra-apply`, cache `/var/cache/infra-apply` |
| Verify | `infra-reconcile-verify.timer` (hourly) and `.service`, user `infra-verify`; state `/var/lib/infra-verify`, cache `/var/cache/infra-verify` |
| `/usr/local/bin/infra` | Symlink to the apply unit's build |
| Settings | `/etc/infra-reconcile/apply.json`, `verify.json`, from `ansible/roles/reconciler/defaults/main.yml` |
| Credentials | `ansible/roles/reconciler/files/credentials.sops.yaml`, maps `apply` and `verify`; each unit decrypts its own map into its runtime directory with the host age key |
| Shared | `/var/lib/infra-reconcile`: `lock` (one unit at a time), `requests/apply.json`, `repairs/repair.json` |
| Remote state | `s3://llunde-pyparser-bucket/reconciliation/production/`: `status.json`, `lock.json` (lease across machines), `runs/<utc>-<apply\|verify>-<rev12>/report.json` and `log.txt.zst` |
| Heartbeats | Gatus `reconciliation` group: `apply`, `verification`, and `production-on-main` |
| Publishing | GitHub App `fredrir-infra-publisher` (`build/publisher.json`) pushes the applied revision to `production` |
| Other Apps | Runner App for registration tokens (`reconciler_apply.runner`), observer App for read access during verification (`reconciler_verify.observer`) |
| SSH | Identity `/etc/infra-reconcile/ssh/id_ed25519`, generated on the host; public half `ansible/files/reconciliation.pub`; host keys `ansible/files/reconciliation_known_hosts` |
| Cluster API | `https://<fredrir-07 tailnet address>:6443`, CA `ansible/roles/reconciler/files/kubernetes-ca.crt` |

| Apply behaviour | Value |
| --- | --- |
| Runs when | `main` has a new tip; an earlier attempt is due for retry; `requests/apply.json` is new; a repair names the current tip (once per revision per 6 hours); otherwise a readiness check every 24 hours |
| Selection | The diff against the last applied revision decides which of OpenTofu, host playbooks and Kubernetes run; `--full` runs all |
| Retries | Checkout, build, tools and credentials failures retry with a backoff up to 30 minutes; a failed apply waits for a new commit, a repair or a request |
| Failed rollouts | A Kustomization, HelmRelease, Deployment or Job that its controller reports as failed for two minutes ends the wait; one that is still moving gets 20 minutes |
| Hourly verification | Stops when `main` moves, so the apply gets the host lock |
| Volatile hosts | `ansible/volatile.yml` runs after the rest; its failure is recorded as `volatile_failure` and does not fail the apply |

```sh
ssh root@fredrir-11 systemctl list-timers 'infra-reconcile-*' --no-pager
ssh root@fredrir-11 journalctl -u infra-reconcile-apply.service -u infra-reconcile-verify.service -n 50 --no-pager
ssh root@fredrir-11 'infra reconcile run request --full && systemctl start infra-reconcile-apply.service'
ssh root@fredrir-11 systemctl start infra-reconcile-verify.service
ssh root@fredrir-11 systemctl disable --now infra-reconcile-apply.timer
ssh root@fredrir-11 systemctl clean --what=cache infra-reconcile-apply.service infra-reconcile-verify.service
aws s3 ls s3://llunde-pyparser-bucket/reconciliation/production/runs/ | tail -n 5
```

The one command an administrator runs for this host, after changing the wrapper, the units, the role or the credentials:

```sh
cd ansible && ansible-playbook reconciler.yml --limit fredrir-11
```

`--tags host_key,reconciler_credentials` installs only the credentials; `--tags host_key,ssh_identity` prints the host's age recipient and SSH public key.

| Operation | Steps |
| --- | --- |
| Apply from a workstation | `PUBLISHER_APP_PRIVATE_KEY_FILE=<key file> infra reconcile apply [--full]`, with the provider variables of a [plan](platform.md#provider-resources) and a kubeconfig; the key is `["apply"]["publisher-app-key"]` in the credentials file, and the CLI deletes the file once read |
| Plan locally | `infra reconcile plan --base BASE_SHA` |
| Set a credential | `jq -Rs 'rtrimstr("\n")' < VALUE \| sops set --value-stdin ansible/roles/reconciler/files/credentials.sops.yaml '["apply"]["NAME"]'`, then the administrator command |
| Rebuild the host | `tofu -chdir=tofu/reconciler apply`; enroll; `ansible-playbook reconciler.yml --tags host_key,ssh_identity`; put the recipient in `.sops.yaml` as `fredrir-11` and the public key in `ansible/files/reconciliation.pub`; `sops updatekeys -y` on the credentials file; the administrator command |
| Stale lock after a killed run | The S3 lease expires after 10 minutes on its own. The OpenTofu lock of a killed `tofu apply` stays: `tofu -chdir=tofu force-unlock ID`, with the ID from the journal |

| Credential | Source |
| --- | --- |
| `aws-access-key-id`, `aws-secret-access-key`, `cloudflare-api-token` | `tofu -chdir=tofu/reconciler output -raw apply_…` or `verify_…` |
| `hcloud-token` | Fleet Hetzner project: read/write for `apply`, read for `verify` |
| `kubernetes-token` | `flux-system/infrastructure-apply-token`, `flux-system/infrastructure-verify-credentials` |
| `runner-app-key`, `publisher-app-key`, `observer-app-key` | Private key of each GitHub App |
| `gatus-token` | Same value as `GATUS_TOKEN_RECONCILIATION_APPLY` or `…_VERIFICATION` in `ansible/roles/gatus/files/secrets.sops.yaml` |
| `platform-mail-recipient` | The alert recipient |

Pull request plans use the GitHub environment `infrastructure-plan`: `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `CLOUDFLARE_API_TOKEN`, `HCLOUD_TOKEN`, `KUBE_CONFIG`, `PLATFORM_MAIL_RECIPIENT`, set with `gh secret set NAME --env infrastructure-plan`.
The identities behind them are in `tofu/reconciliation.tf` and `platform/components/policy/reconciliation.yaml`.

## Hosts

```sh
export ANSIBLE_CONFIG=ansible/ansible.cfg
uv run --frozen --group ci ansible-playbook ansible/site.yml --limit fredrir-NN
uv run --frozen --group ci ansible-playbook ansible/k3s.yml --limit fredrir-NN -e k3s_registration_server=fredrir-08
uv run --frozen --group ci ansible-playbook ansible/maintenance.yml
```

| Playbook | Hosts | Configures |
| --- | --- | --- |
| `site.yml` | `ubuntu` without `volatile` | `baseline.yml`, `firewall.yml`, `k3s.yml` |
| `transport.yml` | Cluster nodes | Tailscale on enrolled hosts |
| `ci-runtimes.yml` | Agents | gVisor and Kata |
| `build-vms.yml`, `build-runners.yml` | `fredrir-09`, `infra-build-09` | Build VM, Dagger engines, runner listeners |
| `control-backup.yml` | `fredrir-07` | Control-plane backup timer |
| `external.yml` | `fredrir-06` | Gatus |
| `volatile.yml` | `fredrir-10` | Everything for the volatile worker |
| `reconcile.yml` |  | The list a reconciliation runs |
| `maintenance.yml` | Cluster nodes, one at a time | OS updates and reboots |
| `reconciler.yml` | `fredrir-11` | By hand, see above |

Hosts that run `infra` (`fredrir-07`, the build VM) get it from the `infra_binary` role, which builds the CLI on the controller from the checkout the play runs from.
`tailscale/policy.hujson` is the tailnet policy of record; no workflow or command here applies it, so a change is pasted into the admin console or sent with the policy OAuth client.

### Add a node

| Step | Command or file |
| --- | --- |
| Machine | Hetzner: `tofu/production.tfvars.json`; anything else: a machine reachable over SSH |
| CLI on the machine | `GOOS=linux go build -o infra ./cmd/infra`, copied to `/usr/local/bin/infra` |
| Tailscale key | `infra operations enrollment create-deliver --node fredrir-NN --role control\|worker\|volatile --host <ssh alias>`, with `TAILSCALE_ENROLL_CLIENT_ID` and `TAILSCALE_ENROLL_CLIENT_SECRET` from `secrets/operator.sops.yaml` |
| Enroll | `ansible/tailscale-bootstrap.yml` with a one-host inventory, as below |
| Inventory | Host entry with `tailscale_ip` in `ansible/inventory/production.yml`; host key in `ansible/files/reconciliation_known_hosts` and your own `known_hosts` |
| Admission | Node name in `node-registration` in `platform/components/policy/nodes.yaml` |
| Converge | Push; or `ansible/site.yml --limit fredrir-NN` |

```sh
inventory=$(mktemp)
printf 'tailscale_bootstrap:\n  hosts:\n    fredrir-NN:\n      ansible_host: <ssh alias>\n      ansible_user: ubuntu\n' > "$inventory"
ansible-playbook -i "$inventory" ansible/tailscale-bootstrap.yml \
  -e '{"platform_tailscale_bootstrap_tags": ["tag:platform-worker"], "platform_tailscale_auth_key_file": "/run/secrets/tailscale-auth-key", "platform_architecture": "amd64"}'
```

## Runners

| Pool | Where | Used by |
| --- | --- | --- |
| `deploy-amd64` | ARC scale set, `platform/components/runners/infra`; prefers the shared workers, tolerates `fredrir-10` | `deploy.yml` |
| `rust-pr-amd64`, `rust-amd64`, `rust-tag-amd64`, `rust-release-amd64` | ARC scale sets, `platform/components/runners/rust`, gVisor | Rust workflows |
| `dagger-amd64`, `infra-trusted` | Listeners on the VM `infra-build-09` on `fredrir-09`; counts per repository in [`build/runners.json`](../build/runners.json) | Image and package builds on `main`, when the repository variable `INFRA_VM_POOL_QUALIFIED` is `true`; otherwise `ubuntu-24.04` |
| GitHub-hosted |  | Everything else |

| Build VM | Value |
| --- | --- |
| Size, reservations, limits | `build_vm_hosts` and `build_engines` in the inventory; roles `build_vm`, `build_engine`, `build_runner` |
| Engines | One `infra-dagger-<repository>` engine and cache volume per repository |
| Job slots | `build_runner_job_slots` jobs at a time across all listeners; `infra-runner-admission.socket` hands out the slots, state in `/run/infra-runner-admission` |
| Runner upgrade | `hosts.actions-runner` in `dependencies.json`; the play drains a listener (up to `build_runner_drain_minutes`) before replacing it |
| Pause the pool | Set `INFRA_VM_POOL_QUALIFIED` to `false` in the repositories of `build/runners.json`; jobs go to hosted runners |
| Registration | GitHub App `fredrir-infra-runners`; credentials in the ARC namespaces and the reconciler's `apply` map |

Missing ARC listener: jobs for one label stay queued, the `AutoscalingRunnerSet` is `Pending` and the controller logs `waiting for the running and pending runners to finish`.

```sh
kubectl -n <namespace> get ephemeralrunnersets
kubectl -n <namespace> patch ephemeralrunnerset <name> --type=merge -p '{"spec":{"replicas":0}}'
```

The Rust workflow takes `build-output-cache: false` to skip the `target/` archive and keep sccache; `nsql` sets it because refreshing the archive cost more than it saved.

## Bazel cache

| Name | Value |
| --- | --- |
| Server | bazel-remote, StatefulSet `bazel-cache/bazel-cache` on `fredrir-09`; 60 GiB LRU on an 80 Gi volume; losing it costs speed |
| Ports | On `fredrir-09`'s tailnet address `100.87.168.66`, through the nginx `filter` container: 9092 read, 9093 read and write, 9095 health |
| Tailnet | `tag:ci-bazel-reader`, Macie and Archie reach 9092; `tag:ci-bazel-writer` reaches 9092 and 9093 |
| CI access | Action [`bazel-cache`](../.github/actions/bazel-cache/action.yml) joins the tailnet as an ephemeral node; pushes to `main` write, pull requests read; without the cache the build runs uncached |
| Identities | `tailscale/federated-identities.json`; each client ID is in the repository variable the entry names |
| Writer cleanup | `cache-writer-cleanup.yml`, OAuth client `bazel-cache-writer-cleanup` in `TAILSCALE_CACHE_CLEANUP_CLIENT_ID` and `TAILSCALE_CACHE_CLEANUP_CLIENT_SECRET`; a manual run previews, `-f apply=true` deletes |
| Filter | [`nginx.conf`](../platform/components/bazel-cache/nginx.conf); tested by `bazel-cache-filter.yml` |

| Operation | Steps |
| --- | --- |
| Wipe | `kubectl -n bazel-cache scale statefulset/bazel-cache --replicas=0`; delete PVC `data-bazel-cache-0` and its PV; scale to 1 |
| Resize | `--max_size` and the PVC request in `platform/components/bazel-cache/bazel-cache.yaml`; today 60 of 80 |

## Egress gate

Pods in the CI and project namespaces get an init container, `netpol-gate`, that waits until the namespace's NetworkPolicy is in effect: it probes a canary on an allowed and a refused port.
It exists because kube-router applies policies a moment after a pod starts; [k3s#14711](https://github.com/k3s-io/k3s/issues/14711) tracks the flag that would make it unnecessary.

| Name | Value |
| --- | --- |
| Policies | `platform/components/policy/netpol-gate.yaml` |
| Canary | StatefulSet `canary` in `netpol-canary`, Services `10.43.0.21` and `10.43.0.22`; `platform/components/netpol-gate` |
| Stuck pod | `kubectl -n <namespace> logs <pod> -c netpol-gate`; `kubectl -n netpol-canary get pods -o wide` |
| Bypass | `flux suspend kustomization platform-policy`; `kubectl delete mutatingadmissionpolicybinding netpol-gate`; `kubectl delete validatingadmissionpolicybinding netpol-gate`; resume when fixed |
| Image | `ghcr.io/fredrir/netpol-gate`, from `images/netpol-gate` and `cmd/netpol-gate` |

## Object store

| Name | Value |
| --- | --- |
| Cells | `seaweedfs-hel1` on `fredrir-04`: CI caches, primary backup repositories. `seaweedfs-nl` on `fredrir-09`: `parser-dataset`, `rif`. Namespace `object-store`; one `weed server` per cell, no replication between them |
| Endpoint | `https://seaweedfs-<cell>.object-store.svc.cluster.local:8333`, region `<cell>` |
| Ports | 8333 S3 over TLS, through the `s3-filter` container; 9327 and 9328 metrics |
| Buckets | [`buckets.yaml`](../platform/components/object-store/buckets.yaml) with quotas; CronJob `object-store-provisioner` creates and corrects them hourly and deletes nothing |
| Identities | `<cell>-identities.json`; credentials in `<cell>-identities.secret.sops.yaml` |
| CA | `platform/components/object-store-trust/ca.crt`; also baked into the Rust runner and backup tools images at `/usr/local/share/object-store/ca.crt`; key in `pki/ca.sops.yaml` |
| Certificates expire | 2029-09-26; alert `ObjectStoreCertificateExpiring` from 2029-08-27 |
| S3 filter | Caddy with [`s3-filter.caddyfile`](../platform/components/object-store/s3-filter.caddyfile): ends TLS and passes reads, object writes and multipart steps; bucket configuration passes for the provisioner's key. It is there because SeaweedFS authorized some bucket-level requests as object writes (seen on 4.47) |
| Metadata replica | `meta-backup` container, PVC `meta-seaweedfs-<cell>-0` |
| Capacity | 1 GiB volumes; `-volume.max` 76 on `hel1`, 200 on `nl`; the sum of quotas times 1.3 fits within that |
| Alerts | `ObjectStore*` and `ParserDatasetShrinking` in [`monitoring.yaml`](../platform/components/object-store/monitoring.yaml); their promtool cases in `internal/policy/testdata/object-store-alerts.yaml` |
| Logs | stderr |

| Operation | Steps |
| --- | --- |
| Add a bucket | Entry in `buckets.yaml`; push; or `kubectl -n object-store create job --from=cronjob/object-store-provisioner provision-now` |
| Add an identity | Entry in `<cell>-identities.json`, credentials with `sops set` as below; push |
| Rotate a credential | `sops set` the cell credential and its consumer copy; push; `kubectl -n object-store rollout restart statefulset/seaweedfs-<cell>` |
| Volume slots near the limit | `volume.list` in `weed shell` shows what holds them; lower a cache quota or raise `-volume.max` within the PVC |
| Failed provisioner run | `kubectl -n object-store logs job/<job>` |
| Reissue certificates | With the CA key: two leaves per cell, `<cell>-s3.crt` (SAN `seaweedfs-<cell>.object-store.svc` and `.svc.cluster.local`, serverAuth) and `<cell>-internal.crt` (SAN `localhost`, `127.0.0.1`, serverAuth and clientAuth); replace `pki/<cell>-*.crt` and the key values; move the alert date |

```sh
openssl rand -hex 10 | tr a-f A-F | jq -R . | sops set --value-stdin platform/components/object-store/hel1-identities.secret.sops.yaml '["stringData"]["NAME_ACCESS_KEY_ID"]'
openssl rand -hex 32 | jq -R . | sops set --value-stdin platform/components/object-store/hel1-identities.secret.sops.yaml '["stringData"]["NAME_SECRET_ACCESS_KEY"]'
kubectl -n object-store exec -i seaweedfs-hel1-0 -c server -- /usr/bin/weed shell -master=127.0.0.1:9333 <<<'s3.bucket.list'
```

Remove a cache bucket whose versioning or lock drifted, even while it holds locked objects; the provisioner recreates it empty:

```sh
CELL=hel1 BUCKET=ci-nsql-main
kubectl -n object-store exec -i "seaweedfs-$CELL-0" -c server -- /usr/bin/weed shell -master=127.0.0.1:9333 <<EOF
lock
collection.delete -collection=$BUCKET -apply
fs.rm -r /buckets/$BUCKET
unlock
EOF
kubectl -n object-store create job --from=cronjob/object-store-provisioner provision-now
```

Restore the filer store of `seaweedfs-hel1` from its metadata replica:

```sh
image=$(jq -r '.images.seaweedfs | "\(.name):\(.version)@\(.digest)"' dependencies.json)
kubectl -n object-store scale statefulset/seaweedfs-hel1 --replicas=0
kubectl -n object-store wait --for=delete pod/seaweedfs-hel1-0 --timeout=180s
kubectl -n object-store apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata: {name: meta-restore}
spec:
  restartPolicy: Never
  nodeSelector: {kubernetes.io/hostname: fredrir-04}
  securityContext: {runAsNonRoot: true, runAsUser: 1000, runAsGroup: 1000, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: restore
      image: $image
      command: [/bin/sh, -c, "mv /data/filerldb /data/filerldb.corrupt && cp -a /meta/filerldb /data/filerldb"]
      securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
      volumeMounts: [{name: data, mountPath: /data}, {name: meta, mountPath: /meta}]
  volumes:
    - {name: data, persistentVolumeClaim: {claimName: data-seaweedfs-hel1-0}}
    - {name: meta, persistentVolumeClaim: {claimName: meta-seaweedfs-hel1-0}}
EOF
kubectl -n object-store wait --for=jsonpath='{.status.phase}'=Succeeded pod/meta-restore --timeout=300s
kubectl -n object-store delete pod meta-restore
kubectl -n object-store scale statefulset/seaweedfs-hel1 --replicas=1
```

## Restore data

| Step | Result |
| --- | --- |
| Stop the old writer | No second writer to the database or media |
| Pick a Restic snapshot | `restic snapshots` with the project's repository credentials |
| Restore into separate storage | `restic restore`; then `pg_restore`, `mongorestore`, or for the parser dataset `rclone copy /restore/work/source/dataset dataset:parser-dataset --checksum` and `rclone check` |
| Check | Row counts, media hashes, the application itself |
| Point the deployment at it | A commit; Flux health checks pass |
| Resume | One writer; a fresh backup succeeds |

An etcd snapshot restores with the K3s version and server token it was taken with, and holds no application volumes.

Run restic against a primary repository (`llunde-pyparser`, `y`, `portfolio`, `rif`); `ARGS` such as `[snapshots]`, `[check]` or `[init]`:

```sh
NAMESPACE=y JOB=restic-snapshots ARGS='[snapshots]'
IMAGE=$(kubectl -n "$NAMESPACE" get cronjob repository-maintenance -o jsonpath='{.spec.jobTemplate.spec.template.spec.containers[0].image}')
kubectl apply -f - <<EOF
apiVersion: batch/v1
kind: Job
metadata: {name: "$JOB", namespace: "$NAMESPACE"}
spec:
  backoffLimit: 0
  activeDeadlineSeconds: 900
  ttlSecondsAfterFinished: 86400
  template:
    metadata: {labels: {app.kubernetes.io/name: repository-maintenance}}
    spec:
      restartPolicy: Never
      automountServiceAccountToken: false
      priorityClassName: batch
      nodeSelector: {kubernetes.io/hostname: fredrir-09, kubernetes.io/arch: amd64}
      securityContext: {runAsNonRoot: true, runAsUser: 10001, runAsGroup: 10001, seccompProfile: {type: RuntimeDefault}}
      containers:
        - name: restic
          image: $IMAGE
          command: [restic]
          args: $ARGS
          envFrom: [{secretRef: {name: backup-primary-repository}}]
          env:
            - {name: RESTIC_CACERT, value: /usr/local/share/object-store/ca.crt}
            - {name: AWS_DEFAULT_REGION, value: hel1}
            - {name: RESTIC_CACHE_DIR, value: /tmp/cache}
          resources: {requests: {cpu: 100m, memory: 128Mi}, limits: {cpu: '1', memory: 512Mi}}
          securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
          volumeMounts: [{name: tmp, mountPath: /tmp}]
      volumes: [{name: tmp, emptyDir: {sizeLimit: 1Gi}}]
EOF
until kubectl -n "$NAMESPACE" get job "$JOB" -o jsonpath='{.status.succeeded}{.status.failed}' | grep -q .; do sleep 5; done
kubectl -n "$NAMESPACE" logs "job/$JOB"
```

## Volatile worker (fredrir-10)

A VM at NTNU, where NTNU controls the hypervisor and the network. It is in the cluster because `llm.hpc.ntnu.no` answers only from NTNU's network.

| Name | Value |
| --- | --- |
| Inventory | Groups `agent` and `volatile`; playbook `ansible/volatile.yml`; fleet plays skip it |
| Runs | `llm/ntnu-egress` (HAProxy passthrough to `llm.hpc.ntnu.no:443`, ClusterIP `10.43.0.31`), node-exporter, the DNS cache; `deploy-amd64` runners as a fallback |
| Scheduling | Taint `node-restriction.kubernetes.io/volatile=true:NoSchedule`; labels `gvisor`, `volatile`; workloads opt in with a toleration |
| Admission | `platform/components/policy/nodes.yaml`: `node-registration`, `node-flannel-writer`, `node-no-static-pods` |
| Join | A per-node token, `k3s token create --ttl 30m`, deleted after the join |
| Tailnet | `tag:platform-volatile`: 6443 to the control plane; the fleet reaches its 9100, 9253 and 10250; SSH from Macie, Archie and the reconciler |
| Other access | NTNU VPN (`~/ntnu-proxy`, `10.50.0.0/16`) for SSH when the tailnet is down |
| Network path | Direct UDP to the fleet through NTNU's NAT (inbound UDP 41641 on each peer's provider firewall), DERP as fallback; `tailscale ping --c 20 fredrir-07` |
| Data volume | `data_volume_device` in the inventory, ext4 label `infra-data`, mounted at `/srv/data` and bound onto `/var/lib/rancher` and `/var/lib/kubelet`; without it `k3s-agent` stays stopped |
| Metrics | Its own `kubelet-volatile` and `node-exporter-volatile` monitors with sample limits; `namespace` and `pod` arrive as `exported_namespace` and `exported_pod` |
| In a reconciliation | Runs last; an unreachable host is recorded and does not fail the run |
| Remove | Delete it from the inventory groups and `node-registration`; `kubectl delete node fredrir-10`; delete `fredrir-10.node-password.k3s` |

### Flannel and the API cut-off

Every K3s agent holds a certificate that can write any node's flannel annotations, and the admission policy lets a backend value be set once.
While a node's annotations are empty, at registration or after a clear, fredrir-10 could set them first.
So the k3s role stops before clearing or first-setting a fleet node's flannel backend while fredrir-10 is enrolled, and `volatile.yml` enrolls it once every fleet node publishes its WireGuard key.

To clear a node's flannel annotations (backend change, key rotation, node rebuild):

| Step | Command |
| --- | --- |
| Cut fredrir-10 off the API | Remove the 6443 grant of `tag:platform-volatile` in `tailscale/policy.hujson` and apply it, or deauthorize the node in the tailnet |
| Take it out of the cluster | Stop `k3s-agent` on fredrir-10; `kubectl drain fredrir-10`; `kubectl delete node fredrir-10` |
| Run the fleet play | `ansible-playbook ansible/k3s.yml -e volatile_api_cut_off=true` |
| Or clear by hand, on a server | `k3s kubectl annotate node <node> flannel.alpha.coreos.com/backend-type- flannel.alpha.coreos.com/backend-data- flannel.alpha.coreos.com/backend-v6-data-`, then restart `k3s` or `k3s-agent` on `<node>` |
| Bring fredrir-10 back | Restore the grant; join as below |

The backend is `k3s_flannel_backend` in `ansible/roles/k3s/defaults/main.yml`; the WireGuard key is `/var/lib/rancher/k3s/agent/flannel-wireguard.key`.
After a backend change pods keep their old MTU, so restart Deployments and delete StatefulSet and DaemonSet pods one at a time.

### Join or rejoin

| Step | Command |
| --- | --- |
| Volume | Attach the OpenStack volume named by `data_volume_device` |
| Tailscale | [Add a node](#add-a-node) with `--role volatile --host ntnu --sudo` and `tag:platform-volatile` |
| Token | On fredrir-07: `k3s token create --ttl 30m --description fredrir-10`; on fredrir-10: `/etc/rancher/k3s/agent-token`, root `0600` |
| Converge | `ansible-playbook ansible/volatile.yml --limit fredrir-10` |
| Clean up | On fredrir-07: `k3s token delete <id>` |

## Open items

- fredrir-11 runs the previous supervisor until `ansible-playbook reconciler.yml --limit fredrir-11` has been run once; the first apply after it covers everything on `main` since `production`.
- `apply.provenance-token` in `ansible/roles/reconciler/files/credentials.sops.yaml` and `GHCR_PROVENANCE_PAT` in `secrets/operator.sops.yaml` have no reader left.
- GitHub rulesets 23732515 (`infra-v*` tags), 24024709 (`production`) and 24024710 (`production-history`) are live and no longer declared here; 24024710 rejects a forced push to `production`.
- Releases `infra-v0.2.45`, `infra-v0.2.43`, `gh-v2.103.3-infra.1` and `cosign-v3.1.4-infra.1` are kept until every project repository has run on the current workflows.
- Tailscale identities `bazel-cache-cli-writer` and `bazel-cache-release-reader` and the repository variables `TAILSCALE_BAZEL_CACHE_CLI_WRITER_CLIENT_ID` and `TAILSCALE_BAZEL_CACHE_RELEASE_READER_CLIENT_ID` still exist on the Tailscale and GitHub side; nothing here uses them.