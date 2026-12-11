# syntax=docker/dockerfile:1
# Multi-stage: build a static binary, ship it on distroless as nonroot.
# No shell, no package manager, no secrets baked in — configuration is
# environment-only at run time.

FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/forager ./cmd/forager

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source="https://github.com/scheff-of-staff/scheff-forager" \
      org.opencontainers.image.description="Pluggable source gathering for research pipelines" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /out/forager /forager
EXPOSE 8090
USER nonroot:nonroot
ENTRYPOINT ["/forager"]
