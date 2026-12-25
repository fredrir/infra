FROM docker.io/library/alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS tools
ARG RESTIC_VERSION=0.20.0
ARG RESTIC_SHA256=0ccd9fa7885074a24603b051e01bf9bd8b5e45d6a1791e9d9887e9e9372107f7
ARG RCLONE_VERSION=1.76.1
ARG RCLONE_SHA256=76e009a1d5d9325eeec3f9e0f6140c48f7b06a8cc66cec4d8ce8f1024ffa6c31
ARG KUBECTL_VERSION=1.38.0
ARG KUBECTL_SHA256=1926169e7cc6b4db41157ea544fb523ef2bf610602d2685839e5628fea9c6cdd
WORKDIR /tmp/tools
RUN apk add --no-cache curl \
    && curl --fail --silent --show-error --location --max-time 300 --output restic.bz2 \
        "https://github.com/restic/restic/releases/download/v${RESTIC_VERSION}/restic_${RESTIC_VERSION}_linux_amd64.bz2" \
    && curl --fail --silent --show-error --location --max-time 300 --output rclone.zip \
        "https://github.com/rclone/rclone/releases/download/v${RCLONE_VERSION}/rclone-v${RCLONE_VERSION}-linux-amd64.zip" \
    && curl --fail --silent --show-error --location --max-time 300 --output kubectl \
        "https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/amd64/kubectl" \
    && printf '%s  %s\n' "$RESTIC_SHA256" restic.bz2 "$RCLONE_SHA256" rclone.zip "$KUBECTL_SHA256" kubectl | sha256sum -c \
    && bunzip2 restic.bz2 \
    && unzip -p rclone.zip "rclone-v${RCLONE_VERSION}-linux-amd64/rclone" > rclone \
    && chmod 755 restic rclone kubectl

FROM docker.io/library/alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
RUN sed -i 's|http://|https://|g' /etc/apk/repositories \
    && apk upgrade --no-cache \
    && apk add --no-cache bash ca-certificates coreutils curl jq mongodb-tools postgresql17-client sqlite tar
COPY --from=tools /tmp/tools/restic /tmp/tools/rclone /tmp/tools/kubectl /usr/local/bin/
COPY .infra-artifacts/infra /usr/local/bin/infra
COPY platform/components/object-store-trust/ca.crt /usr/local/share/object-store/ca.crt
ENV HOME=/tmp
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/infra"]
