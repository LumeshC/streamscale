FROM golang:1.23-alpine AS build
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY pkg ./pkg
COPY egress-proxy ./egress-proxy
RUN CGO_ENABLED=0 GOOS=linux go build -o /out/egress-proxy ./egress-proxy

FROM alpine:3.20
RUN apk add --no-cache ca-certificates wget
COPY --from=build /out/egress-proxy /usr/local/bin/egress-proxy
USER nobody
EXPOSE 3128 8083
ENTRYPOINT ["/usr/local/bin/egress-proxy"]
