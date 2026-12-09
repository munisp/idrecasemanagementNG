FROM python:3.12-slim
LABEL org.opencontainers.image.authors="Patrick Munis at newwave"
RUN apt-get update && apt-get install -y --no-install-recommends libreoffice-writer fonts-dejavu \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY main.py object_store.py ./
# Not root (2026-12-09, Trivy DS-0002): unprivileged user, writable HOME (LibreOffice profile, library caches).
RUN useradd -r -u 10001 -d /tmp app
ENV HOME=/tmp
USER 10001
CMD ["python", "main.py"]
