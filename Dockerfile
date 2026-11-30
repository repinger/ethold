# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

WORKDIR /src

RUN mkdir -p /app/data

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

ARG TARGETOS
ARG TARGETARCH
ARG BUILD_TAGS=""
ARG VERSION=""

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build ${BUILD_TAGS:+-tags "$BUILD_TAGS"} \
    -trimpath -ldflags="-s -w ${VERSION:+-X main.version=$VERSION}" \
    -o /ethold ./cmd/ethold

FROM gcr.io/distroless/static-debian13:nonroot
WORKDIR /app
ENV GOMEMLIMIT=48MiB
COPY --from=builder --chown=65532:65532 /app/data /app/data
COPY --from=builder /ethold /app/ethold
USER nonroot:nonroot
ENTRYPOINT ["/app/ethold"]
CMD ["--state", "/app/data/attended_keys.json"]
