FROM docker.io/library/eclipse-temurin@sha256:8c0a84ea11c8f6ed52600fc19f1040121f2a162998e9f50a5faebbbad9172dcc AS jdk25
FROM docker.io/library/eclipse-temurin@sha256:8c0a84ea11c8f6ed52600fc19f1040121f2a162998e9f50a5faebbbad9172dcc AS jdk21
FROM docker.io/valkey/valkey:8.1.10-alpine@sha256:d2e18f3410b6f616de1417f570fa55261af2898b9c5b2cfb6781ce2373ea43d1 AS valkey
FROM docker.io/library/postgres:17-bookworm@sha256:639ab7ceb90e13123085b741fb31ef493fba25463002f6da665352e7b534b652 AS integration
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
