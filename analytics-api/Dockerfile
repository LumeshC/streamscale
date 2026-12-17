FROM golang:1.27.4-alpine3.24@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg ./pkg
COPY analytics-api ./analytics-api
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/analytics-api ./analytics-api \
    && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/streamscale-admin ./analytics-api/cmd/streamscale-admin

FROM alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
# Security updates released after the pinned base image. Deployments pin the built image by digest.
RUN apk upgrade --no-cache
COPY --from=build /out/analytics-api /usr/local/bin/analytics-api
COPY --from=build /out/streamscale-admin /usr/local/bin/streamscale-admin
USER 65534:65534
EXPOSE 8082
HEALTHCHECK --interval=10s --timeout=3s --retries=6 CMD ["wget", "-qO-", "http://127.0.0.1:8082/health"]
ENTRYPOINT ["/usr/local/bin/analytics-api"]
