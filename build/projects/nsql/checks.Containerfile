FROM ghcr.io/fredrir/infra-runner-rust@sha256:372b2d6f93c199b1869a4aa79c2c63e0e12f5840d59641c0b8fae8837e08eea4 AS rust-deep
USER root
ENV CARGO_BUILD_JOBS=2 CARGO_INCREMENTAL=0 CARGO_PROFILE_DEV_DEBUG=0 CARGO_PROFILE_TEST_DEBUG=0
RUN apt-get update && apt-get install -y --no-install-recommends neovim && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY . .
RUN --mount=type=bind,source=.infra-artifacts/infra,target=/usr/local/bin/infra \
    --mount=type=cache,id=nsql-cargo-registry,target=/usr/local/cargo/registry,sharing=locked \
    --mount=type=cache,id=nsql-cargo-target,target=/app/target,sharing=locked \
    infra ci project check --project nsql --suite rust-deep
