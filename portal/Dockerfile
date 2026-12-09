# Not root (2026-12-09, Trivy DS-0002): nginx-unprivileged runs as user 101 and listens on 8080.
FROM nginxinc/nginx-unprivileged:1.27-alpine
LABEL org.opencontainers.image.authors="Patrick Munis at newwave"
COPY . /usr/share/nginx/html
COPY nginx.conf /etc/nginx/conf.d/default.conf
USER 101
EXPOSE 8080
