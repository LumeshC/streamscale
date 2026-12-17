# Apache Kafka with the Alpine security updates released after this image. Kafka 4 dropped old
# protocol versions; the Go and Python clients are tested against it (make test-e2e).
FROM apache/kafka:4.4.0@sha256:833b867a9585a141da455dc2b57431c65cbccb27f11c91f694444cca9f777e0f
USER root
RUN apk upgrade --no-cache
USER appuser
