FROM docker.io/library/eclipse-temurin@sha256:a3004be8af9de358fb952d3535a3c3475d16d32430b9dff29f91a6fb8f9c8677 AS jdk25
FROM docker.io/library/eclipse-temurin@sha256:a3004be8af9de358fb952d3535a3c3475d16d32430b9dff29f91a6fb8f9c8677 AS jdk21
# valkey-server is copied into the Debian stage below, so it comes from the glibc build; the alpine one links against musl.
FROM docker.io/valkey/valkey:8.1-bookworm@sha256:fea8b3e67b15729d4bb70589eb03367bab9ad1ee89c876f54327fc7c6e618571 AS valkey
FROM docker.io/library/postgres:19-bookworm@sha256:4883da92f5782327992f60b6ce96c4f20040c73bad8486cf8c40f9ed4c0b578b AS integration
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
