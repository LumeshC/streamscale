# Build the static bundle.
FROM node:26.15.0-alpine3.24@sha256:5ad993aa6dbdfde1ee44f2e9d3cfba127e9985815965d4269b7ade77b54a8392 AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY tsconfig.json vite.config.ts index.html ./
COPY public ./public
COPY src ./src
RUN npm run build

# Serve it with nginx, which also proxies /api/* to analytics-api. Runs as the unprivileged nginx
# user and writes only to /tmp, so the root filesystem can be read-only.
FROM nginx:1.30.8-alpine3.24@sha256:8eb04fe3b385090e9aa02961f77398ad09b6bf33ab07f6669a5bb7acce22c0d3
# Security updates released after the pinned base image. Deployments pin the built image by digest.
RUN apk upgrade --no-cache && rm /etc/nginx/conf.d/default.conf
COPY nginx-main.conf /etc/nginx/nginx.conf
COPY nginx.conf /etc/nginx/templates/dashboard.conf.template
COPY security-headers.conf /etc/nginx/snippets/security-headers.conf
COPY --from=build /app/dist /usr/share/nginx/html
# The image's entrypoint fills in the template: the API's address, and the DNS server from
# /etc/resolv.conf (Docker and Kubernetes use different ones). In Kubernetes the address must be a
# full name (nginx does not use search domains).
ENV DASHBOARD_API_URL=http://analytics-api:8082 \
    NGINX_ENTRYPOINT_LOCAL_RESOLVERS=1 \
    NGINX_ENVSUBST_OUTPUT_DIR=/tmp \
    NGINX_ENVSUBST_FILTER="^(DASHBOARD_API_URL|NGINX_LOCAL_RESOLVERS)$"
USER 101:101
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=3s --retries=6 CMD ["wget", "-qO-", "http://127.0.0.1:8080/healthz"]
