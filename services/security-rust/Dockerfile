FROM rust:1-bookworm AS build
WORKDIR /src
COPY Cargo.toml Cargo.lock ./
RUN mkdir src && printf 'fn main() {}\n' > src/main.rs && cargo build --release --locked && rm -rf src
COPY src ./src
RUN touch src/main.rs && cargo build --release --locked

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
