FROM python:3.12-slim
LABEL org.opencontainers.image.authors="Patrick Munis at newwave"
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY . .
USER 10001
# Entrypoint is selected per job, e.g.:
#   spark-submit spark_gold.py tx 2026-09
#   pip install -r requirements-flink.txt && flink run -py flink_stream.py  (separate env: pyflink caps pyarrow<21)
#   python datafusion_service.py | ray_jobs.py | sedona_geo.py
CMD ["python", "datafusion_service.py"]
