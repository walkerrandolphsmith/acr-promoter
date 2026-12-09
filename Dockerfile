# syntax=docker/dockerfile:1

# Build a static binary on the build platform and cross-compile for the target.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X github.com/walkerrandolphsmith/acr-promoter/internal/version.Version=${VERSION} -X github.com/walkerrandolphsmith/acr-promoter/internal/version.Commit=${COMMIT}" \
      -o /out/acr-promoter ./cmd/acr-promoter

# Distroless static: CA certificates and tzdata, no shell, runs as nonroot (65532).
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/acr-promoter /usr/local/bin/acr-promoter
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/acr-promoter"]
