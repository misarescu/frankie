# syntax=docker/dockerfile:1
# Control plane (docs/spec/01). Build from the repo root:
#   docker build -f deploy/images/controlplane/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.27.4-trixie AS build
ARG TARGETOS TARGETARCH
# The commit it is built from, for GET /api/version (D131); CI passes it.
ARG COMMIT=""
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X github.com/misarescu/frankie/internal/buildinfo.commit=${COMMIT}" -o /out/controlplane ./cmd/controlplane
# The webhook receiver (D155) ships in this image: it shares the module and the
# store, and needs no image of its own. The chart runs it with command /webhooks.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/webhooks ./cmd/webhooks

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/controlplane /controlplane
COPY --from=build /out/webhooks /webhooks
# The seed of a light Frankie preview (M20.1, D266): applied once with
# `--seed /seed` or seed.dir; a production deployment never names it.
COPY --from=build /src/deploy/seed/frankie-preview /seed
# Numeric (distroless "nonroot") so runAsNonRoot can be verified by the kubelet.
USER 65532:65532
EXPOSE 8080 8081 8082
ENTRYPOINT ["/controlplane"]
