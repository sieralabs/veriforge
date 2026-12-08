FROM python:3.12-slim
ARG VCS_REF=unknown
LABEL org.opencontainers.image.revision=$VCS_REF
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
WORKDIR /app
RUN groupadd --system --gid 10001 veriforge && useradd --system --uid 10001 --gid veriforge --no-create-home veriforge
COPY --chown=10001:10001 . .
USER 10001:10001
EXPOSE 8090
ENTRYPOINT ["python", "server.py"]
