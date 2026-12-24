# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
ARG PYTHON_IMAGE=docker.io/library/python:3.14.11-slim-bookworm@sha256:4d84f2ac464feeb211ba2fdc3e8766446938404b01ab71b16171404119d20b85

FROM ghcr.io/astral-sh/uv:0.14.0@sha256:63f073253f2826c7776cfd6072c08003422c4ada0ed87c7edc734ad2358f2c7f AS uv

FROM ${PYTHON_IMAGE} AS base
WORKDIR /app
ENV PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    PIP_NO_CACHE_DIR=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1

RUN sed -i 's|http://|https://|g' /etc/apt/sources.list.d/debian.sources \
  && apt-get update \
  && apt-get upgrade -y \
  && apt-get install -y --no-install-recommends \
       poppler-utils \
       libreoffice-core \
       libreoffice-writer \
       libgl1 \
       libgomp1 \
       libglib2.0-0 \
       libsm6 \
       libxext6 \
       curl \
  && rm -rf /var/lib/apt/lists/*

FROM base AS runtime-lock
WORKDIR /lock
COPY pyproject.toml uv.lock ./
RUN --mount=type=bind,from=uv,source=/uv,target=/usr/local/bin/uv \
  UV_NO_CONFIG=1 uv export --frozen --no-dev --no-emit-project --format pylock.toml --no-header --quiet --output-file /pylock.toml

FROM base AS deps
COPY --from=runtime-lock /pylock.toml /usr/local/share/pyparser/pylock.toml
RUN --mount=type=bind,from=uv,source=/uv,target=/usr/local/bin/uv \
  --mount=type=cache,id=pyparser-uv,target=/root/.cache/uv \
  pip install --upgrade pip "setuptools>=84.0.0" "wheel>=0.48.0" \
  && uv pip install --system --require-hashes --no-deps -r /usr/local/share/pyparser/pylock.toml

FROM deps AS prepared
RUN python -m pip uninstall -y pip
RUN apt-get update && apt-get install -y --no-install-recommends chromium \
  && rm -rf /var/lib/apt/lists/*
COPY pyproject.toml uv.lock ./
RUN --mount=type=bind,from=uv,source=/uv,target=/usr/local/bin/uv \
  --mount=type=cache,id=pyparser-uv,target=/root/.cache/uv \
  mkdir -p src/pyparser && touch src/pyparser/__init__.py \
  && uv pip install --system --no-deps --no-build-isolation -e . \
  && rm -rf src

ARG PUBLIC_PARSER_DEPENDENCY_KEY
# Follows the key ARG so every new dependency key picks up current Debian security fixes.
RUN apt-get update && apt-get upgrade -y && rm -rf /var/lib/apt/lists/*
LABEL io.llunde.parser.dependencies.key="${PUBLIC_PARSER_DEPENDENCY_KEY}"
