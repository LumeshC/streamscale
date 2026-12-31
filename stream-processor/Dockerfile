FROM golang:1.26.12-alpine3.24@sha256:f473c015711368d851c672cbbffac9492ca04923772cac4ca142e41a1c18f183 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg ./pkg
COPY migrations ./migrations
COPY stream-processor ./stream-processor
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/stream-processor ./stream-processor

FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
# Security updates released after the pinned base image. Deployments pin the built image by digest.
RUN apk upgrade --no-cache
COPY --from=build /out/stream-processor /usr/local/bin/stream-processor
USER 65534:65534
EXPOSE 8081
HEALTHCHECK --interval=10s --timeout=3s --retries=6 CMD ["wget", "-qO-", "http://127.0.0.1:8081/healthz"]
ENTRYPOINT ["/usr/local/bin/stream-processor"]
