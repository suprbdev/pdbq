# Multi-stage build: static pdbq binary on distroless.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
# x86-64-v3 (2013+ CPUs) on amd64; ignored on arm64. Override with --build-arg GOAMD64=v1 for older hosts.
ARG GOAMD64=v3
RUN CGO_ENABLED=0 GOAMD64=${GOAMD64} go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/pdbq ./cmd/pdbq

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/pdbq /pdbq
EXPOSE 8080
# Distroless has no shell; healthchecks are performed by the orchestrator
# against GET /healthz.
ENTRYPOINT ["/pdbq"]
CMD ["serve"]
