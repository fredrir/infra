# Mail and Gatus

## Alert mail

| Name | Value |
| --- | --- |
| Sender | `alerts@fredrir.com` |
| Recipient | `PLATFORM_ALERT_RECIPIENT` in `secrets/operator.sops.yaml` |
| SMTP | Amazon SES, `email-smtp.eu-north-1.amazonaws.com:587`, STARTTLS |
| SES and IAM | `tofu/platform-mail.tf` and `tofu/modules/platform-mail`, enabled by `platform_mail` in `tofu/production.tfvars.json`: domain identity, three DKIM CNAMEs, IAM user `fredrir-platform-alerts-smtp` allowed to send from the sender to the recipient |
| Credentials | Access keys are made in IAM by hand; the SMTP password is [derived](https://docs.aws.amazon.com/ses/latest/dg/smtp-credentials.html) from the secret key. Copies: operator `PLATFORM_WATCHDOG_SMTP_USERNAME` and `PLATFORM_WATCHDOG_SMTP_PASSWORD`, Gatus `GATUS_SMTP_*`, `platform/components/observability/alertmanager.secret.sops.yaml` |
| Senders | Alertmanager in the cluster; Gatus on `fredrir-06` |
| DNS left alone | Apex, MX, SPF, DMARC and MAIL FROM records of the zone |
| Module test | `tofu test -filter=tests/platform-mail.tftest.hcl` in a copy of `tofu/` initialized with `-backend=false`; `infra operations test-mail-module --provider-directory <workdir>/.terraform/providers` for the mocked apply |

## Gatus

| Name | Value |
| --- | --- |
| Host | `fredrir-06`, outside Kubernetes; playbook `ansible/external.yml` |
| Address | `http://100.86.241.75:8080` on the tailnet |
| Settings | [`config.yaml.j2`](../ansible/roles/gatus/templates/config.yaml.j2); `${NAME}` values from `ansible/roles/gatus/files/secrets.sops.yaml`, decrypted at start with the [host key](secrets.md#host-scoped-secrets) |
| Service | `gatus.service`: `DynamicUser`, SQLite `/var/lib/gatus/gatus.db`, `MemoryMax=256M` |
| Checks | `applications`: one HTTP check a minute per public address; `reconciliation`: `production` is on `main`; heartbeats from each backup (26 h), verification (2 h) and apply (26 h) |
| Heartbeat | `POST /api/v1/endpoints/<group>_<name>/external?success=true` with the endpoint's Bearer token |
| Watched by | Cluster Prometheus scrapes `/metrics`; `IndependentMonitorDown` after 10 minutes |

```sh
uv run --frozen --group ci ansible-playbook ansible/external.yml --limit fredrir-06
sops ansible/roles/gatus/files/secrets.sops.yaml
ssh -o HostKeyAlias=fredrir-06 root@100.86.241.75 systemctl status gatus --no-pager
curl --fail http://100.86.241.75:8080/health
```