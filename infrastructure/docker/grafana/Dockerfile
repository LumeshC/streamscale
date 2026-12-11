# Grafana with the Alpine security updates released after this image. Grafana's own program still
# bundles libraries with known vulnerabilities (docs/phase-12.md); the monitoring stack listens on
# 127.0.0.1 only.
FROM grafana/grafana-oss:13.0.2@sha256:5dad0df181cb644a14e13617b913b261a54f7d4fd4510721dba420929f35bea2
USER root
# StreamScale uses no Elasticsearch; its bundled plugin carries most of the image's known vulnerabilities.
RUN apk upgrade --no-cache && rm -rf /usr/share/grafana/data/plugins-bundled/elasticsearch
USER 472
