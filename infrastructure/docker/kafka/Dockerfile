# Apache Kafka with the Alpine security updates released after this image. Kafka 4 dropped old
# protocol versions; the Go and Python clients are tested against it (make test-e2e).
FROM apache/kafka:4.3.2@sha256:852a0d49fc4e656b022e7f23785411802c9a088c78a7c5e39f33969de9c227a7
USER root
RUN apk upgrade --no-cache
USER appuser
