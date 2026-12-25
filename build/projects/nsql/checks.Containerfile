FROM ghcr.io/fredrir/infra-runner-rust@sha256:022a4f5ec278293db8b062aa35e99f96ad10a5f246c39babddc6e1709f715dae AS rust-deep
USER root
ENV CARGO_BUILD_JOBS=2 CARGO_INCREMENTAL=0 CARGO_PROFILE_DEV_DEBUG=0 CARGO_PROFILE_TEST_DEBUG=0
RUN apt-get update && apt-get install -y --no-install-recommends neovim && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY . .
RUN --mount=type=bind,source=.infra-artifacts/infra,target=/usr/local/bin/infra \
    --mount=type=cache,id=nsql-cargo-registry,target=/usr/local/cargo/registry,sharing=locked \
    --mount=type=cache,id=nsql-cargo-target,target=/app/target,sharing=locked \
    infra ci project check --project nsql --suite rust-deep
