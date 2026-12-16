FROM python:3.12-slim
ARG VCS_REF=unknown
LABEL org.opencontainers.image.revision=$VCS_REF
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
RUN apt-get update \
    && apt-get install -y --no-install-recommends nodejs \
    && rm -rf /var/lib/apt/lists/*
RUN groupadd --system --gid 10002 sandbox \
    && useradd --system --uid 10002 --gid sandbox --no-create-home sandbox \
    && mkdir -p /run/veriforge-sandbox \
    && chown 10002:10002 /run/veriforge-sandbox \
    && chmod 0755 /run/veriforge-sandbox
WORKDIR /app
COPY --chown=10002:10002 server.py /app/server.py
USER 10002:10002
ENTRYPOINT ["python", "/app/server.py"]
