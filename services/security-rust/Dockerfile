FROM rust:1-bookworm AS build
WORKDIR /src
COPY Cargo.toml Cargo.lock ./
COPY services/security-rust/Cargo.toml services/security-rust/Cargo.toml
COPY services/sandbox-boundary/Cargo.toml services/sandbox-boundary/Cargo.toml
COPY services/security-rust/src services/security-rust/src
COPY services/sandbox-boundary/src services/sandbox-boundary/src
RUN cargo build --release --locked -p veriforge-security

FROM debian:bookworm-slim
ARG VCS_REF=unknown
LABEL org.opencontainers.image.revision=$VCS_REF
RUN apt-get update \
    && apt-get install --no-install-recommends --yes wget \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --system --gid 10001 veriforge \
    && useradd --system --uid 10001 --gid veriforge --no-create-home veriforge
COPY --from=build /src/target/release/veriforge-security /usr/local/bin/veriforge-security
EXPOSE 8091
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/veriforge-security"]
