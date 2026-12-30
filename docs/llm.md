# Model serving

| Name | Value |
| --- | --- |
| API | `https://llm.fredrir.com/v1`, reachable from the tailnet: DNS `A` record to the tailnet node `llm` (`100.99.249.67`), certificate `llm/llm-fredrir-com` from cert-manager |
| Inside the cluster | `http://litellm.llm.svc.cluster.local:4000/v1` |
| Admin UI | `https://llm.fredrir.com/ui`; login with a personal proxy admin account |
| Gateway | LiteLLM, one replica on `fredrir-04`, 600 s request timeout; [`litellm.yaml`](../platform/components/llm/litellm.yaml), [`gateway.yaml`](../platform/components/llm/gateway.yaml); version in `images.litellm` of `dependencies.json` |
| Database | PostgreSQL on a retained 5 GiB local volume on `fredrir-04`; backed up daily at 00:35 UTC by `platform-backups/llm-database-backup` into the control Restic repository, tags `llm,postgres` |
| Tailnet forwarder | `llm/tailnet`: userspace Tailscale node `llm` with `tag:llm-gateway`, forwarding 443 to Traefik; state in Secret `tailnet-state`. A re-registration changes the address, which is also the `llm_tailnet` record in `tofu/production.tfvars.json` |
| Tailnet access | `macie` and `archie` on 443; [`tailscale/policy.hujson`](../tailscale/policy.hujson) |
| Scaling out | Single replicas throughout; more gateway replicas would want Redis for shared limits and router state |

## Providers

| Provider | Model names | Notes |
| --- | --- | --- |
| Google Agent Platform | `vertex_ai/*` | Project `llunde`, location `global`; service account `litellm@llunde.iam.gserviceaccount.com` with role `projects/llunde/roles/modelGatewayInference`; key in `AGENT_PLATFORM_CREDENTIALS`. Claude there needs the quota `global_online_prediction_requests_per_base_model` |
| DeepSeek | `deepseek/<model>` from [`deepseek-models.yaml`](../platform/components/llm/deepseek-models.yaml), access group `deepseek` | Listed one by one because the `deepseek/*` wildcard expanded to names without the provider prefix (seen on LiteLLM 1.104); `DEEPSEEK_API_KEY` |
| Alibaba Model Studio | `qwencloud/*` | International endpoint `dashscope-intl.aliyuncs.com`; `QWENCLOUD_API_KEY` |
| Mistral | `mistral/*` | `MISTRAL_API_KEY` |
| Kimi Platform | `fredrir-v3` for `kimi-k3.2-flash` | Global endpoint `https://api.moonshot.ai/v1`; `MOONSHOT_API_KEY` |
| NTNU | `fredrir-v2` for `deepseek-ai/DeepSeek-V4.1-Flash-1214`, otherwise `ntnu/<model>` from [`ntnu-models.yaml`](../platform/components/llm/ntnu-models.yaml), access group `ntnu` | `https://llm.hpc.ntnu.no/v1` through the relay `llm/ntnu-egress` on `fredrir-10` (ClusterIP `10.43.0.31`, set as a `hostAliases` entry, so TLS ends in LiteLLM); `NTNU_API_KEY` |
| NTNU GLM `-instant` |  | The GLM chat templates open `<think>` regardless of `enable_thinking`; these entries set `continue_final_message` and [`continuation.py`](../platform/components/llm/continuation.py) appends an empty assistant turn, which renders as `<think></think>` |
| NTNU decisions | `POST /ntnu/v1/systemone` | Pass-through to NTNU `/v1/systemone` |
| Codex | `codex/<model>` from [`codex-models.yaml`](../platform/components/llm/codex-models.yaml), access group `codex` | A second LiteLLM, `llm/codex` ([`codex-litellm.yaml`](../platform/components/llm/codex-litellm.yaml)), on the ChatGPT subscription through the `chatgpt` provider; device-login token in the volume `codex-auth`. It is separate because that provider blocks its process during login. Paused with `replicas: 0` in [`codex.yaml`](../platform/components/llm/codex.yaml) since 2026-12-26 |
| Codex requests |  | [`codex-patch.py`](../platform/components/llm/codex-patch.py), loaded as `sitecustomize`, works around [litellm#34094](https://github.com/BerriAI/litellm/issues/34094) (streaming flag) and wraps string `input`; worth a look on each LiteLLM upgrade |
| Granite | `ibm-granite/granite-docling-258M` | llama.cpp on `fredrir-09`; DocTags output |

`/v1/models` expands the wildcards from the model map in the image. The image copies of that map and the other upstream data are selected with `LITELLM_LOCAL_*`.

## Keys

| Key | Where | Allows |
| --- | --- | --- |
| Master, salt, database, provider keys | `platform/components/llm/*.secret.sops.yaml` |  |
| `fredrir` client key | `client.secret.sops.yaml`; 1Password `op://Dev/LITELLM_API_KEY/credential`; owned by user `fredrir-client` (`internal_user_viewer`), which is what unlocks usage analytics | Everything, including `codex`, `fredrir-v3` and `/ntnu/v1/systemone` |
| Parser key | `platform/projects/llunde-pyparser/llm-gateway.secret.sops.yaml`; the pods read `LITELLM_API_URL` and `LITELLM_API_KEY` from it | Granite, provider wildcards, `deepseek`, `ntnu`; 150 USD per 30 days |

Clients: pi `npm:pi-provider-litellm`, VS Code `vivswan.litellm-vscode-chat`; both discover models from `/model/info`.

```sh
kubectl -n llm port-forward service/litellm 4000:4000
export LITELLM_API_KEY="$(kubectl -n llm get secret litellm-client -o jsonpath='{.data.LITELLM_API_KEY}' | base64 --decode)"
curl --fail https://llm.fredrir.com/v1/models -H "Authorization: Bearer $LITELLM_API_KEY"
kubectl -n platform-backups create job --from=cronjob/llm-database-backup llm-database-backup-manual
```

Set a provider key (`DEEPSEEK_API_KEY`, `QWENCLOUD_API_KEY`, `MISTRAL_API_KEY`, `MOONSHOT_API_KEY`), or a new Agent Platform key:

```sh
pbpaste | tr -d '\n' | jq -Rs . | sops set --value-stdin platform/components/llm/gateway.secret.sops.yaml '["stringData"]["DEEPSEEK_API_KEY"]'
gcloud iam service-accounts keys create key.json --iam-account litellm@llunde.iam.gserviceaccount.com
jq @json key.json | sops set --value-stdin platform/components/llm/gateway.secret.sops.yaml '["stringData"]["AGENT_PLATFORM_CREDENTIALS"]' && rm key.json
```

Re-register the tailnet node:

```sh
ENROLL_TOKEN="$(curl -s -d "client_id=$(sops decrypt --extract '["TAILSCALE_ENROLL_CLIENT_ID"]' secrets/operator.sops.yaml)" -d "client_secret=$(sops decrypt --extract '["TAILSCALE_ENROLL_CLIENT_SECRET"]' secrets/operator.sops.yaml)" https://api.tailscale.com/api/v2/oauth/token | jq -r .access_token)"
curl -s -X POST -H "Authorization: Bearer $ENROLL_TOKEN" https://api.tailscale.com/api/v2/tailnet/-/keys -d '{"capabilities":{"devices":{"create":{"reusable":false,"preauthorized":true,"tags":["tag:llm-gateway"]}}},"expirySeconds":86400}' | jq .key | sops set --value-stdin platform/components/llm/tailnet.secret.sops.yaml '["stringData"]["TS_AUTHKEY"]'
kubectl -n llm rollout restart deploy/tailnet
```

Give the keys their models and limits, with the port-forward open:

```sh
export LITELLM_MASTER_KEY="$(kubectl -n llm get secret litellm -o jsonpath='{.data.LITELLM_MASTER_KEY}' | base64 --decode)"
export CLIENT_KEY="$(sops -d --extract '["stringData"]["LITELLM_API_KEY"]' platform/components/llm/client.secret.sops.yaml)"
export PARSER_KEY="$(sops -d --extract '["stringData"]["LITELLM_API_KEY"]' platform/projects/llunde-pyparser/llm-gateway.secret.sops.yaml)"
export MODELS='["ibm-granite/granite-docling-258M", "vertex_ai/*", "deepseek", "qwencloud/*", "mistral/*", "ntnu"]'
export CLIENT_MODELS="$(jq -c '. + ["codex", "fredrir-v3"]' <<<"$MODELS")"
curl --fail localhost:4000/user/new -H "Authorization: Bearer $LITELLM_MASTER_KEY" -H 'Content-Type: application/json' \
  -d '{"user_id": "fredrir-client", "user_role": "internal_user_viewer", "auto_create_key": false}'
curl --fail localhost:4000/key/update -H "Authorization: Bearer $LITELLM_MASTER_KEY" -H 'Content-Type: application/json' \
  -d "{\"key\": \"$CLIENT_KEY\", \"user_id\": \"fredrir-client\", \"models\": $CLIENT_MODELS, \"max_parallel_requests\": null, \"rpm_limit\": null, \"tpm_limit\": null, \"metadata\": {\"allowed_passthrough_routes\": [\"/ntnu/v1/systemone\"]}}"
curl --fail localhost:4000/key/update -H "Authorization: Bearer $LITELLM_MASTER_KEY" -H 'Content-Type: application/json' \
  -d "{\"key\": \"$PARSER_KEY\", \"models\": $MODELS, \"max_parallel_requests\": null, \"rpm_limit\": null, \"tpm_limit\": null, \"max_budget\": 150, \"budget_duration\": \"30d\"}"
curl --fail -G localhost:4000/key/info --data-urlencode "key=$PARSER_KEY" -H "Authorization: Bearer $LITELLM_MASTER_KEY"
```

Codex device login, and a fresh one:

```sh
kubectl -n llm logs -f deploy/codex | grep -A2 'Sign in'
kubectl -n llm exec deploy/codex -- rm /var/lib/codex/auth.json && kubectl -n llm rollout restart deploy/codex
```