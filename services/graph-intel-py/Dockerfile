FROM python:3.12-slim
LABEL org.opencontainers.image.authors="Patrick Munis at newwave"
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY . .
ENV PORT=8082
EXPOSE 8082
# Not root (2026-12-09, Trivy DS-0002): unprivileged user, writable HOME for library caches.
RUN useradd -r -u 10001 -d /tmp app
ENV HOME=/tmp
USER 10001
CMD ["python", "main.py"]
