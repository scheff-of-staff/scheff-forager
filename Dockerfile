# syntax=docker/dockerfile:1
# Multi-stage: build a static binary, ship it on distroless as nonroot.
# No shell, no package manager, no secrets baked in — configuration is
# environment-only at run time.

FROM golang:1.26.11-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/forager ./cmd/forager

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/forager /forager
EXPOSE 8090
USER nonroot:nonroot
ENTRYPOINT ["/forager"]
