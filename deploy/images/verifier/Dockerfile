# syntax=docker/dockerfile:1
# Verify agent pod image (M20, D217, D248): the runner image of the same commit
# plus a headless Chromium and the Playwright MCP server, started by the runner
# for a Verify session that asks for a browser (docs/spec/04, docs/spec/05).
# Everything is baked in: a pod downloads nothing at run time.
# Build from the repo root, after the runner image of the same commit:
#   docker build -f deploy/images/verifier/Dockerfile \
#     --build-arg RUNNER_IMAGE=ghcr.io/misarescu/frankie-runner:sha-<short> .
# The runner image's rules hold: this is a platform base image too, so
# frankie-imagebuild is inherited and toolchain layers can be built on it.
ARG RUNNER_IMAGE=ghcr.io/misarescu/frankie-runner:main
FROM ${RUNNER_IMAGE}
ARG TARGETARCH
# Node runs the browser tool; the checksums are the release's SHASUMS256.txt.
ARG NODE_VERSION=24.23.0
ARG NODE_SHA256_AMD64=2fc22187ff0f84142061112bb34fa8e1f5161172f0735b8aa98ba45917fa2369
ARG NODE_SHA256_ARM64=2887a787e600588c0bac69748f8544b5627aff1e6957634225e6f59940297d7b
# Chromium is the build the pinned Playwright names (Chrome for Testing 159, which
# Playwright fetches from its own CDN with its own integrity checks), installed
# with the system libraries and fonts it needs. The browsers live outside the
# agent's home so a pod with a fresh home still finds them.
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright
USER root
WORKDIR /opt/frankie-browser
COPY deploy/images/verifier/package.json deploy/images/verifier/package-lock.json ./
RUN apt-get update \
 && apt-get install -y --no-install-recommends xz-utils \
 && case "${TARGETARCH}" in \
      amd64) node_arch=x64; node_sum="${NODE_SHA256_AMD64}" ;; \
      arm64) node_arch=arm64; node_sum="${NODE_SHA256_ARM64}" ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac \
 && curl -fsSL -o /tmp/node.tar.xz "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${node_arch}.tar.xz" \
 && echo "${node_sum}  /tmp/node.tar.xz" | sha256sum -c - \
 && tar -xJf /tmp/node.tar.xz -C /usr/local --strip-components=1 --no-same-owner \
 && rm /tmp/node.tar.xz \
 && node --version | grep -qx "v${NODE_VERSION}" \
 # @playwright/mcp and the Playwright it ships with, by the lock file's integrity
 # hashes, without install scripts; the full browser only (the server runs it
 # headless), then npm and the rest of Node's toolchain go: nothing at run time
 # needs them.
 && npm ci --omit=dev --ignore-scripts --no-audit --no-fund \
 && node node_modules/playwright-core/cli.js install --with-deps --no-shell chromium \
 && rm -rf /usr/local/lib/node_modules /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/corepack \
      /usr/local/include/node /usr/local/share/doc/node /usr/local/share/man/man1/node.1 /usr/local/share/systemtap \
      /usr/local/CHANGELOG.md /usr/local/README.md /usr/local/LICENSE /root/.npm /tmp/* /var/lib/apt/lists/* \
 && chmod -R a+rX /opt/ms-playwright /opt/frankie-browser
COPY --chmod=0755 deploy/images/verifier/frankie-browser /usr/local/bin/frankie-browser
USER 10001:10001
WORKDIR /workspace
# The runner image's entrypoint, with the browser the runner starts for a Verify
# session (runner --browser-bin).
ENTRYPOINT ["/usr/local/bin/runner", "--listen", ":7070", "--workdir", "/workspace", "--claude-bin", "/home/agent/.local/bin/claude", "--opencode-bin", "/usr/local/bin/opencode", "--pi-bin", "/opt/pi/pi", "--codex-bin", "/usr/local/bin/codex", "--agy-bin", "/usr/local/bin/agy", "--browser-bin", "/usr/local/bin/frankie-browser"]
