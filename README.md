# fredrir/infra

My infrastructure, for my personal projects, services and hobbies.

| To | Do |
| --- | --- |
| Deploy | Commit and push to `main` |
| Upgrade something | Change its version in [`dependencies.json`](dependencies.json), commit and push |
| See what a push starts, or why something is red | [Runbook](docs/runbook.md) |

| Page | Contents |
| --- | --- |
| [Development](docs/development.md) | Tools, local commands, dependencies, `infra dev`, AWS login |
| [Platform](docs/platform.md) | Cluster, shared services, projects, backups, provider resources |
| [Runbook](docs/runbook.md) | Workflows, the reconciler, hosts, runners, caches, object store, recovery |
| [Secrets](docs/secrets.md) | Where each secret lives and how to change it |
| [Model serving](docs/llm.md) | LiteLLM gateway, providers and keys |
| [Mail](docs/mail.md) | Alert mail and the Gatus monitor |
| [Local development](dev/README.md) | Files and suites behind `infra dev` |

## Services

| Address | Project | Purpose |
| --- | --- | --- |
| `fredrir.com` | `fredrir/fredrir` | WiP |
| `grafana.fredrir.com` | infra | Grafana, Prometheus, Loki logs and Tempo traces |
| `llm.fredrir.com` | infra | [LiteLLM gateway](docs/llm.md) and admin UI, reachable from the tailnet |
| `keys.fredrir.com` | infra | Plain text administrative SSH public keys |
| `pkgs.fredrir.com` | [packages](https://github.com/fredrir/packages) | Signed apt, rpm and apk repositories |
| `admin.fredrir.com` | infra | Reserved for a dashboard |
| `fredrir.no` | infra | DNS zone, nothing assigned yet |
| `hansteen.dev` | [portfolio](https://github.com/fredrir/portfolio) | Portfolio |
| `yeeter.no` | [Y](https://github.com/fredrir/Y) | Y |
| `llunde.no` | [llunde-frontend](https://github.com/fredrir/llunde-frontend) | Llunde frontend, WiP |
| `api.llunde.no` | [llunde-backend](https://github.com/fredrir/llunde-backend) | Llunde API, WiP |
| `parser.llunde.no`, `external.llunde.no` | [llunde-pyparser](https://github.com/fredrir/llunde-pyparser) | Parser review and shared media |
| `rif-mirror.fredrir.com` | [rif](https://github.com/fredrir/rif) | Sanity mirror webhook for `rif.no` |

## Nodes

Addresses, groups and per-host settings are in the [Ansible inventory](ansible/inventory/production.yml).

| # | Name | Alias | OS | Owner | Type | Hardware | Location | Price | Role | Availability |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | fredrir-01 | macie | MacOS | fredrir | Macbook Pro, 2026 | M5 pro, 15C CPU, 16C GPU, 24 GB RAM, 1 TB SSD | Trondheim |  | Admin |  |
| 2 | fredrir-02 | archie | Arch Linux | fredrir | Desktop | AMD Ryzen 7 9800X3D, RTX 5070 Ti Gigabyte Gaming OC, Corsair 32 GB DDR5 6000 MHZ CL30 RAM, ASUS TUF GAMING B850-PLUS WIFI, Crucial T710 4 TB SSD | Trondheim |  | Admin |  |
| 3 | fredrir-03 | *undecided* | *undecided* | fredrir | Desktop | AMD 5900X, ASUS B450 TUF GAMING, KINGSTON NV1 2 TB SSD | Trondheim |  | *undecided* | WiP |
| 4 | fredrir-04 | hetzner-one | Ubuntu 26.04 LTS | Hetzner | ccx23 | x86, 4 VCPU, 16 GB RAM, 160 GB Disk | eu-central | 29.90 € / month | K3s worker: object store cell `hel1`, LiteLLM, RIF, Rust CI pools | 24/7 |
| 5 | fredrir-05 | hetzner-two | Ubuntu 26.04 LTS | Hetzner | CPX22 | x86, 2 VCPU, 4 GB RAM, 80 GB Disk | eu-central | 9.99 € / month | K3s control plane and etcd | 24/7 |
| 6 | fredrir-06 | linode-one | Ubuntu 26.04 LTS | Linode | Nanode 1 GB | x86, 1C CPU, 1 GB RAM, 25 GB Disk | SE, Stockholm | 6.25 $ / month | Gatus monitor, outside Kubernetes | 24/7 |
| 7 | fredrir-07 | hetzner-three | Ubuntu 26.04.1 LTS | Hetzner | CX33 | x86, 4 vCPU, 8 GB RAM, 80 GB disk | hel1 | 4.80 € / month | K3s control plane and etcd; control-plane backup | 24/7 |
| 8 | fredrir-08 | hetzner-four | Ubuntu 26.04.1 LTS | Hetzner | CX33 | x86, 4 vCPU, 8 GB RAM, 80 GB disk | hel1 | 4.80 € / month | K3s control plane and etcd | 24/7 |
| 9 | fredrir-09 | one-cloud-one | Ubuntu 26.04 LTS | one.com | Cloud server XXL | x86, 16 vCPU, 32 GB RAM, 800 GB disk | Netherlands | 349 kr / month | K3s worker: project databases, metrics and logs, object store cell `nl`, Bazel cache, build VM `infra-build-09` | 24/7 |
| 10 | fredrir-10 |  | Ubuntu 26.04 LTS | NTNU | sx3.16c64r | x86 Haswell, 16 vCPU, 62 GiB RAM, 40 GB root, up to 512 GB OpenStack volume; no outbound UDP | Trondheim |  | Tainted K3s agent: NTNU egress relay, fallback for deploy runners | 24/7; volatile |
| 11 | fredrir-11 |  | Ubuntu 26.04 LTS | Hetzner | CX33 | x86, 4 vCPU, 8 GB RAM, 80 GB disk | hel1 |  | [Reconciler](docs/runbook.md#reconciler-host-fredrir-11), in its own Hetzner project | 24/7 |