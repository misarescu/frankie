# syntax=docker/dockerfile:1
# Agent pod image: the runner plus Claude Code, opencode, pi, Codex, the Antigravity CLI and mise (docs/spec/04, docs/spec/05).
# This is the platform base image (factory-base, D30): toolchain images layer a
# repo's mise.toml on top of it, so a new build of this image rebuilds them all.
# A base image must contain /usr/local/bin/frankie-imagebuild, which builds them (D81).
# Build from the repo root: docker build -f deploy/images/runner/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.27.4-trixie AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/runner ./cmd/runner \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/frankie-imagebuild ./cmd/imagebuild

FROM debian:trixie-slim
ARG TARGETARCH
# Pinned to the version the adapter was verified against (mise run test:smoke-claude,
# and the conformance suite, which CI runs with the same version: .github/workflows/ci.yml).
ARG CLAUDE_CODE_VERSION=2.1.323
# Pinned to the version the opencode adapter's tests run (mise.toml); the
# checksums are the release assets' (mise.lock). Downloaded from GitHub, not
# opencode.ai, which also serves opencode's own models and is never allowlisted.
ARG OPENCODE_VERSION=2.2.7
ARG OPENCODE_SHA256_AMD64=89a6cee227b54bc011179c528a5e63176032462b1a5e21723b616801cddc2ca7
ARG OPENCODE_SHA256_ARM64=c1682057f0815cb2abdd6e00305f1146ebaf1c167f0335cdb74ddc80008120e7
# Likewise for pi (the release's SHA256SUMS). Its binary loads assets from
# its own directory, so the whole release goes to /opt/pi.
ARG PI_VERSION=1.5.2
ARG PI_SHA256_AMD64=811c6f2c9e7aaee252b5404252e556fb713aa209c1f7f924226aa77d4ef70cb5
ARG PI_SHA256_ARM64=42805cd5615952fcbbfc9c56b04f8feb84395134952e169a6cdc8d7676975666
# Likewise for Codex (D167; the release asset digests, mise.lock): the static
# musl build from GitHub, not npm, and never an OpenAI host at run time.
ARG CODEX_VERSION=0.172.0
ARG CODEX_SHA256_AMD64=a2342a8f7f68f088be30620ccfe9cb84162c93a6b56177855961cda3ed6be392
ARG CODEX_SHA256_ARM64=0b99526c185a4425fe96a2214fb7b6a6a7f7c1471883b7afbebe97e15e83e79e
# The Antigravity CLI (D168), pinned to the version the adapter's tests run
# (mise.toml). Google's release folders carry a build number, so the URL pins it
# too; the checksums are of the archives (sha256 of the files whose sha512 the
# release manifest lists, mise.lock). The CLI updates itself unless told not to:
# AGY_CLI_DISABLE_AUTO_UPDATE below.
ARG AGY_VERSION=1.5.20
ARG AGY_BUILD=6722198040346624
ARG AGY_SHA256_AMD64=7a29d559fed896471a846e067023eee84e4bed60654f1dd0c9e00f70671565eb
ARG AGY_SHA256_ARM64=561694715657ff8d3e790fd723de0a5e8be624e95f8b839f171cbafdf334ab9b
# mise runs the repo's tasks and installs its pinned tools (D15). The installer
# verifies the release checksum.
ARG MISE_VERSION=v2026.11.7
# gcc and libc6-dev give Go a C toolchain for cgo, which `go test -race` needs
# (D34); mise does not provide one. The second group is the everyday tools an
# agent reaches for (D285, scripts/smoke-tools.sh checks each); fd-find installs
# `fdfind`, linked as `fd`. No kubectl, cloud CLI, gh or ssh (invariant 1).
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl gcc git jq libc6-dev make ripgrep \
      procps psmisc lsof iproute2 netcat-openbsd fd-find tree file patch \
      unzip zip xz-utils bzip2 time bc sqlite3 python3 \
 && ln -s "$(command -v fdfind)" /usr/local/bin/fd \
 && rm -rf /var/lib/apt/lists/* \
 && curl -fsSL https://mise.run | MISE_VERSION="${MISE_VERSION}" MISE_INSTALL_PATH=/usr/local/bin/mise sh \
 && mise --version | grep -q "${MISE_VERSION#v}" \
 && case "${TARGETARCH}" in \
      amd64) oc_arch=x64; oc_sum="${OPENCODE_SHA256_AMD64}"; pi_sum="${PI_SHA256_AMD64}"; cx_arch=x86_64; cx_sum="${CODEX_SHA256_AMD64}"; agy_sum="${AGY_SHA256_AMD64}"; agy_path=linux-x64/cli_linux_x64 ;; \
      arm64) oc_arch=arm64; oc_sum="${OPENCODE_SHA256_ARM64}"; pi_sum="${PI_SHA256_ARM64}"; cx_arch=aarch64; cx_sum="${CODEX_SHA256_ARM64}"; agy_sum="${AGY_SHA256_ARM64}"; agy_path=linux-arm/cli_linux_arm64 ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac \
 && curl -fsSL -o /tmp/opencode.tar.gz "https://github.com/anomalyco/opencode/releases/download/v${OPENCODE_VERSION}/opencode-linux-${oc_arch}.tar.gz" \
 && echo "${oc_sum}  /tmp/opencode.tar.gz" | sha256sum -c - \
 && tar -xzf /tmp/opencode.tar.gz -C /usr/local/bin opencode \
 && rm /tmp/opencode.tar.gz \
 && opencode --version | grep -q "v${OPENCODE_VERSION}$" \
 && curl -fsSL -o /tmp/pi.tar.gz "https://github.com/earendil-works/pi/releases/download/v${PI_VERSION}/pi-linux-${oc_arch}.tar.gz" \
 && echo "${pi_sum}  /tmp/pi.tar.gz" | sha256sum -c - \
 && tar -xzf /tmp/pi.tar.gz -C /opt \
 && rm /tmp/pi.tar.gz \
 && ln -s /opt/pi/pi /usr/local/bin/pi \
 && /opt/pi/pi --version | grep -qx "${PI_VERSION}" \
 && curl -fsSL -o /tmp/codex.tar.gz "https://github.com/openai/codex/releases/download/rust-v${CODEX_VERSION}/codex-${cx_arch}-unknown-linux-musl.tar.gz" \
 && echo "${cx_sum}  /tmp/codex.tar.gz" | sha256sum -c - \
 && tar -xzf /tmp/codex.tar.gz -C /tmp \
 && install -m 0755 "/tmp/codex-${cx_arch}-unknown-linux-musl" /usr/local/bin/codex \
 && rm /tmp/codex.tar.gz "/tmp/codex-${cx_arch}-unknown-linux-musl" \
 && codex --version | grep -qx "codex-cli ${CODEX_VERSION}" \
 && curl -fsSL -o /tmp/agy.tar.gz "https://storage.googleapis.com/antigravity-public/antigravity-cli/${AGY_VERSION}-${AGY_BUILD}/${agy_path}.tar.gz" \
 && echo "${agy_sum}  /tmp/agy.tar.gz" | sha256sum -c - \
 && tar -xzf /tmp/agy.tar.gz -C /tmp antigravity \
 && install -m 0755 /tmp/antigravity /usr/local/bin/agy \
 && rm /tmp/agy.tar.gz /tmp/antigravity \
 && agy --version | grep -qx "${AGY_VERSION}" \
 && useradd --create-home --uid 10001 --user-group --shell /bin/bash agent \
 && install -d -o 10001 -g 10001 /workspace
USER 10001:10001
# The native installer verifies the binary's checksum before installing it.
RUN curl -fsSL https://claude.ai/install.sh | bash -s "${CLAUDE_CODE_VERSION}" \
 && /home/agent/.local/bin/claude --version | grep -q "^${CLAUDE_CODE_VERSION} "
ENV PATH=/home/agent/.local/bin:$PATH \
    DISABLE_AUTOUPDATER=1 \
    AGY_CLI_DISABLE_AUTO_UPDATE=true \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
COPY --from=build /out/runner /usr/local/bin/runner
# Builds toolchain and dependency images on this one by appending a layer
# (D81). Root-owned, so an install running as the agent cannot replace it.
COPY --from=build /out/frankie-imagebuild /usr/local/bin/frankie-imagebuild
WORKDIR /workspace
EXPOSE 7070
ENTRYPOINT ["/usr/local/bin/runner", "--listen", ":7070", "--workdir", "/workspace", "--claude-bin", "/home/agent/.local/bin/claude", "--opencode-bin", "/usr/local/bin/opencode", "--pi-bin", "/opt/pi/pi", "--codex-bin", "/usr/local/bin/codex", "--agy-bin", "/usr/local/bin/agy"]
