FROM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg ./pkg
COPY egress-proxy ./egress-proxy
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/egress-proxy ./egress-proxy

FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
# Security updates released after the pinned base image. Deployments pin the built image by digest.
RUN apk upgrade --no-cache
COPY --from=build /out/egress-proxy /usr/local/bin/egress-proxy
USER 65534:65534
EXPOSE 3128 8083
HEALTHCHECK --interval=10s --timeout=3s --retries=6 CMD ["wget", "-qO-", "http://127.0.0.1:8083/healthz"]
ENTRYPOINT ["/usr/local/bin/egress-proxy"]
