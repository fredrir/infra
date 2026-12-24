FROM docker.io/library/eclipse-temurin@sha256:a3004be8af9de358fb952d3535a3c3475d16d32430b9dff29f91a6fb8f9c8677 AS jdk25
FROM docker.io/library/eclipse-temurin@sha256:a3004be8af9de358fb952d3535a3c3475d16d32430b9dff29f91a6fb8f9c8677 AS jdk21
FROM docker.io/valkey/valkey:8.1.13-alpine@sha256:082126f460d612af52b7266ca1b20e870a2f03487c680fabd1d6c053f6d2d6b1 AS valkey
FROM docker.io/library/postgres:17-bookworm@sha256:b05ed042e6779f57c6a9b67eb475035c254a7ac8b6dfb1280491aa5bd83da3b8 AS integration
COPY --from=jdk25 /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
RUN sed -i 's|http://|https://|g' /etc/apt/sources.list.d/debian.sources /etc/apt/sources.list.d/pgdg.list \
    && apt-get update && apt-get install -y --no-install-recommends ca-certificates git libstdc++6 && rm -rf /var/lib/apt/lists/*
COPY --from=jdk25 /opt/java/openjdk /opt/java/jdk25
COPY --from=jdk21 /opt/java/openjdk /opt/java/jdk21
COPY --from=valkey /usr/local/bin/valkey-server /usr/local/bin/valkey-server
ENV JAVA_HOME=/opt/java/jdk25 PATH=/opt/java/jdk25/bin:$PATH
WORKDIR /src
COPY . .
RUN --mount=type=bind,source=.infra-artifacts/infra,target=/usr/local/bin/infra \
    --mount=type=cache,id=llunde-gradle,target=/root/.gradle,sharing=locked \
    --mount=type=cache,id=llunde-gradle-build,target=/src/build,sharing=locked \
    --mount=type=cache,id=llunde-gradle-project,target=/src/.gradle,sharing=locked \
    infra ci project check --project llunde-backend --suite integration
