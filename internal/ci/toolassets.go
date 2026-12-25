package ci

var ToolAssets = map[string]ToolAsset{
	"actionlint": {URL: "https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_linux_amd64.tar.gz", Digest: "8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8", Member: "actionlint"},
	"age":        {URL: "https://github.com/FiloSottile/age/releases/download/v1.4.0/age-v1.4.0-linux-amd64.tar.gz", Digest: "63d2f666efd5456eff86c956449ecb322f2b6eb6c5a5af4714ebb318650867cd", Member: "age/age"},
	"age-keygen": {URL: "https://github.com/FiloSottile/age/releases/download/v1.4.0/age-v1.4.0-linux-amd64.tar.gz", Digest: "63d2f666efd5456eff86c956449ecb322f2b6eb6c5a5af4714ebb318650867cd", Member: "age/age-keygen"},
	"flux":       {URL: "https://github.com/fluxcd/flux2/releases/download/v2.9.5/flux_2.9.5_linux_amd64.tar.gz", Digest: "b853df82adfd7736f580692f9f734473d571606307139f8fd20c2a80dd1ff473", Member: "flux"},
	"gh":         {URL: "https://github.com/cli/cli/releases/download/v2.108.0/gh_2.108.0_linux_amd64.tar.gz", Digest: "09e70fd99387e52be0194131aafbac111d3404970ccc0a936f77654bba5f691e", Member: "gh_2.108.0_linux_amd64/bin/gh"},
	"git-cliff":  {URL: "https://github.com/orhun/git-cliff/releases/download/v2.14.2/git-cliff-2.14.2-x86_64-unknown-linux-musl.tar.gz", Digest: "fa21e2fc70046fcfd0e43e5e4613873ab799aff3d9dc8559c00d31b270e417d0", Member: "git-cliff-2.14.2/git-cliff"},
	"goreleaser": {URL: "https://github.com/goreleaser/goreleaser/releases/download/v2.20.7/goreleaser_Linux_x86_64.tar.gz", Digest: "64e922d54505a8ac65e01b8d494833092c28310c49f4601a41a9d5bc7cda8553", Member: "goreleaser"},
	"helm":       {URL: "https://get.helm.sh/helm-v4.3.3-linux-amd64.tar.gz", Digest: "6cdf79e68da335e67f615c89c9ff090ff4733dbfef5ee8fd5f93ffbdd7460656", Member: "linux-amd64/helm"},
	"hyperfine":  {URL: "https://github.com/sharkdp/hyperfine/releases/download/v1.21.0/hyperfine-v1.21.0-x86_64-unknown-linux-musl.tar.gz", Digest: "2c64127c1a0fc3bc58e365060b4d8a09e4632082e4dea843b8e4afb6a7b09f36", Member: "hyperfine-v1.21.0-x86_64-unknown-linux-musl/hyperfine"},
	"k3d":        {URL: "https://github.com/k3d-io/k3d/releases/download/v5.9.0/k3d-linux-amd64", Digest: "06d8f25bc3a971c4eb29e0ff08429b180402db0f4dec838c9eac427e296800a0", Member: ""},
	"kubectl":    {URL: "https://dl.k8s.io/release/v1.38.0/bin/linux/amd64/kubectl", Digest: "1926169e7cc6b4db41157ea544fb523ef2bf610602d2685839e5628fea9c6cdd", Member: ""},
	"kustomize":  {URL: "https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize/v5.8.3/kustomize_v5.8.3_linux_amd64.tar.gz", Digest: "cb9e31198d3f63b44848bd0afc4c8efc56e6cfef9c93a4a39a211940e6decd61", Member: "kustomize"},
	"nfpm":       {URL: "https://github.com/goreleaser/nfpm/releases/download/v2.49.2/nfpm_2.49.2_Linux_x86_64.tar.gz", Digest: "494554fc9105c0bcea5c5e8e6cb9b4ac155ff5b22f27501c9e9e8d8803ca1c15", Member: "nfpm"},
	"sops":       {URL: "https://github.com/getsops/sops/releases/download/v3.13.3/sops-v3.13.3.linux.amd64", Digest: "e5bec3346a873ae91d871550f3e698c1aad962aff462a080e40f25fde17fef6b", Member: ""},
	"tailscale":  {URL: "https://pkgs.tailscale.com/stable/tailscale_1.106.6_amd64.tgz", Digest: "c5913f5e0ffe507759df6bdc318c6668b808dd798dd48ccdb085403c3b702eb7", Member: "tailscale_1.106.6_amd64/tailscale"},
	"tailscaled": {URL: "https://pkgs.tailscale.com/stable/tailscale_1.106.6_amd64.tgz", Digest: "c5913f5e0ffe507759df6bdc318c6668b808dd798dd48ccdb085403c3b702eb7", Member: "tailscale_1.106.6_amd64/tailscaled"},
	"tofu":       {URL: "https://github.com/opentofu/opentofu/releases/download/v1.13.13/tofu_1.13.13_linux_amd64.tar.gz", Digest: "a3abfbe70027d0fe860b3c47d8fb4cdc7c306a74cc7ffaf1761cd7a99234088f", Member: "tofu"},
	"trivy":      {URL: "https://github.com/aquasecurity/trivy/releases/download/v0.77.0/trivy_0.77.0_Linux-64bit.tar.gz", Digest: "c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6", Member: "trivy"},
	"uv":         {URL: "https://github.com/astral-sh/uv/releases/download/0.14.0/uv-x86_64-unknown-linux-gnu.tar.gz", Digest: "5ef099434875a9c9178db4c6d058b829f9b0619aaf9258ee38dec848acc216b9", Member: "uv-x86_64-unknown-linux-gnu/uv"},
	"yq":         {URL: "https://github.com/mikefarah/yq/releases/download/v4.55.1/yq_linux_amd64", Digest: "6e92be74575f4a03255b0aff9f7fcba37071a26c955387d4f62ca21ed4e190e9", Member: ""},
}
