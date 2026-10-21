# syntax=docker/dockerfile:1
FROM python:3.13-slim-bookworm
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PIP_DISABLE_PIP_VERSION_CHECK=1
WORKDIR /app
COPY starway-agent/requirements.txt ./requirements.txt
RUN pip install --no-cache-dir -r requirements.txt \
    && useradd --system --uid 10001 --create-home starway
# Code only: never package local textbooks, Chroma databases, or test evidence.
COPY starway-agent/agent/ ./agent/
COPY starway-agent/core/ ./core/
COPY starway-agent/contracts/ ./contracts/
COPY starway-agent/services/ ./services/
COPY starway-agent/DAO/ ./DAO/
COPY starway-agent/models/ ./models/
COPY starway-agent/schemas/ ./schemas/
COPY starway-agent/runtime_main.py starway-agent/runtime_app.py ./
COPY deploy/runtime-health.py /opt/starway/runtime-health.py
RUN mkdir -p /app/logs && chown 10001:10001 /app/logs && chmod 0750 /app/logs
USER 10001:10001
CMD ["python", "-m", "uvicorn", "runtime_main:app", "--host", "127.0.0.1", "--port", "8001", "--no-access-log"]
