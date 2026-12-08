FROM golang:1.27.4-bookworm AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/veriforge-platform .

FROM alpine:3.21
ARG VCS_REF=unknown
LABEL org.opencontainers.image.revision=$VCS_REF
RUN addgroup -S -g 10001 veriforge && adduser -S -D -u 10001 -G veriforge veriforge
COPY --from=build /out/veriforge-platform /veriforge-platform
EXPOSE 8080
USER 10001:10001
ENTRYPOINT ["/veriforge-platform"]
