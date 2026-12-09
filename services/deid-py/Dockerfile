FROM python:3.12-slim
LABEL org.opencontainers.image.authors="Patrick Munis at newwave"
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY . .
# OpenMed models are staged at runtime into /models (air-gap friendly); the
# service runs regex+lexicon without them and reports mode in /healthz.
ENV OPENMED_MODEL_DIR=/models
# Not root (2026-12-09, Trivy DS-0002): unprivileged user, writable HOME for library caches.
RUN useradd -r -u 10001 -d /tmp app
ENV HOME=/tmp
USER 10001
EXPOSE 8083
CMD ["uvicorn", "main:app", "--host", "0.0.0.0", "--port", "8083"]
