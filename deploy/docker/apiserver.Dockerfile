# syntax=docker/dockerfile:1

# Build stage. Pinned by digest-less tag here for readability; CI pins the
# digest so a rebuild of an old commit produces the same binary.
FROM golang:1.25-alpine AS build

WORKDIR /src

# Dependencies first, as their own layer. They change monthly; the source
# changes hourly, and a merged layer means every push re-downloads the module
# cache.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

ARG VERSION=dev
# CGO off and a static binary, so the runtime image can hold nothing but the
# binary itself. -trimpath keeps build paths out of the artefact, which makes
# the build reproducible and stops stack traces leaking a builder's directory.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build \
      -trimpath \
      -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/apiserver ./cmd/apiserver

# Runtime stage: no shell, no package manager, nothing to pivot to.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/apiserver /usr/local/bin/apiserver

USER nonroot:nonroot
EXPOSE 8081
ENTRYPOINT ["/usr/local/bin/apiserver"]
